package ftp

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path"
	"strings"
	"time"

	ftpclient "github.com/jlaffaye/ftp"

	"github.com/ilaziness/vela/internal/remotefs"
)

type fileInfo struct {
	entry ftpclient.Entry
	name  string
}

func (f fileInfo) Name() string { return f.name }
func (f fileInfo) Size() int64 {
	if f.entry.Size > uint64(1<<63-1) {
		return 1<<63 - 1
	}
	return int64(f.entry.Size)
}
func (f fileInfo) Mode() os.FileMode {
	switch f.entry.Type {
	case ftpclient.EntryTypeFolder:
		return os.ModeDir | 0755
	case ftpclient.EntryTypeLink:
		return os.ModeSymlink | 0777
	default:
		return 0644
	}
}
func (f fileInfo) ModTime() time.Time { return f.entry.Time }
func (f fileInfo) IsDir() bool        { return f.entry.Type == ftpclient.EntryTypeFolder }
func (f fileInfo) Sys() any           { return nil }

func entryName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, "/\r\n\x00")
}

func list(conn *ftpclient.ServerConn, p string) ([]os.FileInfo, error) {
	entries, err := conn.List(p)
	if err != nil {
		return nil, err
	}
	result := make([]os.FileInfo, 0, len(entries))
	for _, entry := range entries {
		if entry.Name == "." || entry.Name == ".." {
			continue
		}
		if !entryName(entry.Name) {
			return nil, errors.New("FTP server returned an invalid directory entry")
		}
		result = append(result, fileInfo{entry: *entry, name: entry.Name})
	}
	return result, nil
}

func (c *client) ReadDir(name string) (entries []os.FileInfo, err error) {
	err = c.command("readdir", name, func(conn *ftpclient.ServerConn, p string) error {
		entries, err = list(conn, p)
		return err
	})
	return
}

// A cancellable directory read gets its own connection so cancelling a stale UI
// request cannot corrupt a control reply used by a newer request.
func (c *client) ReadDirContext(ctx context.Context, name string) ([]os.FileInfo, error) {
	p, err := c.absolute(name)
	if err != nil {
		return nil, c.pathError("readdir", name, err)
	}
	s, err := c.connect(ctx)
	if err != nil {
		return nil, c.pathError("readdir", name, err)
	}
	defer func() { _ = s.quit() }()
	entries, err := list(s.ftp, p)
	if ctx.Err() != nil {
		err = ctx.Err()
	} else {
		c.observe(err)
	}
	return entries, c.pathError("readdir", name, err)
}

func lstat(conn *ftpclient.ServerConn, p string) (fileInfo, error) {
	if p == "/" {
		return fileInfo{entry: ftpclient.Entry{Type: ftpclient.EntryTypeFolder}, name: "/"}, nil
	}
	entries, err := conn.List(path.Dir(p))
	if err != nil {
		return fileInfo{}, err
	}
	for _, entry := range entries {
		if entry.Name == path.Base(p) {
			return fileInfo{entry: *entry, name: path.Base(p)}, nil
		}
	}
	return fileInfo{}, fs.ErrNotExist
}

func (c *client) Lstat(name string) (info os.FileInfo, err error) {
	err = c.command("lstat", name, func(conn *ftpclient.ServerConn, p string) error {
		var value fileInfo
		value, err = lstat(conn, p)
		if err == nil {
			info = value
		}
		return err
	})
	return
}

func stat(conn *ftpclient.ServerConn, p string) (fileInfo, error) {
	original := path.Base(p)
	for depth := 0; depth < 40; depth++ {
		info, err := lstat(conn, p)
		if err != nil {
			return fileInfo{}, err
		}
		if info.Mode()&os.ModeSymlink == 0 {
			info.name = original
			return info, nil
		}
		if info.entry.Target == "" {
			return fileInfo{}, remotefs.ErrUnsupported
		}
		if path.IsAbs(info.entry.Target) {
			p = path.Clean(info.entry.Target)
		} else {
			p = path.Join(path.Dir(p), info.entry.Target)
		}
	}
	return fileInfo{}, errors.New("too many symbolic links")
}

func (c *client) Stat(name string) (info os.FileInfo, err error) {
	err = c.command("stat", name, func(conn *ftpclient.ServerConn, p string) error {
		var value fileInfo
		value, err = stat(conn, p)
		if err == nil {
			info = value
		}
		return err
	})
	return
}

func (c *client) Mkdir(name string) error {
	return c.command("mkdir", name, func(conn *ftpclient.ServerConn, p string) error { return conn.MakeDir(p) })
}

