package sshui

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	pkgsftp "github.com/pkg/sftp"
	cryptossh "golang.org/x/crypto/ssh"

	"github.com/ilaziness/vela/internal/ssh"
	"github.com/ilaziness/vela/internal/termio"
	"github.com/ilaziness/vela/ui/protocol"
)

// The server explicitly rejects terminal requests but can serve the SFTP
// subsystem. Client-close notifications also prove probes release resources.
type fileOnlyServer struct {
	listener    net.Listener
	config      *cryptossh.ServerConfig
	allowSFTP   bool
	mu          sync.Mutex
	connections map[net.Conn]struct{}
	wg          sync.WaitGroup
	active      atomic.Int32
	channels    atomic.Int32
	pty         atomic.Int32
	shell       atomic.Int32
	subsystems  atomic.Int32
	closed      chan struct{}
}

func newFileOnlyServer(t *testing.T, allowSFTP bool) (*fileOnlyServer, *ssh.Manager, protocol.Draft) {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := cryptossh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cfg := &cryptossh.ServerConfig{PasswordCallback: func(meta cryptossh.ConnMetadata, password []byte) (*cryptossh.Permissions, error) {
		if meta.User() != "alice" || string(password) != "secret" {
			return nil, fmt.Errorf("bad credentials")
		}
		return nil, nil
	}}
	cfg.AddHostKey(signer)
	server := &fileOnlyServer{listener: listener, config: cfg, allowSFTP: allowSFTP, connections: make(map[net.Conn]struct{}), closed: make(chan struct{}, 16)}
	server.wg.Add(1)
	go server.accept()
	t.Cleanup(func() {
		_ = listener.Close()
		server.mu.Lock()
		for conn := range server.connections {
			_ = conn.Close()
		}
		server.mu.Unlock()
		server.wg.Wait()
	})
	known := filepath.Join(t.TempDir(), "known_hosts")
	line := fmt.Sprintf("%s %s %s\n", listener.Addr().String(), signer.PublicKey().Type(), base64.StdEncoding.EncodeToString(signer.PublicKey().Marshal()))
	if err := os.WriteFile(known, []byte(line), 0600); err != nil {
		t.Fatal(err)
	}
	manager := ssh.NewManager(nil, known, nil, nil)
	t.Cleanup(manager.CloseAll)
	host, port, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	n, err := strconv.Atoi(port)
	if err != nil {
		t.Fatal(err)
	}
	draft := protocol.Draft{Protocol: termio.ProtocolSFTP, Payload: &Payload{Host: host, Port: n, User: "alice", Password: "secret"}}
	return server, manager, draft
}

func (s *fileOnlyServer) accept() {
	defer s.wg.Done()
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		s.connections[conn] = struct{}{}
		s.mu.Unlock()
		s.active.Add(1)
		s.wg.Add(1)
		go s.serve(conn)
	}
}

func (s *fileOnlyServer) serve(conn net.Conn) {
	defer s.wg.Done()
	var channelWG sync.WaitGroup
	defer func() {
		_ = conn.Close()
		channelWG.Wait()
		s.mu.Lock()
		delete(s.connections, conn)
		s.mu.Unlock()
		s.active.Add(-1)
		s.closed <- struct{}{}
	}()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	server, channels, requests, err := cryptossh.NewServerConn(conn, s.config)
	if err != nil {
		return
	}
	_ = conn.SetDeadline(time.Time{})
	defer server.Close()
	channelWG.Add(1)
	go func() { defer channelWG.Done(); cryptossh.DiscardRequests(requests) }()
	for channel := range channels {
		if channel.ChannelType() != "session" {
			_ = channel.Reject(cryptossh.UnknownChannelType, "session only")
			continue
		}
		ch, reqs, err := channel.Accept()
		if err != nil {
			continue
		}
		s.channels.Add(1)
		channelWG.Add(1)
		go func() {
			defer channelWG.Done()
			defer s.channels.Add(-1)
			defer ch.Close()
			for req := range reqs {
				switch req.Type {
				case "pty-req":
					s.pty.Add(1)
				case "shell":
					s.shell.Add(1)
				case "subsystem":
					s.subsystems.Add(1)
					var name struct{ Name string }
					if err := cryptossh.Unmarshal(req.Payload, &name); err == nil && name.Name == "sftp" && s.allowSFTP {
						_ = req.Reply(true, nil)
						ftp := pkgsftp.NewRequestServer(ch, pkgsftp.InMemHandler())
						_ = ftp.Serve()
						_ = ftp.Close()
						return
					}
				}
				_ = req.Reply(false, nil)
			}
		}()
	}
}

