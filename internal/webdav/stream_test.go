package webdav

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ilaziness/vela/internal/remotefs"
)

func TestStreamsOutliveMetadataTimeoutAndCloseCancelsUpload(t *testing.T) {
	server := davServer(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/slow") {
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, "first-")
				w.(http.Flusher).Flush()
				timer := time.NewTimer(70 * time.Millisecond)
				defer timer.Stop()
				select {
				case <-timer.C:
					_, _ = io.WriteString(w, "last")
				case <-r.Context().Done():
				}
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	c := dialTest(t, server.URL)
	c.(*client).timeout = 20 * time.Millisecond
	if got := readTest(t, c, "/slow"); got != "first-last" {
		t.Fatal(got)
	}
	writer, err := c.Create("/upload")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = writer.Write([]byte("first-")); err != nil {
		t.Fatal(err)
	}
	<-time.After(70 * time.Millisecond)
	if _, err = writer.Write([]byte("last")); err != nil {
		t.Fatalf("upload was bounded by metadata timeout: %v", err)
	}
	if err = writer.Close(); err != nil {
		t.Fatal(err)
	}
	if got := readTest(t, c, "/upload"); got != "first-last" {
		t.Fatal(got)
	}
	writer, err = c.Create("/interrupted")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = writer.Write([]byte("partial")); err != nil {
		t.Fatal(err)
	}
	_ = c.Close()
	closed := make(chan error, 1)
	go func() { closed <- writer.Close() }()
	select {
	case err := <-closed:
		if err == nil {
			t.Fatal("canceled PUT reported success")
		}
	case <-time.After(time.Second):
		t.Fatal("Close did not release pending upload")
	}
	if _, err = c.OpenFile("/append", 0); !errors.Is(err, remotefs.ErrUnsupported) {
		t.Fatal(err)
	}
}
