package ftp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/textproto"
	"os"
	"path"
	"strconv"
	"strings"
	"testing"
	"time"

	ftpclient "github.com/jlaffaye/ftp"

	"github.com/ilaziness/vela/internal/remotefs"
)

type testTCPConn struct{ net.Conn }

func (testTCPConn) RemoteAddr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 21} }

func TestCloseDoesNotWaitForFTPReply(t *testing.T) {
	raw, peer := net.Pipe()
	defer raw.Close()
	defer peer.Close()
	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		_, _ = io.WriteString(peer, "220 ready\r\n")
		// Accept commands but never reply, including to QUIT.
		_, _ = io.Copy(io.Discard, peer)
	}()
	c := &client{done: make(chan struct{}), connections: make(map[*connection]struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	control := &connection{owner: c, ctx: ctx, cancel: cancel, sockets: make(map[*idleConn]struct{})}
	socket := &idleConn{Conn: testTCPConn{raw}, owner: control, timeout: 30 * time.Second}
	control.sockets[socket] = struct{}{}
	conn, err := ftpclient.Dial("127.0.0.1:21", ftpclient.DialWithDialFunc(func(string, string) (net.Conn, error) { return socket, nil }))
	if err != nil {
		t.Fatal(err)
	}
	control.ftp, c.control = conn, control
	c.connections[control] = struct{}{}
	data, remoteData := net.Pipe()
	defer data.Close()
	defer remoteData.Close()
	transferCtx, transferCancel := context.WithCancel(context.Background())
	transfer := &connection{owner: c, ctx: transferCtx, cancel: transferCancel, sockets: make(map[*idleConn]struct{})}
	transfer.sockets[&idleConn{Conn: data, owner: transfer}] = struct{}{}
	pr, pw := io.Pipe()
	defer pr.Close()
	defer pw.Close()
	transfer.abortWith(func() { _ = pr.CloseWithError(fs.ErrClosed); _ = pw.CloseWithError(fs.ErrClosed) })
	c.connections[transfer] = struct{}{}
	writeDone := make(chan error, 1)
	go func() { _, err := pw.Write([]byte("pending upload")); writeDone <- err }()
	closeDone := make(chan error, 1)
	go func() { closeDone <- c.Close() }()
	select {
	case err := <-closeDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("Close waited for an FTP server response")
	}
	if err := c.Wait(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-writeDone:
		if !errors.Is(err, fs.ErrClosed) && !errors.Is(err, io.ErrClosedPipe) {
			t.Fatalf("upload cancellation: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Close left the upload pipe blocked")
	}
	_ = remoteData.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := remoteData.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("data socket still open: %v", err)
	}
	select {
	case <-serverDone:
	case <-time.After(time.Second):
		t.Fatal("control socket still open")
	}
}

func TestConnectionValidation(t *testing.T) {
	for _, cfg := range []remotefs.Config{
		{}, {Host: "ftp://example.com"}, {Host: "example.com:21"}, {Host: "example.com", Port: -1},
		{Host: "example.com", Port: 65536}, {Host: "example.com", Timeout: -time.Second},
		{Host: "example.com", User: "name\r\nNOOP"}, {Host: "example.com", Password: "secret\nNOOP"},
	} {
		if _, err := validateConfig(cfg); err == nil {
			t.Errorf("accepted invalid configuration: host=%q port=%d", cfg.Host, cfg.Port)
		}
	}
	cfg, err := validateConfig(remotefs.Config{Host: "[::1]"})
	if err != nil || cfg.Host != "::1" || cfg.Port != 21 || cfg.Timeout != defaultTimeout {
		t.Fatalf("IPv6 defaults: %#v, %v", cfg, err)
	}
}

func TestPathErrorsPreserveManagerGuards(t *testing.T) {
	c := &client{cfg: remotefs.Config{Password: "test-password"}, home: "/home"}
	for _, tc := range []struct {
		code    int
		message string
		want    error
	}{
		{550, "No such file or directory", fs.ErrNotExist},
		{550, "File not found", fs.ErrNotExist},
		{550, "Permission denied", fs.ErrPermission},
		{550, "Unable to access object", fs.ErrPermission},
		{530, "Not logged in", fs.ErrPermission},
		{553, "Name not allowed", fs.ErrPermission},
	} {
		err := c.pathError("stat", "/test", &textproto.Error{Code: tc.code, Msg: tc.message})
		var pe *os.PathError
		if !errors.As(err, &pe) || !errors.Is(err, tc.want) {
			t.Errorf("%q => %v; want %v", tc.message, err, tc.want)
		}
		if errors.Is(tc.want, fs.ErrNotExist) && !os.IsNotExist(err) {
			t.Errorf("manager os.IsNotExist guard failed: %v", err)
		}
		if errors.Is(tc.want, fs.ErrPermission) && !os.IsPermission(err) {
			t.Errorf("manager os.IsPermission guard failed: %v", err)
		}
	}
	if got := c.safeError(errors.New("server echoed test-password")).Error(); strings.Contains(got, "test-password") {
		t.Fatal("password leaked")
	}
	if _, err := c.absolute("bad\nDELE /test"); !errors.Is(err, fs.ErrInvalid) {
		t.Fatalf("command injection path: %v", err)
	}
	if got, err := c.absolute("../file"); err != nil || got != "/file" {
		t.Fatalf("relative path: %q %v", got, err)
	}
}

// Opt in with VELA_FTP_TEST_ADDR=127.0.0.1:35123 and credentials in
// VELA_FTP_TEST_USER / VELA_FTP_TEST_PASSWORD. No service/container changes.
func TestFTPIntegration(t *testing.T) {
	addr := os.Getenv("VELA_FTP_TEST_ADDR")
	if addr == "" {
		t.Skip("set VELA_FTP_TEST_ADDR to verify a running FTP service")
	}
	host, port, ok := strings.Cut(addr, ":")
	if !ok {
		t.Fatal("VELA_FTP_TEST_ADDR requires host:port")
	}
	n, err := strconv.Atoi(port)
	if err != nil {
		t.Fatal(err)
	}
	c, err := Dial(remotefs.Config{Host: host, Port: n, User: os.Getenv("VELA_FTP_TEST_USER"), Password: os.Getenv("VELA_FTP_TEST_PASSWORD"), Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	home, err := c.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.ReadDirContext(context.Background(), home); err != nil {
		t.Fatal(err)
	}
	dir := path.Join(home, fmt.Sprintf(".vela-ftp-check-%d", time.Now().UnixNano()))
	if err = c.MkdirAll(path.Join(dir, "nested")); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if !c.(*client).isClosed() {
			if err := c.RemoveAll(dir); err != nil {
				t.Error(err)
			}
		}
	}()
	file := path.Join(dir, "nested", "roundtrip.txt")
	data := strings.Repeat("Vela FTP streaming 数据\n", 4096)
	w, err := c.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
	if err != nil {
		t.Fatal(err)
	}
	// Control operations must remain available while a transfer is open.
	if _, err = c.ReadDir(dir); err != nil {
		t.Fatal(err)
	}
	if _, err = io.Copy(w, strings.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	if err = w.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = c.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL); !os.IsExist(err) {
		t.Fatalf("exclusive create existing file: %v", err)
	}
	if _, err = c.OpenFile(path.Join(dir, "missing"), os.O_WRONLY|os.O_TRUNC); !os.IsNotExist(err) {
		t.Fatalf("missing non-create file: %v", err)
	}
	r, err := c.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	info, err := c.Stat(file)
	if err != nil || info.Size() != int64(len(data)) {
		t.Fatalf("stat during download: %v %v", info, err)
	}
	got, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if err = r.Close(); err != nil {
		t.Fatal(err)
	}
	if string(got) != data {
		t.Fatal("download differs from upload")
	}
	renamed := path.Join(dir, "renamed.txt")
	if err = c.Rename(file, renamed); err != nil {
		t.Fatal(err)
	}
	if _, err = c.Lstat(file); !os.IsNotExist(err) {
		t.Fatalf("old rename source: %v", err)
	}
	if err = c.Remove(renamed); err != nil {
		t.Fatal(err)
	}
	caps := remotefs.Features(c)
	if caps.Permissions || caps.Ownership || caps.Symlinks {
		t.Fatalf("unsupported capabilities: %+v", caps)
	}
	if err = c.Chmod(dir, 0755); !errors.Is(err, remotefs.ErrUnsupported) {
		t.Fatalf("chmod: %v", err)
	}
	if err = c.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if _, err = c.Lstat(dir); !os.IsNotExist(err) {
		t.Fatalf("removed directory: %v", err)
	}
	if err = c.Close(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- c.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("Wait did not unblock after Close")
	}
	t.Log("FTP root login/list/stream upload/download/concurrent stat/rename/delete and Close/Wait verified")
}
