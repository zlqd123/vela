package ssh

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pkg/sftp"
	cryptossh "golang.org/x/crypto/ssh"

	"github.com/ilaziness/vela/internal/termio"
)

// This server accepts only the SFTP subsystem: no PTY, shell, exec, env,
// agent forwarding, or global requests. Counters catch accidental probes too.
type sftpOnlyServer struct {
	listener    net.Listener
	signer      cryptossh.Signer
	allowSFTP   bool
	forbidden   atomic.Int64
	subsystems  atomic.Int64
	channels    atomic.Int64
	mu          sync.Mutex
	connections map[net.Conn]struct{}
	wg          sync.WaitGroup
}

func newSFTPOnlyServer(t *testing.T, allow bool) *sftpOnlyServer {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &sftpOnlyServer{
		listener: listener, signer: newTestSigner(t), allowSFTP: allow,
		connections: make(map[net.Conn]struct{}),
	}
	config := &cryptossh.ServerConfig{
		PasswordCallback: func(cryptossh.ConnMetadata, []byte) (*cryptossh.Permissions, error) { return nil, nil },
	}
	config.AddHostKey(s.signer)
	s.wg.Go(func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			s.mu.Lock()
			s.connections[conn] = struct{}{}
			s.mu.Unlock()
			s.wg.Go(func() { s.serve(conn, config) })
		}
	})
	t.Cleanup(func() {
		_ = listener.Close()
		s.disconnect()
		done := make(chan struct{})
		go func() { s.wg.Wait(); close(done) }()
		awaitSFTPClosed(t, done, "restricted server goroutines")
	})
	return s
}

func (s *sftpOnlyServer) serve(raw net.Conn, config *cryptossh.ServerConfig) {
	defer func() {
		_ = raw.Close()
		s.mu.Lock()
		delete(s.connections, raw)
		s.mu.Unlock()
	}()
	conn, channels, requests, err := cryptossh.NewServerConn(raw, config)
	if err != nil {
		return
	}
	defer conn.Close()
	s.wg.Go(func() {
		for req := range requests {
			s.forbidden.Add(1)
			_ = req.Reply(false, nil)
		}
	})
	for request := range channels {
		if request.ChannelType() != "session" {
			s.forbidden.Add(1)
			_ = request.Reject(cryptossh.UnknownChannelType, "SFTP only")
			continue
		}
		channel, requests, err := request.Accept()
		if err != nil {
			continue
		}
		s.channels.Add(1)
		s.wg.Go(func() {
			defer s.channels.Add(-1)
			defer channel.Close()
			started := false
			for req := range requests {
				var subsystem struct{ Name string }
				if req.Type != "subsystem" || cryptossh.Unmarshal(req.Payload, &subsystem) != nil || subsystem.Name != "sftp" {
					s.forbidden.Add(1)
					_ = req.Reply(false, nil)
					continue
				}
				s.subsystems.Add(1)
				if !s.allowSFTP || started {
					_ = req.Reply(false, nil)
					continue
				}
				started = true
				_ = req.Reply(true, nil)
				server := sftp.NewRequestServer(channel, sftp.InMemHandler())
				s.wg.Go(func() { defer server.Close(); _ = server.Serve() })
			}
		})
	}
}

func (s *sftpOnlyServer) disconnect() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for conn := range s.connections {
		_ = conn.Close()
	}
}

func (s *sftpOnlyServer) manager(t *testing.T) (*Manager, Endpoint) {
	t.Helper()
	addr := s.listener.Addr().(*net.TCPAddr)
	ep := Endpoint{
		Host: "127.0.0.1", Port: addr.Port, User: "files", Password: "test",
		// These terminal settings must never trigger requests through AsSFTP.
		ForwardAgent: true, StartupCmd: "echo terminal-startup", Env: map[string]string{"LANG": "test"},
	}
	knownHosts := filepath.Join(t.TempDir(), "known_hosts")
	line := fmt.Sprintf("%s %s %s\n", ep.Addr(), s.signer.PublicKey().Type(), base64.StdEncoding.EncodeToString(s.signer.PublicKey().Marshal()))
	if err := os.WriteFile(knownHosts, []byte(line), 0600); err != nil {
		t.Fatal(err)
	}
	manager := NewManager(nil, knownHosts, nil, nil)
	manager.SetOptions(Options{ServerAliveInterval: 0, DialTimeout: 3 * time.Second})
	t.Cleanup(manager.CloseAll)
	return manager, ep
}

