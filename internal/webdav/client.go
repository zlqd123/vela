package webdav

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/ilaziness/vela/internal/applog"
	"github.com/ilaziness/vela/internal/remotefs"
)

type client struct {
	base           *url.URL
	user, password string
	timeout        time.Duration
	http           *http.Client
	transport      *http.Transport
	ctx            context.Context
	cancel         context.CancelFunc
	once           sync.Once
}

var _ remotefs.Client = (*client)(nil)

// Dial authenticates with PROPFIND and requires the configured root to be a DAV
// collection. An ordinary HTTP endpoint cannot pass this handshake.
func Dial(cfg remotefs.Config) (remotefs.Client, error) {
	base, err := parseConfig(cfg)
	if err != nil {
		return nil, err
	}
	timeout := cfg.Timeout
	if timeout == 0 {
		timeout = defaultTimeout
	}
	ctx, cancel := context.WithCancel(context.Background())
	transport := &http.Transport{
		Proxy:             http.ProxyFromEnvironment,
		DialContext:       (&net.Dialer{Timeout: timeout, KeepAlive: 30 * time.Second}).DialContext,
		ForceAttemptHTTP2: true,
		MaxIdleConns:      8, MaxIdleConnsPerHost: 4,
		IdleConnTimeout: 90 * time.Second, TLSHandshakeTimeout: timeout,
		ResponseHeaderTimeout: timeout, ExpectContinueTimeout: time.Second,
	}
	c := &client{base: base, user: cfg.User, password: cfg.Password, timeout: timeout,
		transport: transport, ctx: ctx, cancel: cancel}
	c.http = &http.Client{Transport: transport, CheckRedirect: c.checkRedirect}
	info, err := c.Stat("/")
	if err == nil && !info.IsDir() {
		err = errors.New("webdav: configured root is not a collection")
	}
	if err != nil {
		_ = c.Close()
		applog.L().Debug("WebDAV connection failed", zap.Error(err))
		return nil, err
	}
	applog.L().Debug("WebDAV connected")
	return c, nil
}

func (c *client) resource(name string) (*url.URL, string, error) {
	p, err := virtualPath(name)
	if err != nil {
		return nil, "", err
	}
	u := *c.base
	u.Path = strings.TrimSuffix(c.base.Path, "/") + p
	if p == "/" {
		u.Path = c.base.Path
	}
	u.RawPath = escapedPath(u.Path)
	return &u, p, nil
}

func (c *client) scopedPath(u *url.URL) (string, error) {
	if !sameOrigin(c.base, u) || u.User != nil || u.Opaque != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", errors.New("webdav: URL leaves the configured endpoint")
	}
	p, err := decodedURLPath(u)
	if err != nil {
		return "", err
	}
	root := strings.TrimSuffix(c.base.Path, "/")
	if p == root || (root == "" && p == "/") {
		return "/", nil
	}
	if !strings.HasPrefix(p, root+"/") {
		return "", errors.New("webdav: URL leaves the configured root")
	}
	return strings.TrimPrefix(p, root), nil
}

func (c *client) checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("webdav: too many redirects")
	}
	if _, err := c.scopedPath(req.URL); err != nil {
		return err
	}
	if len(via) > 0 && req.Method != via[0].Method {
		// Collection URLs commonly add a trailing slash with 301. net/http
		// rewrites DAV verbs to GET; replay their bounded metadata bodies.
		original := via[0]
		if original.Body != nil && original.Body != http.NoBody {
			if original.GetBody == nil {
				return errors.New("webdav: redirect requires replaying a streamed body")
			}
			body, err := original.GetBody()
			if err != nil {
				return errors.New("webdav: cannot replay redirected request")
			}
			req.Body = body
			req.GetBody = original.GetBody
		}
		req.Method = original.Method
		req.ContentLength = original.ContentLength
	}
	if c.user != "" || c.password != "" {
		req.SetBasicAuth(c.user, c.password)
	}
	return nil
}

func (c *client) request(parent context.Context, method, name string, body io.Reader, headers http.Header) (*http.Response, context.CancelFunc, error) {
	u, _, err := c.resource(name)
	if err != nil {
		return nil, nil, err
	}
	var ctx context.Context
	var cancel context.CancelFunc
	if method == http.MethodGet || method == http.MethodPut {
		// Transfers may legitimately outlive the connection timeout. Transport
		// still bounds dialing, TLS and the wait for response headers.
		ctx, cancel = context.WithCancel(c.ctx)
	} else {
		ctx, cancel = context.WithTimeout(c.ctx, c.timeout)
	}
	stop := context.AfterFunc(parent, cancel)
	cleanup := func() { stop(); cancel() }
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		cleanup()
		return nil, nil, errors.New("webdav: invalid HTTP request")
	}
	for key, values := range headers {
		req.Header[key] = values
	}
	if c.user != "" || c.password != "" {
		req.SetBasicAuth(c.user, c.password)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		cleanup()
		if resp != nil {
			_ = resp.Body.Close()
		}
		return nil, nil, safeRequestError(method, err)
	}
	return resp, cleanup, nil
}

// Never surface url.Error or response bodies: servers may echo credentials,
// Authorization values, or a hostile Location header in them.
func safeRequestError(method string, err error) error {
	if errors.Is(err, context.Canceled) {
		return fmt.Errorf("webdav %s: %w", method, context.Canceled)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("webdav %s: %w", method, context.DeadlineExceeded)
	}
	var unknown x509.UnknownAuthorityError
	var invalid x509.CertificateInvalidError
	var hostname x509.HostnameError
	if errors.As(err, &unknown) || errors.As(err, &invalid) || errors.As(err, &hostname) {
		return fmt.Errorf("webdav %s: TLS certificate verification failed", method)
	}
	var network net.Error
	if errors.As(err, &network) && network.Timeout() {
		return fmt.Errorf("webdav %s: request timed out", method)
	}
	return fmt.Errorf("webdav %s: HTTP request failed", method)
}

type statusError struct {
	method string
	code   int
}

func (e *statusError) Error() string {
	return fmt.Sprintf("webdav %s: HTTP %d %s", e.method, e.code, http.StatusText(e.code))
}
func (e *statusError) Unwrap() error {
	switch e.code {
	case http.StatusNotFound, http.StatusGone:
		return fs.ErrNotExist
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusLocked:
		return fs.ErrPermission
	case http.StatusMethodNotAllowed, http.StatusNotImplemented:
		return remotefs.ErrUnsupported
	case http.StatusPreconditionFailed:
		return fs.ErrExist
	default:
		return nil
	}
}
func responseError(method string, code int) error { return &statusError{method: method, code: code} }
func succeeded(code int) bool                     { return code >= 200 && code < 300 && code != http.StatusMultiStatus }

func (c *client) Capabilities() remotefs.Capabilities { return remotefs.Capabilities{} }
func (c *client) Wait() error                         { <-c.ctx.Done(); return nil }
func (c *client) Close() error {
	c.once.Do(func() { c.cancel(); c.transport.CloseIdleConnections(); applog.L().Debug("WebDAV closed") })
	return nil
}
