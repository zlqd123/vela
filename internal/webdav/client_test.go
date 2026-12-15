package webdav

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	dav "golang.org/x/net/webdav"

	"github.com/ilaziness/vela/internal/remotefs"
)

func davServer(t *testing.T, wrap func(http.Handler) http.Handler) *httptest.Server {
	t.Helper()
	var handler http.Handler = &dav.Handler{Prefix: "/dav/root", FileSystem: dav.NewMemFS(), LockSystem: dav.NewMemLS()}
	if wrap != nil {
		handler = wrap(handler)
	}
	inner := handler
	handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, password, ok := r.BasicAuth()
		if !ok || user != "tester" || password != "secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		inner.ServeHTTP(w, r)
	})
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return server
}
func dialTest(t *testing.T, host string) remotefs.Client {
	t.Helper()
	c, err := Dial(remotefs.Config{Host: host + "/dav/root/", User: "tester", Password: "secret", Timeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}
func putTest(t *testing.T, c remotefs.Client, name, value string) {
	t.Helper()
	w, err := c.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := io.Copy(w, strings.NewReader(value))
	closeErr := w.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		t.Fatal(err)
	}
}
func readTest(t *testing.T, c remotefs.Client, name string) string {
	t.Helper()
	r, err := c.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	value, err := io.ReadAll(r)
	closeErr := r.Close()
	if err := errors.Join(err, closeErr); err != nil {
		t.Fatal(err)
	}
	return string(value)
}

func TestConfigAndScopedPaths(t *testing.T) {
	for _, test := range []struct {
		host string
		port int
		want string
	}{
		{"example.com", 0, "http://example.com/"},
		{"example.com/base%20dir", 8080, "http://example.com:8080/base%20dir/"},
		{"https://example.com/base", 0, "https://example.com/base/"},
		{"https://example.com:8443/base", 80, "https://example.com:8443/base/"},
		{"[::1]", 8080, "http://[::1]:8080/"},
	} {
		u, err := parseConfig(remotefs.Config{Host: test.host, Port: test.port})
		if err != nil {
			t.Fatal(err)
		}
		if u.String() != test.want {
			t.Errorf("endpoint=%q want=%q", u.String(), test.want)
		}
	}
	for _, host := range []string{"", "ftp://host/", "http://name:password@host/", "http://host/?password=secret", "http://host/a/%2e%2e/b", "http://host/a%2fb", "http://host:0/", "http://host:99999/"} {
		err := ValidateConfig(remotefs.Config{Host: host})
		if err == nil {
			t.Errorf("accepted invalid endpoint %q", host)
		} else if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "name:password") {
			t.Fatal("configuration error leaked credentials")
		}
	}
	base, _ := parseConfig(remotefs.Config{Host: "http://host/base%20dir/"})
	c := &client{base: base}
	u, p, err := c.resource("/folder/space #?% & 世界.txt")
	if err != nil || p != "/folder/space #?% & 世界.txt" {
		t.Fatal(p, err)
	}
	if u.RawQuery != "" || u.Fragment != "" || !strings.Contains(u.EscapedPath(), "%23%3F%25") {
		t.Fatal(u.String())
	}
	if _, _, err = c.resource("../../outside"); err == nil {
		t.Fatal("accepted root escape")
	}
	outside, _ := url.Parse("http://host/base%20dir-other/child")
	if _, err = c.scopedPath(outside); err == nil {
		t.Fatal("accepted prefix sibling")
	}
}

