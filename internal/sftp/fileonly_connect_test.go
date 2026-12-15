package sftp

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	pkgsftp "github.com/pkg/sftp"
	cryptossh "golang.org/x/crypto/ssh"

	"github.com/ilaziness/vela/internal/remotefs"
	sshengine "github.com/ilaziness/vela/internal/ssh"
	"github.com/ilaziness/vela/internal/transfer"
)

func TestConnectFilesOnlyUsesExistingSSHTransportAndWaitsForSubsystem(t *testing.T) {
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := cryptossh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	config := &cryptossh.ServerConfig{NoClientAuth: true}
	config.AddHostKey(signer)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var forbidden, subsystems atomic.Int64
	var workers sync.WaitGroup
	var rawMu sync.Mutex
	var rawConn net.Conn
	subsystem := make(chan cryptossh.Channel, 1)
	workers.Go(func() {
		raw, err := listener.Accept()
		if err != nil {
			return
		}
		rawMu.Lock()
		rawConn = raw
		rawMu.Unlock()
		defer raw.Close()
		conn, channels, globals, err := cryptossh.NewServerConn(raw, config)
		if err != nil {
			return
		}
		defer conn.Close()
		workers.Go(func() {
			for request := range globals {
				forbidden.Add(1)
				_ = request.Reply(false, nil)
			}
		})
		for request := range channels {
			if request.ChannelType() != "session" {
				forbidden.Add(1)
				_ = request.Reject(cryptossh.UnknownChannelType, "SFTP only")
				continue
			}
			channel, requests, err := request.Accept()
			if err != nil {
				continue
			}
			workers.Go(func() {
				defer channel.Close()
				for request := range requests {
					var payload struct{ Name string }
					if request.Type != "subsystem" || cryptossh.Unmarshal(request.Payload, &payload) != nil || payload.Name != "sftp" {
						forbidden.Add(1)
						_ = request.Reply(false, nil)
						continue
					}
					subsystems.Add(1)
					_ = request.Reply(true, nil)
					server := pkgsftp.NewRequestServer(channel, pkgsftp.InMemHandler())
					workers.Go(func() { _ = server.Serve(); _ = server.Close(); _ = channel.Close() })
					subsystem <- channel
				}
			})
		}
	})
	t.Cleanup(func() {
		_ = listener.Close()
		rawMu.Lock()
		if rawConn != nil {
			_ = rawConn.Close()
		}
		rawMu.Unlock()
		done := make(chan struct{})
		go func() { workers.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("restricted SSH server did not stop")
		}
	})
	endpoint := sshengine.Endpoint{
		Host: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port, User: "files", Password: "test",
		ForwardAgent: true, StartupCmd: "echo forbidden", Env: map[string]string{"LANG": "test"},
	}
	knownHosts := filepath.Join(t.TempDir(), "known_hosts")
	line := fmt.Sprintln(endpoint.Addr(), signer.PublicKey().Type(), base64.StdEncoding.EncodeToString(signer.PublicKey().Marshal()))
	if err := os.WriteFile(knownHosts, []byte(line), 0600); err != nil {
		t.Fatal(err)
	}
	sshManager := sshengine.NewManager(nil, knownHosts, nil, nil)
	sshManager.SetOptions(sshengine.Options{ServerAliveInterval: 0, DialTimeout: 3 * time.Second})
	t.Cleanup(sshManager.CloseAll)
	id, err := sshManager.Connect([]sshengine.Endpoint{endpoint}, sshengine.ProxyConfig{})
	if err != nil {
		t.Fatal(err)
	}
	manager := NewManager(nil, sshManager, transfer.NewRegistry(nil), nil)
	t.Cleanup(manager.CloseAll)
	if err := manager.ConnectFilesOnly(id, "owner"); err != nil {
		t.Fatal(err)
	}
	if err := manager.ConnectFilesOnly(id, "owner"); err != nil {
		t.Fatal(err)
	}
	if !manager.isFilesOnly(id) || manager.ownerKey(id) != "owner" {
		t.Fatal("mode/owner was not stored")
	}
	remote, err := manager.getSftpClient(id)
	if err != nil {
		t.Fatal(err)
	}
	client := remote.(*remotefs.SFTPClient).Client
	waiters := make(chan error, 2)
	for range 2 {
		go func() { waiters <- manager.Wait(id) }()
	}
	putRemote(t, client, "/folder/file.txt", "real SSH/SFTP data")
	if got := getRemote(t, client, "/folder/file.txt"); got != "real SSH/SFTP data" {
		t.Fatal(got)
	}
	if entries, err := manager.ListFiles(id, "/folder", true); err != nil || len(entries) != 1 {
		t.Fatalf("list while Wait is active=%v %v", entries, err)
	}
	select {
	case err := <-waiters:
		t.Fatalf("Wait returned before subsystem closed: %v", err)
	default:
	}
	select {
	case channel := <-subsystem:
		_ = channel.Close()
	case <-time.After(3 * time.Second):
		t.Fatal("subsystem not started")
	}
	for range 2 {
		select {
		case err := <-waiters:
			t.Logf("SFTP subsystem closed: %v", err)
		case <-time.After(3 * time.Second):
			t.Fatal("Wait did not detect closed SFTP subsystem")
		}
	}
	// The SFTP channel closing must not take down its shared SSH transport.
	sshClient, err := sshManager.GetClient(id)
	if err != nil {
		t.Fatal(err)
	}
	session, err := sshClient.NewSession()
	if err != nil {
		t.Fatalf("SFTP close killed SSH transport: %v", err)
	}
	_ = session.Close()
	if forbidden.Load() != 0 || subsystems.Load() != 1 {
		t.Fatalf("forbidden requests=%d subsystems=%d", forbidden.Load(), subsystems.Load())
	}
	manager.CloseSession(id)
	if manager.isFilesOnly(id) || manager.ownerKey(id) != "" {
		t.Fatal("CloseSession leaked session mode/owner")
	}
	if err := manager.Wait(id); err == nil {
		t.Fatal("Wait accepted a missing session")
	}
}

func TestFilesOnlyCloseAllClearsModesAndOwners(t *testing.T) {
	manager, _ := filesOnlyServer(t, nil)
	manager.fileOnly.Store("failed-connect", true)
	manager.CloseAll()
	manager.fileOnly.Range(func(key, _ any) bool { t.Errorf("mode leaked for %v", key); return true })
	if manager.ownerKey("s") != "" {
		t.Fatal("owner leaked")
	}
}
