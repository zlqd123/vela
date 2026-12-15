package webdav

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"strings"
	"sync"

	"github.com/ilaziness/vela/internal/remotefs"
)

type readStream struct {
	body   io.ReadCloser
	cancel context.CancelFunc
	once   sync.Once
	err    error
}

func (s *readStream) Read(p []byte) (int, error) {
	n, err := s.body.Read(p)
	if err != nil {
		_ = s.Close()
		if !errors.Is(err, io.EOF) {
			err = safeRequestError("GET", err)
		}
	}
	return n, err
}
func (s *readStream) Close() error {
	s.once.Do(func() { s.cancel(); s.err = s.body.Close() })
	return s.err
}

func (c *client) Open(name string) (io.ReadCloser, error) {
	resp, cleanup, err := c.request(context.Background(), "GET", name, nil, nil)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		cleanup()
		return nil, responseError("GET", resp.StatusCode)
	}
	return &readStream{body: resp.Body, cancel: cleanup}, nil
}

type writeStream struct {
	writer *io.PipeWriter
	done   chan struct{}
	once   sync.Once
	err    error
}

func (s *writeStream) Write(p []byte) (int, error) { return s.writer.Write(p) }

// Close finishes the request body and waits for PUT's final HTTP status.
func (s *writeStream) Close() error {
	s.once.Do(func() { _ = s.writer.Close(); <-s.done })
	return s.err
}

func (c *client) Create(name string) (io.WriteCloser, error) {
	return c.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC)
}
func (c *client) OpenFile(name string, flags int) (io.WriteCloser, error) {
	allowed := os.O_WRONLY | os.O_CREATE | os.O_TRUNC | os.O_EXCL
	if flags&os.O_WRONLY == 0 || flags & ^allowed != 0 || flags&os.O_EXCL != 0 && flags&os.O_CREATE == 0 {
		return nil, remotefs.ErrUnsupported
	}
	if _, _, err := c.resource(name); err != nil {
		return nil, err
	}
	if err := c.ctx.Err(); err != nil {
		return nil, fs.ErrClosed
	}
	// PUT replaces a whole file. Check existence as well as sending conditions,
	// since some DAV servers ignore conditional request headers.
	if flags&os.O_EXCL != 0 || flags&os.O_CREATE == 0 {
		_, statErr := c.Stat(name)
		if statErr == nil && flags&os.O_EXCL != 0 {
			return nil, fs.ErrExist
		}
		if statErr != nil && (!errors.Is(statErr, fs.ErrNotExist) || flags&os.O_CREATE == 0) {
			return nil, statErr
		}
	}
	if flags&os.O_EXCL == 0 && flags&os.O_TRUNC == 0 {
		return nil, remotefs.ErrUnsupported
	}
	headers := http.Header{"Content-Type": {"application/octet-stream"}}
	if flags&os.O_EXCL != 0 {
		headers.Set("If-None-Match", "*")
	}
	if flags&os.O_CREATE == 0 {
		headers.Set("If-Match", "*")
	}
	reader, writer := io.Pipe()
	stream := &writeStream{writer: writer, done: make(chan struct{})}
	go func() {
		defer close(stream.done)
		resp, cleanup, err := c.request(context.Background(), "PUT", name, reader, headers)
		if err == nil {
			if !succeeded(resp.StatusCode) {
				err = responseError("PUT", resp.StatusCode)
			}
			_ = resp.Body.Close()
			cleanup()
		}
		stream.err = err
		_ = reader.CloseWithError(err)
	}()
	return stream, nil
}

func (c *client) mutate(method, name string, headers http.Header) error {
	resp, cleanup, err := c.request(context.Background(), method, name, nil, headers)
	if err != nil {
		return err
	}
	defer cleanup()
	defer resp.Body.Close()
	if !succeeded(resp.StatusCode) {
		return responseError(method, resp.StatusCode)
	}
	return nil
}
func (c *client) Mkdir(name string) error { return c.mutate("MKCOL", name, nil) }
func (c *client) MkdirAll(name string) error {
	p, err := virtualPath(name)
	if err != nil {
		return err
	}
	if p == "/" {
		return nil
	}
	current := ""
	for _, part := range strings.Split(strings.TrimPrefix(p, "/"), "/") {
		current += "/" + part
		if err := c.Mkdir(current); err != nil {
			st, statErr := c.Stat(current)
			if statErr != nil || !st.IsDir() {
				return err
			}
		}
	}
	return nil
}
func (c *client) Remove(name string) error {
	p, err := virtualPath(name)
	if err != nil {
		return err
	}
	if p == "/" {
		return fs.ErrPermission
	}
	return c.mutate("DELETE", p, nil)
}
func (c *client) RemoveDirectory(name string) error {
	info, err := c.Stat(name)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("webdav: resource is not a directory")
	}
	entries, err := c.ReadDir(name)
	if err != nil {
		return err
	}
	if len(entries) != 0 {
		return errors.New("webdav: directory is not empty")
	}
	return c.Remove(name)
}
func (c *client) RemoveAll(name string) error {
	err := c.Remove(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}
func (c *client) move(oldname, newname string, overwrite bool) error {
	_, old, err := c.resource(oldname)
	if err != nil {
		return err
	}
	dest, newPath, err := c.resource(newname)
	if err != nil {
		return err
	}
	if old == "/" || newPath == "/" {
		return fs.ErrPermission
	}
	if old == newPath {
		return nil
	}
	value := "F"
	if overwrite {
		value = "T"
	}
	return c.mutate("MOVE", old, http.Header{"Destination": {dest.String()}, "Overwrite": {value}})
}
func (c *client) Rename(oldname, newname string) error      { return c.move(oldname, newname, false) }
func (c *client) PosixRename(oldname, newname string) error { return c.move(oldname, newname, true) }
func (c *client) HasExtension(name string) (string, bool) {
	if name == "posix-rename@openssh.com" {
		return "1", true
	}
	return "", false
}
func (c *client) Getwd() (string, error) {
	if c.ctx.Err() != nil {
		return "", fs.ErrClosed
	}
	return "/", nil
}
func (c *client) RealPath(name string) (string, error) {
	if c.ctx.Err() != nil {
		return "", fs.ErrClosed
	}
	return virtualPath(name)
}
func (c *client) Chmod(string, os.FileMode) error { return remotefs.ErrUnsupported }
func (c *client) Chown(string, int, int) error    { return remotefs.ErrUnsupported }
func (c *client) ReadLink(string) (string, error) { return "", remotefs.ErrUnsupported }
func (c *client) Symlink(string, string) error    { return remotefs.ErrUnsupported }
