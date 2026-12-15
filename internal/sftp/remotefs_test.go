package sftp

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ilaziness/vela/internal/remotefs"
	"github.com/ilaziness/vela/internal/transfer"
)

// This fixture behaves like FTP/WebDAV for metadata but keeps the real SFTP
// request server beneath it, so the generic copy still exercises real streams.
type noMetadataClient struct {
	remotefs.Client
	metadataCalls atomic.Int64
	closed        atomic.Bool
}

func (*noMetadataClient) Capabilities() remotefs.Capabilities { return remotefs.Capabilities{} }
func (c *noMetadataClient) Chmod(string, os.FileMode) error {
	c.metadataCalls.Add(1)
	return remotefs.ErrUnsupported
}
func (c *noMetadataClient) Chown(string, int, int) error {
	c.metadataCalls.Add(1)
	return remotefs.ErrUnsupported
}
func (c *noMetadataClient) Close() error {
	c.closed.Store(true)
	return c.Client.Close()
}

func TestAttachedRemoteCopiesWithoutMetadataAndRetainsClipboard(t *testing.T) {
	manager, raw := clipboardServer(t, nil, nil)
	client := &noMetadataClient{Client: remotefs.WrapSFTP(raw)}
	if err := manager.AttachRemote("remote", "remote-owner", client); err != nil {
		t.Fatal(err)
	}
	if !manager.isFilesOnly("remote") || manager.ownerKey("remote") != "remote-owner" {
		t.Fatal("attachment did not bind file-only mode and queue owner")
	}
	if got := manager.Capabilities("remote"); got != (remotefs.Capabilities{}) {
		t.Fatalf("unexpected metadata capabilities: %+v", got)
	}
	if err := manager.AttachRemote("remote", "other", client); err == nil {
		t.Fatal("duplicate attachment was accepted")
	}
	manager.execFn = func(context.Context, string, string, time.Duration, int) (string, error) {
		t.Error("file-only client attempted remote exec")
		return "", nil
	}
	if _, err := manager.execRemote("remote", "echo forbidden"); err == nil {
		t.Fatal("remote exec accepted an attached file-only client")
	}
	putRemote(t, raw, "/source/nested/data.txt", "new contents")
	putRemote(t, raw, "/destination/source/retained.txt", "existing contents")
	if err := manager.CopyRemotePaths("remote", []string{"/source"}, "/destination"); err != nil {
		t.Fatal(err)
	}
	if getRemote(t, raw, "/destination/source/nested/data.txt") != "new contents" ||
		getRemote(t, raw, "/destination/source/retained.txt") != "existing contents" {
		t.Fatal("copy did not merge source and destination")
	}
	if err := manager.MoveRemotePaths("remote", []string{"/source"}, "/destination"); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Lstat("/source"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("move retained source: %v", err)
	}
	assertNoPasteStage(t, raw)
	stage := t.TempDir()
	export, err := manager.ExportClipboard(context.Background(), "remote", []string{"/destination/source/nested/data.txt"}, stage)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(export.Paths[0]); err != nil {
		t.Fatal(err)
	}
	if err := manager.FinishClipboardExportMove(context.Background(), "remote", export); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Lstat("/destination/source/nested/data.txt"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("confirmed external move retained source: %v", err)
	}
	if err := manager.Chmod("remote", "/destination", 0755); !errors.Is(err, remotefs.ErrUnsupported) {
		t.Fatalf("chmod: %v", err)
	}
	if err := manager.Chown("remote", "/destination", 1, 1); !errors.Is(err, remotefs.ErrUnsupported) {
		t.Fatalf("chown: %v", err)
	}
	if calls := client.metadataCalls.Load(); calls != 0 {
		t.Fatalf("unsupported metadata calls: %d", calls)
	}
	waited := make(chan error, 1)
	go func() { waited <- manager.Wait("remote") }()
	manager.CloseSession("remote")
	select {
	case waitErr := <-waited:
		if waitErr != nil {
			t.Logf("closed file transport released Wait: %v", waitErr)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("closing attached client did not release Wait")
	}
	if !client.closed.Load() || manager.isFilesOnly("remote") || manager.ownerKey("remote") != "" {
		t.Fatal("close did not release client, mode, and owner")
	}
}

type closeFailureClient struct {
	remotefs.Client
	failure error
}

type closeFailureWriter struct {
	io.WriteCloser
	failure error
}

func (w closeFailureWriter) Close() error { return errors.Join(w.WriteCloser.Close(), w.failure) }
func (c *closeFailureClient) Create(name string) (io.WriteCloser, error) {
	writer, err := c.Client.Create(name)
	if err != nil {
		return nil, err
	}
	return closeFailureWriter{WriteCloser: writer, failure: c.failure}, nil
}

func TestUploadAndCreateFileReportFinalRemoteResponse(t *testing.T) {
	manager, raw := clipboardServer(t, nil, nil)
	failure := errors.New("final remote upload response failed")
	client := &closeFailureClient{Client: remotefs.WrapSFTP(raw), failure: failure}
	if err := manager.AttachRemote("remote", "owner", client); err != nil {
		t.Fatal(err)
	}
	if err := raw.Mkdir("/destination"); err != nil {
		t.Fatal(err)
	}
	local := filepath.Join(t.TempDir(), "data.txt")
	if err := os.WriteFile(local, []byte("contents"), 0600); err != nil {
		t.Fatal(err)
	}
	tracker, err := manager.newTracker("remote", transfer.TypeUpload, local, "/destination/data.txt", 8, transfer.NewOpts{})
	if err != nil {
		t.Fatal(err)
	}
	err = manager.uploadFile("remote", local, "/destination", tracker)
	manager.stopTracker(tracker, err)
	if !errors.Is(err, failure) {
		t.Fatalf("upload lost Close error: %v", err)
	}
	if err := tracker.Wait(); !errors.Is(err, failure) {
		t.Fatalf("tracker reported success: %v", err)
	}
	if err := manager.CreateFile("remote", "/destination/empty.txt"); !errors.Is(err, failure) {
		t.Fatalf("CreateFile lost Close error: %v", err)
	}
}
