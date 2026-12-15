package ftp

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"sync"

	ftpclient "github.com/jlaffaye/ftp"

	"github.com/ilaziness/vela/internal/remotefs"
)

func (c *client) Open(name string) (io.ReadCloser, error) {
	p, err := c.absolute(name)
	if err != nil {
		return nil, c.pathError("open", name, err)
	}
	s, err := c.connect(context.Background())
	if err != nil {
		return nil, c.pathError("open", name, err)
	}
	response, err := s.ftp.Retr(p)
	if err != nil {
		s.abort()
		c.observe(err)
		return nil, c.pathError("open", name, err)
	}
	return &reader{client: c, conn: s, response: response, name: name}, nil
}

type reader struct {
	client   *client
	conn     *connection
	response *ftpclient.Response
	name     string
	once     sync.Once
	closeErr error
}

func (r *reader) Read(p []byte) (int, error) {
	n, err := r.response.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		r.client.observe(err)
		err = r.client.pathError("read", r.name, err)
	}
	return n, err
}
func (r *reader) Close() error {
	r.once.Do(func() {
		err := r.response.Close()
		r.client.observe(err)
		quitErr := r.conn.quit()
		if err == nil {
			err = quitErr
		}
		r.closeErr = r.client.pathError("close", r.name, err)
	})
	return r.closeErr
}

func (c *client) Create(name string) (io.WriteCloser, error) {
	return c.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC)
}

// FTP has no exclusive STOR command. Check existence before sending STOR and
// serialize these checks within this client; other FTP clients can still race.
func (c *client) OpenFile(name string, flags int) (io.WriteCloser, error) {
	const allowed = os.O_WRONLY | os.O_RDWR | os.O_CREATE | os.O_EXCL | os.O_TRUNC | os.O_APPEND
	if flags & ^allowed != 0 || flags&(os.O_WRONLY|os.O_RDWR) == 0 || flags&(os.O_WRONLY|os.O_RDWR) == os.O_WRONLY|os.O_RDWR {
		return nil, c.pathError("open", name, fs.ErrInvalid)
	}
	p, err := c.absolute(name)
	if err != nil {
		return nil, c.pathError("open", name, err)
	}
	c.opMu.Lock()
	defer c.opMu.Unlock()
	if c.isClosed() {
		return nil, c.pathError("open", name, fs.ErrClosed)
	}
	info, statErr := lstat(c.control.ftp, p)
	if statErr != nil && !errors.Is(statErr, fs.ErrNotExist) {
		c.observe(statErr)
		return nil, c.pathError("open", name, statErr)
	}
	if statErr == nil {
		if flags&os.O_CREATE != 0 && flags&os.O_EXCL != 0 {
			return nil, c.pathError("open", name, fs.ErrExist)
		}
		if info.IsDir() {
			return nil, c.pathError("open", name, fs.ErrInvalid)
		}
		if flags&(os.O_TRUNC|os.O_APPEND) == 0 {
			return nil, c.pathError("open", name, remotefs.ErrUnsupported)
		}
	} else if flags&os.O_CREATE == 0 {
		return nil, c.pathError("open", name, fs.ErrNotExist)
	}
	s, err := c.connect(context.Background())
	if err != nil {
		return nil, c.pathError("open", name, err)
	}
	pr, pw := io.Pipe()
	w := &writer{client: c, conn: s, pipe: pw, name: name, done: make(chan struct{})}
	ready := make(chan struct{})
	s.abortWith(func() { _ = pr.CloseWithError(fs.ErrClosed); _ = pw.CloseWithError(fs.ErrClosed) })
	go func() {
		source := &uploadSource{Reader: pr, ready: ready}
		var err error
		if flags&os.O_APPEND != 0 {
			err = s.ftp.Append(p, source)
		} else {
			err = s.ftp.Stor(p, source)
		}
		w.result = c.pathError("write", name, err)
		_ = pr.CloseWithError(w.result)
		_ = s.quit()
		close(w.done)
		c.observe(err)
	}()
	select {
	case <-ready:
		return w, nil
	case <-w.done:
		return nil, w.result
	}
}

// The first Read means STOR/APPE has been accepted. OpenFile can report remote
// refusal before handing out a writer, without buffering any file contents.
type uploadSource struct {
	io.Reader
	once  sync.Once
	ready chan struct{}
}

func (s *uploadSource) Read(p []byte) (int, error) {
	s.once.Do(func() { close(s.ready) })
	return s.Reader.Read(p)
}

type writer struct {
	client   *client
	conn     *connection
	pipe     *io.PipeWriter
	name     string
	done     chan struct{}
	once     sync.Once
	result   error // published by closing done
	closeErr error
}

func (w *writer) Write(p []byte) (int, error) {
	n, err := w.pipe.Write(p)
	if err != nil {
		return n, w.client.pathError("write", w.name, err)
	}
	return n, nil
}
func (w *writer) Close() error {
	w.once.Do(func() {
		_ = w.pipe.Close()
		<-w.done
		w.closeErr = w.result
	})
	return w.closeErr
}
