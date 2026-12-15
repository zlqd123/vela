// Package ftp adapts FTP servers to the shared remote filesystem contract.
package ftp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/netip"
	"net/textproto"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	ftpclient "github.com/jlaffaye/ftp"
	"go.uber.org/zap"

	"github.com/ilaziness/vela/internal/applog"
	"github.com/ilaziness/vela/internal/remotefs"
)

const defaultTimeout = 15 * time.Second

type client struct {
	cfg         remotefs.Config
	address     string
	home        string
	control     *connection
	opMu        sync.Mutex // ServerConn permits only one operation at a time.
	mu          sync.Mutex
	closed      bool
	waitErr     error
	done        chan struct{}
	connections map[*connection]struct{}
}

var _ remotefs.Client = (*client)(nil)
var _ remotefs.CapabilityClient = (*client)(nil)

// Dial opens an authenticated FTP connection. Transfers use separate control
// connections so an open reader or writer never blocks browsing or another copy.
func Dial(cfg remotefs.Config) (remotefs.Client, error) {
	var err error
	cfg, err = validateConfig(cfg)
	if err != nil {
		return nil, err
	}
	c := &client{cfg: cfg, address: net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port)),
		done: make(chan struct{}), connections: make(map[*connection]struct{})}
	control, err := c.connect(context.Background())
	if err != nil {
		applog.L().Debug("FTP connect failed", zap.String("host", cfg.Host), zap.Int("port", cfg.Port), zap.Error(err))
		return nil, err
	}
	c.control = control
	c.home, err = control.ftp.CurrentDir()
	if err != nil {
		control.abort()
		return nil, fmt.Errorf("FTP working directory: %w", c.safeError(err))
	}
	if !path.IsAbs(c.home) || strings.ContainsAny(c.home, "\r\n\x00") {
		control.abort()
		return nil, errors.New("FTP server returned an invalid working directory")
	}
	c.home = path.Clean(c.home)
	applog.L().Debug("FTP connected", zap.String("host", cfg.Host), zap.Int("port", cfg.Port))
	go c.keepAlive()
	return c, nil
}

// ValidateConfig checks connection fields without opening a network connection.
func ValidateConfig(cfg remotefs.Config) error {
	_, err := validateConfig(cfg)
	return err
}

func validateConfig(cfg remotefs.Config) (remotefs.Config, error) {
	cfg.Host = strings.TrimSpace(cfg.Host)
	if strings.HasPrefix(cfg.Host, "[") && strings.HasSuffix(cfg.Host, "]") {
		cfg.Host = strings.TrimSuffix(strings.TrimPrefix(cfg.Host, "["), "]")
	}
	if cfg.Host == "" || strings.ContainsAny(cfg.Host, "/\\?#@ \t\r\n\x00[]") {
		return cfg, errors.New("FTP host must be a hostname or IP address")
	}
	if strings.Contains(cfg.Host, ":") {
		if _, err := netip.ParseAddr(cfg.Host); err != nil {
			return cfg, errors.New("FTP host must not include a port")
		}
	}
	if cfg.Port == 0 {
		cfg.Port = 21
	}
	if cfg.Port < 1 || cfg.Port > 65535 {
		return cfg, errors.New("FTP port must be between 1 and 65535")
	}
	if cfg.Timeout < 0 {
		return cfg, errors.New("FTP timeout must be positive")
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = defaultTimeout
	}
	if strings.ContainsAny(cfg.User+cfg.Password, "\r\n\x00") {
		return cfg, errors.New("FTP credentials contain an invalid character")
	}
	if cfg.User == "" {
		cfg.User = "anonymous"
	}
	return cfg, nil
}

func (c *client) Capabilities() remotefs.Capabilities { return remotefs.Capabilities{} }