func (c *client) MkdirAll(name string) error {
	p, err := c.absolute(name)
	if err != nil {
		return c.pathError("mkdir", name, err)
	}
	current := "/"
	for _, component := range strings.Split(strings.TrimPrefix(p, "/"), "/") {
		if component == "" {
			continue
		}
		current = path.Join(current, component)
		info, err := c.Stat(current)
		if err == nil {
			if !info.IsDir() {
				return c.pathError("mkdir", current, fs.ErrExist)
			}
			continue
		}
		if !os.IsNotExist(err) {
			return err
		}
		if err = c.Mkdir(current); err != nil {
			if info, statErr := c.Stat(current); statErr == nil && info.IsDir() {
				continue
			}
			return err
		}
	}
	return nil
}

func (c *client) Remove(name string) error {
	return c.command("remove", name, func(conn *ftpclient.ServerConn, p string) error { return conn.Delete(p) })
}
func (c *client) RemoveDirectory(name string) error {
	return c.command("rmdir", name, func(conn *ftpclient.ServerConn, p string) error { return conn.RemoveDir(p) })
}

func (c *client) RemoveAll(name string) error {
	return c.command("removeall", name, func(conn *ftpclient.ServerConn, p string) error {
		if p == "/" {
			return fs.ErrPermission
		}
		current := "/"
		// Refuse traversal through a symlink in an ancestor supplied by callers.
		for _, component := range strings.Split(strings.TrimPrefix(path.Dir(p), "/"), "/") {
			if component == "" {
				continue
			}
			current = path.Join(current, component)
			info, err := lstat(conn, current)
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
			if info.Mode()&os.ModeSymlink != 0 {
				return remotefs.ErrUnsupported
			}
		}
		return removeTree(conn, p)
	})
}

func removeTree(conn *ftpclient.ServerConn, p string) error {
	info, err := lstat(conn, p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return conn.Delete(p)
	}
	entries, err := list(conn, p)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		child := path.Join(p, entry.Name())
		if entry.IsDir() {
			if err := removeTree(conn, child); err != nil {
				return err
			}
		} else if err := conn.Delete(child); err != nil {
			return err
		}
	}
	return conn.RemoveDir(p)
}

func (c *client) Rename(from, to string) error {
	target, err := c.absolute(to)
	if err != nil {
		return c.pathError("rename", to, err)
	}
	return c.command("rename", from, func(conn *ftpclient.ServerConn, p string) error { return conn.Rename(p, target) })
}

func (c *client) Getwd() (string, error) {
	if c.isClosed() {
		return "", fs.ErrClosed
	}
	return c.home, nil
}

func (c *client) RealPath(name string) (string, error) {
	p, err := c.absolute(name)
	if err != nil {
		return "", c.pathError("realpath", name, err)
	}
	c.opMu.Lock()
	defer c.opMu.Unlock()
	if c.isClosed() {
		return "", c.pathError("realpath", name, fs.ErrClosed)
	}
	// Resolve LIST-reported links for path-identity guards even though creating
	// or editing links is not part of this protocol's exposed capabilities.
	for depth := 0; depth < 40; depth++ {
		current := "/"
		components := strings.Split(strings.TrimPrefix(p, "/"), "/")
		changed := false
		for i, component := range components {
			if component == "" {
				continue
			}
			current = path.Join(current, component)
			info, err := lstat(c.control.ftp, current)
			if err != nil {
				c.observe(err)
				return "", c.pathError("realpath", name, err)
			}
			if info.Mode()&os.ModeSymlink == 0 {
				continue
			}
			if info.entry.Target == "" {
				return "", c.pathError("realpath", name, remotefs.ErrUnsupported)
			}
			target := info.entry.Target
			if !path.IsAbs(target) {
				target = path.Join(path.Dir(current), target)
			}
			p = path.Join(append([]string{target}, components[i+1:]...)...)
			changed = true
			break
		}
		if !changed {
			return p, nil
		}
	}
	return "", c.pathError("realpath", name, errors.New("too many symbolic links"))
}

func (c *client) Chmod(name string, _ os.FileMode) error {
	return c.pathError("chmod", name, remotefs.ErrUnsupported)
}
func (c *client) Chown(name string, _, _ int) error {
	return c.pathError("chown", name, remotefs.ErrUnsupported)
}
func (c *client) ReadLink(name string) (string, error) {
	return "", c.pathError("readlink", name, remotefs.ErrUnsupported)
}
func (c *client) Symlink(_, name string) error {
	return c.pathError("symlink", name, remotefs.ErrUnsupported)
}
func (c *client) HasExtension(string) (string, bool) { return "", false }
func (c *client) PosixRename(from, _ string) error {
	return c.pathError("posixrename", from, remotefs.ErrUnsupported)
}