func (s *fileOnlyServer) assertClientClosed(t *testing.T) {
	t.Helper()
	select {
	case <-s.closed:
	case <-time.After(5 * time.Second):
		t.Fatal("temporary SSH client was left open")
	}
	if got := s.active.Load(); got != 0 {
		t.Fatalf("active SSH clients = %d", got)
	}
	if got := s.channels.Load(); got != 0 {
		t.Fatalf("active session channels = %d", got)
	}
}

func (s *fileOnlyServer) assertNoTerminal(t *testing.T) {
	t.Helper()
	if pty, shell := s.pty.Load(), s.shell.Load(); pty != 0 || shell != 0 {
		t.Fatalf("unexpected terminal requests: pty=%d shell=%d", pty, shell)
	}
}

func TestSFTPConnectorOnServerRejectingTerminals(t *testing.T) {
	server, manager, draft := newFileOnlyServer(t, true)
	hub := termio.NewHub()
	connector := NewSFTPConnector(manager, hub, nil, nil)
	if err := connector.Test(context.Background(), draft); err != nil {
		t.Fatalf("SFTP Test: %v", err)
	}
	server.assertClientClosed(t)
	if len(hub.Active()) != 0 {
		t.Fatal("Test retained a session")
	}
	if got := server.subsystems.Load(); got != 1 {
		t.Fatalf("SFTP probes=%d, want 1", got)
	}
	server.assertNoTerminal(t)

	session, err := connector.Connect(context.Background(), draft)
	if err != nil {
		t.Fatal(err)
	}
	if session.Protocol() != termio.ProtocolSFTP || len(hub.Active()) != 1 || hub.Active()[0].Protocol != termio.ProtocolSFTP {
		t.Fatal("SFTP session was not registered as SFTP")
	}
	if err := session.Start(80, 24); err == nil {
		t.Fatal("SFTP adapter must reject terminal start")
	}
	server.assertNoTerminal(t)
	client, err := manager.GetClient(session.ID())
	if err != nil {
		t.Fatal(err)
	}
	ftp, err := pkgsftp.NewClient(client)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ftp.Getwd(); err != nil {
		t.Fatal(err)
	}
	if err := ftp.Close(); err != nil {
		t.Fatal(err)
	}
	if err := session.Close(); err != nil {
		t.Fatal(err)
	}
	hub.Unregister(session.ID())
	server.assertClientClosed(t)
	if manager.HasSession(session.ID()) || len(hub.Active()) != 0 {
		t.Fatal("closed SFTP session retained")
	}
	server.assertNoTerminal(t)
}

func TestSFTPConnectorFailsWhenSubsystemDisabled(t *testing.T) {
	server, manager, draft := newFileOnlyServer(t, false)
	hub := termio.NewHub()
	if err := NewSFTPConnector(manager, hub, nil, nil).Test(context.Background(), draft); err == nil {
		t.Fatal("SSH authentication must not imply SFTP success")
	}
	server.assertClientClosed(t)
	if server.subsystems.Load() != 1 || len(hub.Active()) != 0 {
		t.Fatal("SFTP probe did not validate the subsystem or leaked a session")
	}
	server.assertNoTerminal(t)

	draft.Protocol = termio.ProtocolSSH
	if err := NewConnector(manager, hub, nil, nil).Test(context.Background(), draft); err != nil {
		t.Fatalf("SSH Test should only authenticate: %v", err)
	}
	server.assertClientClosed(t)
	if server.subsystems.Load() != 1 {
		t.Fatal("SSH Test unexpectedly opened a subsystem")
	}
	server.assertNoTerminal(t)
}