func (c *client) connect(ctx context.Context) (*connection, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s := &connection{owner: c, sockets: make(map[*idleConn]struct{})}
	s.ctx, s.cancel = context.WithCancel(ctx)
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		s.cancel()
		return nil, fs.ErrClosed
	}
	c.connections[s] = struct{}{}
	c.mu.Unlock()
	stop := context.AfterFunc(ctx, s.abort)
	s.mu.Lock()
	s.stopWatch = stop
	aborted := s.aborted
	s.mu.Unlock()
	if aborted {
		stop()
		return nil, fs.ErrClosed
	}
	conn, err := ftpclient.Dial(c.address,
		ftpclient.DialWithDialFunc(s.dial),
		ftpclient.DialWithTimeout(c.cfg.Timeout),
		ftpclient.DialWithShutTimeout(c.cfg.Timeout),
		ftpclient.DialWithTrustPasvIP(false),
		// LIST preserves symlinks; the library's MLSD parser drops link types.
		ftpclient.DialWithDisabledMLSD(true),
		ftpclient.DialWithForceListHidden(true))
	if err != nil {
		s.abort()
		return nil, fmt.Errorf("FTP connection: %w", c.safeError(err))
	}
	s.ftp = conn
	if err := conn.Login(c.cfg.User, c.cfg.Password); err != nil {
		s.abort()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var code *textproto.Error
		if errors.As(err, &code) && code.Code == 530 {
			return nil, fmt.Errorf("FTP authentication failed: check username and password: %w", fs.ErrPermission)
		}
		return nil, fmt.Errorf("FTP login failed: %w", c.safeError(err))
	}
	return s, nil
}

func (c *client) keepAlive() {
	interval := min(c.cfg.Timeout, 30*time.Second)
	if interval < time.Second {
		interval = time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-c.done:
			return
		case <-ticker.C:
			if !c.opMu.TryLock() {
				continue
			}
			if c.isClosed() {
				c.opMu.Unlock()
				return
			}
			err := c.control.ftp.NoOp()
			c.opMu.Unlock()
			c.observe(err)
		}
	}
}

func (c *client) isClosed() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.closed }

func (c *client) shutdown(err error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed, c.waitErr = true, err
	conns := make([]*connection, 0, len(c.connections))
	for s := range c.connections {
		conns = append(conns, s)
	}
	close(c.done)
	c.mu.Unlock()
	// Close runs on the UI teardown path: never wait for a server's QUIT
	// response. Aborting also cancels active data sockets and upload pipes.
	for _, s := range conns {
		s.abort()
	}
	if err != nil {
		applog.L().Warn("FTP connection closed", zap.String("host", c.cfg.Host), zap.Error(err))
	}
}

func (c *client) Close() error { c.shutdown(nil); return nil }
func (c *client) Wait() error {
	<-c.done
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.waitErr
}

func (c *client) observe(err error) {
	if err == nil {
		return
	}
	var network net.Error
	var status *textproto.Error
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed) ||
		errors.As(err, &network) || errors.As(err, &status) && (status.Code == 421 || status.Code == 530) {
		c.shutdown(c.safeError(err))
	}
}

// FTP 550 covers both missing files and denied access. Only explicit missing-file
// messages count as absence; ambiguous refusals stay permission errors so a guard
// never treats an inaccessible destination as safe to overwrite.
func (c *client) pathError(op, name string, err error) error {
	if err == nil {
		return nil
	}
	var status *textproto.Error
	if errors.As(err, &status) {
		text := strings.ToLower(status.Msg)
		switch {
		case status.Code == 550 && (strings.Contains(text, "no such file") || strings.Contains(text, "not found") || strings.Contains(text, "does not exist") || strings.Contains(text, "cannot find")):
			err = fs.ErrNotExist
		case status.Code == 550 && strings.Contains(text, "exist"):
			err = fs.ErrExist
		case status.Code == 530 || status.Code == 550 || status.Code == 553:
			err = fs.ErrPermission
		}
	}
	return &os.PathError{Op: op, Path: name, Err: c.safeError(err)}
}

type redactedError struct {
	cause   error
	message string
}

