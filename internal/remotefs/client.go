// Package remotefs defines the file operations shared by SFTP, FTP and WebDAV.
package remotefs

import (
	"context"
	"errors"
	"io"
	"os"
	"time"
)

var ErrUnsupported = errors.New("operation is not supported by this file protocol")

type Config struct {
	Host     string
	Port     int
	User     string
	Password string
	Timeout  time.Duration
}

type Capabilities struct {
	Permissions bool
	Ownership   bool
	Symlinks    bool
}

// Client streams file contents; implementations must not buffer whole transfers.
// Paths are slash-separated and relative to the configured remote root.
type Client interface {
	ReadDir(string) ([]os.FileInfo, error)
	ReadDirContext(context.Context, string) ([]os.FileInfo, error)
	Stat(string) (os.FileInfo, error)
	Lstat(string) (os.FileInfo, error)
	Open(string) (io.ReadCloser, error)
	Create(string) (io.WriteCloser, error)
	OpenFile(string, int) (io.WriteCloser, error)
	Mkdir(string) error
	MkdirAll(string) error
	Remove(string) error
	RemoveDirectory(string) error
	RemoveAll(string) error
	Rename(string, string) error
	Chmod(string, os.FileMode) error
	Chown(string, int, int) error
	Getwd() (string, error)
	RealPath(string) (string, error)
	ReadLink(string) (string, error)
	Symlink(string, string) error
	HasExtension(string) (string, bool)
	PosixRename(string, string) error
	Wait() error
	Close() error
}

type CapabilityClient interface{ Capabilities() Capabilities }

// Features defaults to SFTP's abilities for legacy adapters and test fixtures.
func Features(client Client) Capabilities {
	if c, ok := client.(CapabilityClient); ok {
		return c.Capabilities()
	}
	return Capabilities{Permissions: true, Ownership: true, Symlinks: true}
}
