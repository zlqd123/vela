package bookmark

import (
	"testing"

	"go.uber.org/zap"

	"github.com/ilaziness/vela/internal/database"
	"github.com/ilaziness/vela/internal/usererr"
)

func TestFileBookmarkSaveReopenAndMaskedPassword(t *testing.T) {
	for _, tc := range []struct {
		proto, host string
		port        int
	}{
		{"ftp", "files.example.invalid", 21},
		{"webdav", "https://files.example.invalid:8443/dav/base/", 8443},
	} {
		t.Run(tc.proto, func(t *testing.T) {
			dir := t.TempDir()
			db := database.NewDatabase(dir, zap.NewNop())
			if err := db.Initialize(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			svc := New(zap.NewNop(), db, func(string) (string, error) { return "file-master", nil }, nil, nil, nil, nil)
			b := Bookmark{Title: "files", Protocol: tc.proto, Host: tc.host, User: "files-user", Password: "file-secret",
				PrivateKey: "old-key", PrivateKeyPassword: "old-key-pass", Certificate: "old-cert", SshKeyID: "old-app-key",
				ProxyJumpID: "old-jump", ForwardAgent: true, StartupCmd: "do not run", EnvVars: "invalid env", Term: "old-term", Charset: "invalid", SerialDevice: "COM7", BaudRate: 115200}
			id, err := svc.Save(b)
			if err != nil {
				t.Fatal(err)
			}
			stored, err := db.BookmarkRepo.GetBookmarkByID(id)
			if err != nil {
				t.Fatal(err)
			}
			if stored.Password == "" || stored.Password == b.Password || stored.Password == PasswordMask {
				t.Fatal("password was not encrypted")
			}
			if stored.Port != tc.port || stored.ProxyMode != "none" || stored.UseAgent || stored.PrivateKey != "" || stored.PrivateKeyPassword != "" || stored.Certificate != "" || stored.SshKeyID != "" || stored.ProxyJumpID != "" || stored.ForwardAgent || stored.StartupCmd != "" || stored.EnvVars != "" || stored.Term != "" || stored.SerialDevice != "" || stored.BaudRate != 0 {
				t.Fatal("file bookmark retained incompatible settings or lost default port")
			}
			masked, err := svc.GetMasked(id)
			if err != nil || masked.Password != PasswordMask {
				t.Fatal("saved password was not masked")
			}
			prepared, err := svc.PrepareFileEndpoint(*masked)
			if err != nil || prepared.Password != b.Password || prepared.UseAgent || prepared.Charset != "" || prepared.Host != tc.host {
				t.Fatalf("masked endpoint preparation failed: %v", err)
			}
			masked.Title = "edited files"
			if _, err := svc.Save(*masked); err != nil {
				t.Fatal(err)
			}
			updated, err := db.BookmarkRepo.GetBookmarkByID(id)
			if err != nil || updated.Password != stored.Password {
				t.Fatal("masked edit replaced stored ciphertext")
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			reopened := database.NewDatabase(dir, zap.NewNop())
			if err := reopened.Initialize(); err != nil {
				t.Fatal(err)
			}
			defer reopened.Close()
			reloaded := New(zap.NewNop(), reopened, func(string) (string, error) { return "file-master", nil }, nil, nil, nil, nil)
			got, err := reloaded.GetDecrypted(id)
			if err != nil || got.Protocol != tc.proto || got.Host != tc.host || got.Port != tc.port || got.User != b.User || got.Password != b.Password || got.Title != "edited files" {
				t.Fatalf("file bookmark did not survive reopen: %v", err)
			}
			locked := New(zap.NewNop(), reopened, nil, nil, nil, nil, nil)
			if _, err := locked.PrepareFileEndpoint(*masked); usererr.CodeOf(err) != "error.password_not_entered" {
				t.Fatalf("masked password bypassed locked Vault: %v", err)
			}
			masked.Password = ""
			cleared, err := reloaded.PrepareFileEndpoint(*masked)
			if err != nil || cleared.Password != "" {
				t.Fatal("explicitly cleared password restored stored secret")
			}
		})
	}
}

func TestFileBookmarkEndpointValidation(t *testing.T) {
	for _, tc := range []struct {
		name, proto, host, user string
		port, wantPort          int
		code                    string
	}{
		{name: "ftp-default", proto: "ftp", host: "files.invalid", user: "user", wantPort: 21},
		{name: "dav-http-public", proto: "webdav", host: "http://files.invalid/dav/", wantPort: 80},
		{name: "dav-https", proto: "webdav", host: "https://files.invalid/dav/", wantPort: 443},
		{name: "dav-explicit-port", proto: "webdav", host: "https://files.invalid:8443/dav/", port: 9999, wantPort: 8443},
		{name: "dav-separate-port", proto: "webdav", host: "https://files.invalid/dav/", port: 8443, wantPort: 8443},
		{name: "ftp-host", proto: "ftp", user: "user", code: "bookmark.host_required"},
		{name: "ftp-user", proto: "ftp", host: "files.invalid", code: "bookmark.user_required"},
		{name: "ftp-port", proto: "ftp", host: "files.invalid", user: "user", port: 65536, code: "bookmark.port_required"},
		{name: "dav-scheme", proto: "webdav", host: "ftp://files.invalid/dav", code: "bookmark.webdav_url_invalid"},
		{name: "dav-host", proto: "webdav", host: "https:///dav", code: "bookmark.webdav_url_invalid"},
		{name: "dav-credentials", proto: "webdav", host: "https://user:secret@files.invalid/dav", code: "bookmark.webdav_url_invalid"},
		{name: "dav-query", proto: "webdav", host: "https://files.invalid/dav?secret=value", code: "bookmark.webdav_url_invalid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := Bookmark{Protocol: tc.proto, Host: tc.host, User: tc.user, Port: tc.port}
			err := validateBookmarkProtocol(&b)
			if usererr.CodeOf(err) != tc.code || (tc.code == "" && (err != nil || b.Port != tc.wantPort || b.ProxyMode != "none")) {
				t.Fatalf("validation error=%v port=%d want code=%s port=%d", err, b.Port, tc.code, tc.wantPort)
			}
		})
	}
	for _, proto := range []string{"ftp", "webdav"} {
		for _, b := range []Bookmark{{ProxyMode: "inherit"}, {ProxyMode: "custom"}, {ProxyMode: "none", ProxyHost: "proxy.invalid"}} {
			b.Protocol = proto
			if usererr.CodeOf(ValidateProxy(b)) != "bookmark.proxy_unsupported" {
				t.Fatalf("%s accepted configured SSH proxy", proto)
			}
		}
	}
}