func (e *redactedError) Error() string { return e.message }
func (e *redactedError) Unwrap() error { return e.cause }
func (c *client) safeError(err error) error {
	if err == nil || c.cfg.Password == "" {
		return err
	}
	message := strings.ReplaceAll(err.Error(), c.cfg.Password, "[redacted]")
	if message == err.Error() {
		return err
	}
	return &redactedError{cause: err, message: message}
}

func (c *client) absolute(name string) (string, error) {
	if strings.ContainsAny(name, "\r\n\x00") {
		return "", fs.ErrInvalid
	}
	if !path.IsAbs(name) {
		name = path.Join(c.home, name)
	}
	return path.Clean(name), nil
}

func (c *client) command(op, name string, run func(*ftpclient.ServerConn, string) error) error {
	p, err := c.absolute(name)
	if err != nil {
		return c.pathError(op, name, err)
	}
	c.opMu.Lock()
	defer c.opMu.Unlock()
	if c.isClosed() {
		return c.pathError(op, name, fs.ErrClosed)
	}
	err = run(c.control.ftp, p)
	c.observe(err)
	return c.pathError(op, name, err)
}

type connection struct {
	owner     *client
	ftp       *ftpclient.ServerConn
	ctx       context.Context
	cancel    context.CancelFunc
	mu        sync.Mutex
	aborted   bool
	stopWatch func() bool
	onAbort   func()
	sockets   map[*idleConn]struct{}
}

func (s *connection) dial(network, address string) (net.Conn, error) {
	_, portText, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return nil, errors.New("FTP server returned an invalid passive port")
	}
	dialer := net.Dialer{Timeout: s.owner.cfg.Timeout}
	raw, err := dialer.DialContext(s.ctx, network, address)
	if err != nil {
		return nil, err
	}
	conn := &idleConn{Conn: raw, owner: s, timeout: s.owner.cfg.Timeout}
	s.mu.Lock()
	if s.aborted {
		s.mu.Unlock()
		_ = raw.Close()
		return nil, fs.ErrClosed
	}
	s.sockets[conn] = struct{}{}
	s.mu.Unlock()
	return conn, nil
}

func (s *connection) abort() {
	s.mu.Lock()
	if s.aborted {
		s.mu.Unlock()
		return
	}
	s.aborted = true
	sockets := make([]*idleConn, 0, len(s.sockets))
	for conn := range s.sockets {
		sockets = append(sockets, conn)
	}
	onAbort, stop := s.onAbort, s.stopWatch
	s.mu.Unlock()
	s.cancel()
	if stop != nil {
		stop()
	}
	if onAbort != nil {
		onAbort()
	}
	for _, conn := range sockets {
		_ = conn.Close()
	}
	s.owner.mu.Lock()
	delete(s.owner.connections, s)
	s.owner.mu.Unlock()
}

func (s *connection) quit() error {
	defer s.abort()
	s.mu.Lock()
	aborted := s.aborted
	s.mu.Unlock()
	if aborted {
		return nil
	}
	return s.ftp.Quit()
}

func (s *connection) abortWith(fn func()) {
	s.mu.Lock()
	s.onAbort = fn
	aborted := s.aborted
	s.mu.Unlock()
	if aborted {
		fn()
	}
}

// Refresh deadlines for every read/write: slow transfers remain bounded by idle
// time without imposing a total-duration limit on large files.
type idleConn struct {
	net.Conn
	owner   *connection
	timeout time.Duration
}

func (c *idleConn) Read(p []byte) (int, error) {
	if err := c.SetReadDeadline(time.Now().Add(c.timeout)); err != nil {
		return 0, err
	}
	return c.Conn.Read(p)
}
func (c *idleConn) Write(p []byte) (int, error) {
	if err := c.SetWriteDeadline(time.Now().Add(c.timeout)); err != nil {
		return 0, err
	}
	return c.Conn.Write(p)
}
func (c *idleConn) Close() error {
	c.owner.mu.Lock()
	delete(c.owner.sockets, c)
	c.owner.mu.Unlock()
	return c.Conn.Close()
}