func connectSFTPHandle(t *testing.T, manager *Manager, ep Endpoint) (*Session, SFTPSession) {
	t.Helper()
	id, err := manager.Connect([]Endpoint{ep}, ProxyConfig{})
	if err != nil {
		t.Fatal(err)
	}
	session, err := manager.GetSession(id)
	if err != nil {
		t.Fatal(err)
	}
	return session, AsSFTP(session)
}

func awaitSFTPClosed(t *testing.T, done <-chan struct{}, resource string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out closing %s", resource)
	}
}

func requireSFTPEventually(t *testing.T, check func() bool, resource string) {
	t.Helper()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	timeout := time.NewTimer(3 * time.Second)
	defer timeout.Stop()
	for {
		if check() {
			return
		}
		select {
		case <-ticker.C:
		case <-timeout.C:
			t.Fatalf("resource not released: %s", resource)
		}
	}
}

func requireSFTPReleased(t *testing.T, manager *Manager, session *Session, server *sftpOnlyServer) {
	t.Helper()
	if manager.HasSession(session.ID) {
		t.Fatal("logical SSH session retained")
	}
	if _, ok := manager.clients.Load(session.ClientKey); ok {
		t.Fatal("cached SSH client retained")
	}
	if _, ok := manager.keepAlives.Load(session.ClientKey); ok {
		t.Fatal("keepalive retained")
	}
	awaitSFTPClosed(t, session.transport.done(), "shared transport waiter")
	select {
	case data, ok := <-session.OutputChan:
		if ok {
			t.Fatalf("unused SSH output emitted %q", data)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("unused SSH output did not close")
	}
	requireSFTPEventually(t, func() bool { return server.channels.Load() == 0 }, "SSH channels")
	if got := server.forbidden.Load(); got != 0 {
		t.Fatalf("non-SFTP requests = %d, want 0", got)
	}
}

func TestSFTPSessionRestrictedServer(t *testing.T) {
	server := newSFTPOnlyServer(t, true)
	manager, ep := server.manager(t)
	session, handle := connectSFTPHandle(t, manager, ep)
	if handle.ID() != session.ID || handle.Label() != AsTermio(session).Label() || handle.Protocol() != termio.ProtocolSFTP {
		t.Fatalf("invalid handle: id=%q label=%q protocol=%q", handle.ID(), handle.Label(), handle.Protocol())
	}
	if handle.Stdin() != nil || handle.Output() != nil {
		t.Fatal("SFTP handle exposes terminal streams")
	}
	if !errors.Is(handle.Start(80, 24), ErrSFTPTerminalUnsupported) || !errors.Is(handle.Resize(120, 40), ErrSFTPTerminalUnsupported) {
		t.Fatal("SFTP handle accepted a terminal operation")
	}
	if session.session != nil || session.Stdin != nil {
		t.Fatal("terminal initialized by SFTP adapter")
	}
	if AsSFTP(session).Done() != handle.Done() {
		t.Fatal("repeated wraps do not share Done")
	}
	hub := termio.NewHub()
	hub.Register(handle)
	if entries := hub.Active(); len(entries) != 1 || entries[0].Protocol != termio.ProtocolSFTP {
		t.Fatalf("Hub entries = %+v", entries)
	}
	client, err := manager.GetClient(handle.ID())
	if err != nil {
		t.Fatal(err)
	}
	files, err := sftp.NewClient(client)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = files.Close() })
	if err := files.Mkdir("/data"); err != nil {
		t.Fatal(err)
	}
	file, err := files.Create("/data/hello.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(file, "pure sftp\n"); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	entries, err := files.ReadDir("/data")
	if err != nil || len(entries) != 1 || entries[0].Name() != "hello.txt" {
		t.Fatalf("ReadDir = %+v, %v", entries, err)
	}
	file, err = files.Open("/data/hello.txt")
	if err != nil {
		t.Fatal(err)
	}
	contents, err := io.ReadAll(file)
	_ = file.Close()
	if err != nil || string(contents) != "pure sftp\n" {
		t.Fatalf("ReadAll = %q, %v", contents, err)
	}
	if err := files.Rename("/data/hello.txt", "/data/renamed.txt"); err != nil {
		t.Fatal(err)
	}
	if err := files.Remove("/data/renamed.txt"); err != nil {
		t.Fatal(err)
	}
	if err := files.RemoveDirectory("/data"); err != nil {
		t.Fatal(err)
	}
	// Closing the final Hub handle must also close the still-open SFTP channel.
	if err := handle.Close(); err != nil {
		t.Fatal(err)
	}
	awaitSFTPClosed(t, handle.Done(), "SFTP handle")
	fileDone := make(chan struct{})
	go func() { _ = files.Wait(); close(fileDone) }()
	awaitSFTPClosed(t, fileDone, "SFTP client")
	hub.Unregister(handle.ID())
	if len(hub.Active()) != 0 {
		t.Fatal("Hub registration retained")
	}
	requireSFTPReleased(t, manager, session, server)
	if got := server.subsystems.Load(); got != 1 {
		t.Fatalf("SFTP subsystem requests = %d, want 1", got)
	}
}

