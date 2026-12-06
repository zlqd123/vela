package sftp

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	pkgsftp "github.com/pkg/sftp"
	"go.uber.org/zap"

	"github.com/ilaziness/vela/internal/transfer"
)

// Run the same compiled test from Low and Medium labeled files to catch
// delivery metadata failures that disappear when go test uses Windows TEMP.
func TestDownloadDestinationIntegrity(t *testing.T) {
	destination := os.Getenv("VELA_DOWNLOAD_PROBE_DEST")
	if destination == "" {
		t.Skip("opt-in Windows executable-integrity regression")
	}
	denied := os.Getenv("VELA_DOWNLOAD_PROBE_EXPECT_DENIED") == "1"
	name := fmt.Sprintf(".vela-下载验证-%d.txt", time.Now().UnixNano())
	target := filepath.Join(destination, name)
	t.Cleanup(func() { _ = os.Remove(target) })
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
	remote, err := client.Create("/" + name)
	if err != nil {
		t.Fatal(err)
	}
	const contents = "Vela real SFTP protocol download integrity regression\n"
	if _, err := remote.Write([]byte(contents)); err != nil {
		_ = remote.Close()
		t.Fatal(err)
	}
	if err := remote.Close(); err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(zap.NewNop(), nil, transfer.NewRegistry(nil), nil)
	mgr.clients.Store("integrity-regression", client)
	trackers, err := mgr.StageDownloads("integrity-regression", destination, []string{"/" + name})
	if err != nil || len(trackers) != 1 {
		t.Fatalf("start download: trackers=%d err=%v", len(trackers), err)
	}
	done := make(chan error, 1)
	go func() { done <- trackers[0].Wait() }()
	select {
	case err = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("download did not finish")
	}
	if denied {
		if !errors.Is(err, fs.ErrPermission) {
			t.Fatalf("expected local Windows write denial, got %v", err)
		}
		t.Logf("EXPECTED_LOW_WRITE_DENIAL %v", err)
		return
	}
	if err != nil {
		t.Fatalf("normal-integrity SFTP download failed: %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != contents {
		t.Fatalf("download contents: got=%q err=%v", got, err)
	}
	t.Logf("MEDIUM_DOWNLOAD_OK %s bytes=%d", destination, len(got))
}