func TestDAVFilesystemRoundTrip(t *testing.T) {
	server := davServer(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "PROPFIND" && strings.HasSuffix(r.URL.Path, "/child") {
				w.Header().Set("Location", r.URL.EscapedPath()+"/")
				w.WriteHeader(http.StatusMovedPermanently)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	c := dialTest(t, server.URL)
	if wd, err := c.Getwd(); err != nil || wd != "/" {
		t.Fatal(wd, err)
	}
	if p, err := c.RealPath("a/../b"); err != nil || p != "/b" {
		t.Fatal(p, err)
	}
	if err := c.MkdirAll("/nested/child"); err != nil {
		t.Fatal(err)
	}
	if err := c.MkdirAll("/nested/child"); err != nil {
		t.Fatal("existing MkdirAll", err)
	}
	name := "/nested/child/space #?% & 世界.txt"
	value := strings.Repeat("streamed-content-", 8192)
	w, err := c.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = io.Copy(w, strings.NewReader(value)); err != nil {
		t.Fatal(err)
	}
	if err = w.Close(); err != nil {
		t.Fatal(err)
	}
	if got := readTest(t, c, name); got != value {
		t.Fatal("content mismatch")
	}
	info, err := c.Lstat(name)
	if err != nil || info.Size() != int64(len(value)) || info.Mode() != 0644 {
		t.Fatal(info, err)
	}
	entries, err := c.ReadDir("/nested/child")
	if err != nil || len(entries) != 1 || entries[0].Name() != "space #?% & 世界.txt" {
		t.Fatal(entries, err)
	}
	w, err = c.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
	if !errors.Is(err, fs.ErrExist) || w != nil {
		t.Fatalf("exclusive overwrite=%v", err)
	}
	putTest(t, c, "/nested/child/target", "old")
	if err = c.Rename(name, "/nested/child/target"); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("non-overwrite MOVE=%v", err)
	}
	if err = c.PosixRename(name, "/nested/child/target"); err != nil {
		t.Fatal(err)
	}
	if got := readTest(t, c, "/nested/child/target"); got != value {
		t.Fatal("MOVE overwrite lost data")
	}
	if err = c.RemoveDirectory("/nested/child"); err == nil {
		t.Fatal("removed nonempty directory")
	}
	if err = c.RemoveAll("/nested"); err != nil {
		t.Fatal(err)
	}
	if err = c.RemoveAll("/nested"); err != nil {
		t.Fatal("missing RemoveAll", err)
	}
	if _, err = c.Stat("/nested"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	if c.(remotefs.CapabilityClient).Capabilities() != (remotefs.Capabilities{}) {
		t.Fatal("unexpected DAV capabilities")
	}
	if err = c.Chmod("/", 0755); !errors.Is(err, remotefs.ErrUnsupported) {
		t.Fatal(err)
	}
	if err = c.RemoveAll("/"); !errors.Is(err, fs.ErrPermission) {
		t.Fatal("removed DAV root", err)
	}
}

func TestUploadCloseReportsFinalStatus(t *testing.T) {
	server := davServer(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "PUT" {
				_, _ = io.Copy(io.Discard, r.Body)
				w.WriteHeader(http.StatusForbidden)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	c := dialTest(t, server.URL)
	writer, err := c.Create("/denied")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = writer.Write([]byte("body")); err != nil {
		t.Fatal(err)
	}
	if err = writer.Close(); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("Close lost final PUT status: %v", err)
	}
	if err = writer.Close(); !errors.Is(err, fs.ErrPermission) {
		t.Fatal("second Close lost result", err)
	}
}

func TestRedirectsCannotLeakAuthenticationOrLeaveRoot(t *testing.T) {
	var outsideRequests atomic.Int32
	outside := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { outsideRequests.Add(1); w.WriteHeader(200) }))
	defer outside.Close()
	var escapedRequests atomic.Int32
	server := davServer(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/outside" {
				escapedRequests.Add(1)
				w.WriteHeader(200)
				return
			}
			if r.Method == "GET" {
				if strings.HasSuffix(r.URL.Path, "/foreign") {
					w.Header().Set("Location", outside.URL+"/secret")
				} else {
					w.Header().Set("Location", "/outside")
				}
				w.WriteHeader(http.StatusTemporaryRedirect)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	c := dialTest(t, server.URL)
	for _, p := range []string{"/foreign", "/sibling"} {
		if _, err := c.Open(p); err == nil {
			t.Fatal("followed unsafe redirect")
		}
	}
	if outsideRequests.Load() != 0 || escapedRequests.Load() != 0 {
		t.Fatal("followed redirect outside DAV root")
	}
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "<html>ordinary HTTP</html>") }))
	defer plain.Close()
	if _, err := Dial(remotefs.Config{Host: plain.URL}); err == nil {
		t.Fatal("accepted ordinary HTTP as DAV")
	}
}

func TestReadDirCancellationAndClose(t *testing.T) {
	started := make(chan struct{})
	server := davServer(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/blocked") {
				_, _ = io.Copy(io.Discard, r.Body)
				close(started)
				<-r.Context().Done()
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	c := dialTest(t, server.URL)
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { _, err := c.ReadDirContext(ctx, "/blocked"); result <- err }()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("request did not start")
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("ReadDir ignored cancellation")
	}
	waited := make(chan error, 1)
	go func() { waited <- c.Wait() }()
	_ = c.Close()
	select {
	case err := <-waited:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("Wait ignored Close")
	}
	writer, err := c.Create("/closed")
	if !errors.Is(err, fs.ErrClosed) || writer != nil {
		t.Fatal("created upload after Close", err)
	}
}

// This is opt-in and only uses the existing service. It never manages containers.
func TestLiveDAV(t *testing.T) {
	host := os.Getenv("VELA_WEBDAV_TEST_URL")
	if host == "" {
		t.Skip("set VELA_WEBDAV_TEST_URL for existing WebDAV service")
	}
	c, err := Dial(remotefs.Config{Host: host, User: os.Getenv("VELA_WEBDAV_TEST_USER"), Password: os.Getenv("VELA_WEBDAV_TEST_PASSWORD"), Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	root := "/.vela-webdav-test-" + time.Now().Format("20060102T150405.000000000")
	if err = c.MkdirAll(root + "/nested"); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := c.RemoveAll(root); err != nil {
			t.Error("cleanup", err)
		}
	}()
	name := root + "/nested/space #?% & 世界.txt"
	putTest(t, c, name, "Vela WebDAV streamed round trip\n")
	if got := readTest(t, c, name); got != "Vela WebDAV streamed round trip\n" {
		t.Fatal("live content mismatch")
	}
	if entries, err := c.ReadDir(root + "/nested"); err != nil || len(entries) != 1 {
		t.Fatal(entries, err)
	}
	if err = c.Rename(name, root+"/moved.txt"); err != nil {
		t.Fatal(err)
	}
	putTest(t, c, name, "updated")
	if err = c.PosixRename(name, root+"/moved.txt"); err != nil {
		t.Fatal(err)
	}
	if got := readTest(t, c, root+"/moved.txt"); got != "updated" {
		t.Fatal("live overwrite mismatch")
	}
}
