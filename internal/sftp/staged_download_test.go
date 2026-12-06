package sftp

import (
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	pkgsftp "github.com/pkg/sftp"
	"go.uber.org/zap"

	"github.com/ilaziness/vela/internal/filedrag"
	"github.com/ilaziness/vela/internal/localfs"
	"github.com/ilaziness/vela/internal/transfer"
)

func TestDownloadsReachLocalFoldersWithUnavailableSystemTemp(t *testing.T) {
	root := t.TempDir()
	blocked := filepath.Join(root, "blocked-temp")
	if err := os.WriteFile(blocked, []byte("not a directory"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"TMP", "TEMP", "TMPDIR"} {
		t.Setenv(key, blocked)
	}
	clientConn, serverConn := net.Pipe()
	server := pkgsftp.NewRequestServer(serverConn, pkgsftp.InMemHandler())
	go func() { _ = server.Serve() }()
	t.Cleanup(func() {
		_ = clientConn.Close()
		_ = server.Close()
	})
	client, err := pkgsftp.NewClientPipe(clientConn, clientConn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	if err := client.MkdirAll("/folder/sub"); err != nil {
		t.Fatal(err)
	}
	fixtures := map[string]string{
		"/file.txt":              "single remote file",
		"/folder/sub/nested.txt": "nested remote file",
	}
	for name, contents := range fixtures {
		file, err := client.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.Write([]byte(contents)); err != nil {
			_ = file.Close()
			t.Fatal(err)
		}
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
	}
	mgr := NewManager(zap.NewNop(), nil, transfer.NewRegistry(nil), nil)
	mgr.clients.Store("test-session", client)
	for _, mode := range []string{"local-pane", "outside-window"} {
		t.Run(mode, func(t *testing.T) {
			target := filepath.Join(root, mode)
			if mode == "outside-window" {
				var err error
				target, err = filedrag.StageDir(filepath.Join(root, "app-data"))
				if err != nil {
					t.Fatal(err)
				}
				staged := target
				t.Cleanup(func() { filedrag.DiscardStaged(staged, 0) })
			}
			trackers, err := mgr.StageDownloads("test-session", target, []string{"/file.txt", "/folder"})
			if err != nil || len(trackers) != 2 {
				t.Fatalf("queue downloads: trackers=%d err=%v", len(trackers), err)
			}
			for _, tracker := range trackers {
				done := make(chan error, 1)
				go func() { done <- tracker.Wait() }()
				select {
				case err := <-done:
					if err != nil {
						t.Fatalf("download failed: %v", err)
					}
				case <-time.After(5 * time.Second):
					t.Fatal("download did not finish")
				}
			}
			if mode == "outside-window" {
				destination := filepath.Join(root, "explorer-destination")
				if err := os.MkdirAll(destination, 0700); err != nil {
					t.Fatal(err)
				}
				paths := []string{filepath.Join(target, "file.txt"), filepath.Join(target, "folder")}
				if _, err := localfs.CopyPaths(destination, paths, false); err != nil {
					t.Fatalf("copy staged files to local destination: %v", err)
				}
				target = destination
			}
			for name, want := range fixtures {
				got, err := os.ReadFile(filepath.Join(target, filepath.FromSlash(name[1:])))
				if err != nil || string(got) != want {
					t.Fatalf("downloaded %s: got=%q err=%v", name, got, err)
				}
			}
		})
	}
}