func TestSFTPSessionSubsystemRejected(t *testing.T) {
	server := newSFTPOnlyServer(t, false)
	manager, ep := server.manager(t)
	session, handle := connectSFTPHandle(t, manager, ep)
	client, err := manager.GetClient(handle.ID())
	if err != nil {
		t.Fatal(err)
	}
	if files, err := sftp.NewClient(client); err == nil {
		_ = files.Close()
		t.Fatal("SFTP subsystem rejection ignored")
	}
	// NewClient closes its failed channel; the handle still owns the SSH client.
	requireSFTPEventually(t, func() bool { return server.channels.Load() == 0 }, "rejected subsystem channel")
	if err := handle.Close(); err != nil {
		t.Fatal(err)
	}
	awaitSFTPClosed(t, handle.Done(), "rejected SFTP handle")
	requireSFTPReleased(t, manager, session, server)
	if got := server.subsystems.Load(); got != 1 {
		t.Fatalf("SFTP subsystem requests = %d, want 1", got)
	}
}

func TestSFTPSessionSharesSSHClient(t *testing.T) {
	server := newSFTPOnlyServer(t, true)
	manager, ep := server.manager(t)
	first, handle := connectSFTPHandle(t, manager, ep)
	id, err := manager.Connect([]Endpoint{ep}, ProxyConfig{})
	if err != nil {
		t.Fatal(err)
	}
	second, err := manager.GetSession(id)
	if err != nil {
		t.Fatal(err)
	}
	terminal := AsTermio(second)
	if terminal.Protocol() != termio.ProtocolSSH || first.client != second.client || first.transport != second.transport {
		t.Fatal("SSH and SFTP handles do not share the cached client")
	}
	if err := handle.Close(); err != nil {
		t.Fatal(err)
	}
	awaitSFTPClosed(t, handle.Done(), "logical SFTP watcher while SSH remains open")
	select {
	case <-first.transport.done():
		t.Fatal("shared transport closed with another owner")
	default:
	}
	client, err := manager.GetClient(terminal.ID())
	if err != nil {
		t.Fatal(err)
	}
	files, err := sftp.NewClient(client)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := files.ReadDir("/"); err != nil {
		t.Fatal(err)
	}
	_ = files.Close()
	if err := terminal.Close(); err != nil {
		t.Fatal(err)
	}
	requireSFTPReleased(t, manager, second, server)
}

func TestSFTPSessionDone(t *testing.T) {
	for _, mode := range []string{"remote", "keepalive-drop", "close-all", "concurrent-close"} {
		t.Run(mode, func(t *testing.T) {
			server := newSFTPOnlyServer(t, true)
			manager, ep := server.manager(t)
			session, handle := connectSFTPHandle(t, manager, ep)
			switch mode {
			case "remote":
				server.disconnect()
			case "keepalive-drop":
				manager.dropClient(session.ClientKey)
			case "close-all":
				manager.CloseAll()
			case "concurrent-close":
				var wg sync.WaitGroup
				for range 8 {
					wg.Go(func() { _ = AsSFTP(session).Close() })
				}
				wg.Wait()
			}
			awaitSFTPClosed(t, handle.Done(), mode+" notification")
			if mode == "remote" || mode == "keepalive-drop" {
				// Mirrors the controller's teardown on a remote Done notification.
				if err := handle.Close(); err != nil {
					t.Fatal(err)
				}
			}
			requireSFTPReleased(t, manager, session, server)
		})
	}
}

func TestSFTPSessionNil(t *testing.T) {
	handle := AsSFTP(nil)
	if handle.ID() != "" || handle.Label() != "" || handle.Stdin() != nil || handle.Output() != nil || handle.Done() != nil {
		t.Fatal("nil SFTP handle exposes session state")
	}
	if err := handle.Close(); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(handle.Start(80, 24), ErrSFTPTerminalUnsupported) {
		t.Fatal("nil handle accepted terminal Start")
	}
}
