package ssh

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/pkg/sftp"
)

func requireSFTPTestConnectionReleased(t *testing.T, server *sftpOnlyServer) {
	t.Helper()
	requireSFTPEventually(t, func() bool {
		server.mu.Lock()
		defer server.mu.Unlock()
		return len(server.connections) == 0 && server.channels.Load() == 0
	}, "temporary SFTP test connection")
	if got := server.forbidden.Load(); got != 0 {
		t.Fatalf("non-SFTP test requests = %d, want 0", got)
	}
}

func TestTestSFTPRestrictedServer(t *testing.T) {
	for _, allow := range []bool{true, false} {
		name := "allowed"
		if !allow {
			name = "rejected"
		}
		t.Run(name, func(t *testing.T) {
			server := newSFTPOnlyServer(t, allow)
			manager, ep := server.manager(t)
			err := manager.TestSFTP([]Endpoint{ep}, ProxyConfig{}, "")
			if (err == nil) != allow {
				t.Fatalf("TestSFTP error = %v, allow = %v", err, allow)
			}
			manager.clients.Range(func(_, _ any) bool { t.Error("test connection cached"); return true })
			manager.sessions.Range(func(_, _ any) bool { t.Error("test created logical session"); return true })
			manager.keepAlives.Range(func(_, _ any) bool { t.Error("test started keepalive"); return true })
			requireSFTPTestConnectionReleased(t, server)
			if got := server.subsystems.Load(); got != 1 {
				t.Fatalf("subsystem requests = %d, want 1", got)
			}
		})
	}
}

func TestTestSFTPPreservesExistingClient(t *testing.T) {
	server := newSFTPOnlyServer(t, true)
	manager, ep := server.manager(t)
	session, handle := connectSFTPHandle(t, manager, ep)
	if err := manager.TestSFTP([]Endpoint{ep}, ProxyConfig{}, ""); err != nil {
		t.Fatal(err)
	}
	client, err := manager.GetClient(handle.ID())
	if err != nil || client != session.client {
		t.Fatalf("existing client replaced: %v", err)
	}
	// The test uses its own authenticated transport and closes it before return.
	requireSFTPEventually(t, func() bool {
		server.mu.Lock()
		defer server.mu.Unlock()
		return len(server.connections) == 1
	}, "temporary connection alongside cached client")
	select {
	case <-handle.Done():
		t.Fatal("test closed existing connection")
	default:
	}
	files, err := sftp.NewClient(client)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := files.Getwd(); err != nil {
		t.Fatal(err)
	}
	_ = files.Close()
	if err := handle.Close(); err != nil {
		t.Fatal(err)
	}
	awaitSFTPClosed(t, handle.Done(), "existing SFTP handle")
	requireSFTPReleased(t, manager, session, server)
	if got := server.subsystems.Load(); got != 2 {
		t.Fatalf("subsystem requests = %d, want 2", got)
	}
}

type sftpTestHostKeyPrompter func(HostKeyPrompt) error

func (prompt sftpTestHostKeyPrompter) Prompt(p HostKeyPrompt) error { return prompt(p) }

func TestTestSFTPUsesWindowPrompter(t *testing.T) {
	server := newSFTPOnlyServer(t, true)
	_, ep := server.manager(t)
	defaultCalls, windowCalls := 0, 0
	manager := NewManager(nil, filepath.Join(t.TempDir(), "known_hosts"), sftpTestHostKeyPrompter(func(HostKeyPrompt) error {
		defaultCalls++
		return errors.New("default window must not receive SFTP trust prompt")
	}), nil)
	manager.SetOptions(Options{DialTimeout: 3 * time.Second})
	manager.RegisterWindowPrompters("sftp-window", sftpTestHostKeyPrompter(func(p HostKeyPrompt) error {
		windowCalls++
		return manager.SetHostKeyDecision(p.Host, true)
	}), nil)
	if err := manager.TestSFTP([]Endpoint{ep}, ProxyConfig{}, "sftp-window"); err != nil {
		t.Fatal(err)
	}
	if windowCalls != 1 || defaultCalls != 0 {
		t.Fatalf("prompts: window=%d default=%d", windowCalls, defaultCalls)
	}
	requireSFTPTestConnectionReleased(t, server)
}

func TestTestSFTPEmptyHops(t *testing.T) {
	manager := NewManager(nil, "", nil, nil)
	if err := manager.TestSFTP(nil, ProxyConfig{}, ""); err == nil {
		t.Fatal("empty SFTP hop chain accepted")
	}
}
