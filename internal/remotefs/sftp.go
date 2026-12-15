package remotefs

import (
	"io"

	"github.com/pkg/sftp"
)

// SFTPClient preserves SFTP operations while exposing protocol-independent streams.
type SFTPClient struct {
	*sftp.Client
}

var _ Client = (*SFTPClient)(nil)

func WrapSFTP(client *sftp.Client) *SFTPClient {
	return &SFTPClient{Client: client}
}

func (c *SFTPClient) Open(name string) (io.ReadCloser, error) {
	return c.Client.Open(name)
}

func (c *SFTPClient) Create(name string) (io.WriteCloser, error) {
	return c.Client.Create(name)
}

func (c *SFTPClient) OpenFile(name string, flags int) (io.WriteCloser, error) {
	return c.Client.OpenFile(name, flags)
}

func (c *SFTPClient) Capabilities() Capabilities {
	return Capabilities{Permissions: true, Ownership: true, Symlinks: true}
}
