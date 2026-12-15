package sftp

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"testing"

	"github.com/ilaziness/vela/internal/remotefs"
)

// wrappedNotExistClient reproduces WebDAV's 404 error shape: Stat, Lstat and
// friends return an error that is not an *os.PathError but unwraps to
// fs.ErrNotExist. os.IsNotExist does not follow that chain; errors.Is does.
type wrappedNotExistClient struct {
	remotefs.Client
	missing  map[string]bool
	mkdirAll []string
}

func (c *wrappedNotExistClient) Stat(name string) (os.FileInfo, error) {
	if c.missing[name] {
		return nil, fmt.Errorf("remote missing: %w", fs.ErrNotExist)
	}
	return c.Client.Stat(name)
}

func (c *wrappedNotExistClient) Lstat(name string) (os.FileInfo, error) {
	if c.missing[name] {
		return nil, fmt.Errorf("remote missing: %w", fs.ErrNotExist)
	}
	return c.Client.Lstat(name)
}

func (c *wrappedNotExistClient) MkdirAll(name string) error {
	c.mkdirAll = append(c.mkdirAll, name)
	return nil
}

func TestWrappedNotExistFixtureMatchesWebDAVShape(t *testing.T) {
	err := fmt.Errorf("remote missing: %w", fs.ErrNotExist)
	if os.IsNotExist(err) {
		t.Fatal("fixture does not reproduce the WebDAV shape: os.IsNotExist matched")
	}
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("fixture error does not unwrap to fs.ErrNotExist")
	}
}

func TestUploadConflictsAcceptsWrappedNotExist(t *testing.T) {
	manager, raw := clipboardServer(t, nil, nil)
	client := &wrappedNotExistClient{
		Client:  remotefs.WrapSFTP(raw),
		missing: map[string]bool{"/destination/new.txt": true},
	}
	if err := manager.AttachRemote("remote", "remote-owner", client); err != nil {
		t.Fatal(err)
	}
	conflicts, err := manager.UploadConflicts("remote", "/destination", []string{"/local/new.txt"})
	if err != nil {
		t.Fatalf("UploadConflicts: %v", err)
	}
	if len(conflicts) != 0 {
		t.Fatalf("conflicts = %v; want none", conflicts)
	}
}

func TestEnsureRemoteDirExistsAcceptsWrappedNotExist(t *testing.T) {
	manager, raw := clipboardServer(t, nil, nil)
	client := &wrappedNotExistClient{
		Client:  remotefs.WrapSFTP(raw),
		missing: map[string]bool{"/destination/newdir": true},
	}
	if err := manager.ensureRemoteDirExists(client, "/destination/newdir"); err != nil {
		t.Fatalf("ensureRemoteDirExists: %v", err)
	}
	if len(client.mkdirAll) != 1 || client.mkdirAll[0] != "/destination/newdir" {
		t.Fatalf("MkdirAll calls = %v; want [/destination/newdir]", client.mkdirAll)
	}
}

func TestValidateRemotePasteAcceptsWrappedNotExist(t *testing.T) {
	_, raw := clipboardServer(t, nil, nil)
	putRemote(t, raw, "/source/a.txt", "a")
	putRemote(t, raw, "/destination/keep.txt", "keep")
	client := &wrappedNotExistClient{
		Client:  remotefs.WrapSFTP(raw),
		missing: map[string]bool{"/destination/a.txt": true},
	}
	if err := validateRemotePaste(client, []string{"/source/a.txt"}, "/destination", false); err != nil {
		t.Fatalf("validateRemotePaste: %v", err)
	}
}
