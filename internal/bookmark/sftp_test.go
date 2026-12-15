package bookmark

import (
	"testing"

	"go.uber.org/zap"

	"github.com/ilaziness/vela/internal/database"
	"github.com/ilaziness/vela/internal/secret"
	"github.com/ilaziness/vela/internal/usererr"
)

func TestSFTPSaveReopenPreservesEncryptedCredentials(t *testing.T) {
	dir := t.TempDir()
	db := database.NewDatabase(dir, zap.NewNop())
	if err := db.Initialize(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	svc := New(zap.NewNop(), db, func(string) (string, error) { return "master", nil }, nil, nil, nil, nil)
	b := Bookmark{
		Title: "files", Protocol: "sftp", Host: "files.example.invalid", Port: 2222, User: "files-user",
		Password: "login-secret", PrivateKey: "/keys/id_ed25519", PrivateKeyPassword: "key-secret",
		Certificate: "/keys/id_ed25519-cert.pub", ProxyJumpID: "ssh-jump",
		ProxyMode: "custom", ProxyType: "socks5", ProxyHost: "127.0.0.1", ProxyPort: 1080,
		ProxyUser: "proxy-user", ProxyPassword: "proxy-secret",
		StartupCmd: "invalid" + string(rune(10)) + "terminal command", EnvVars: "invalid terminal JSON", Term: "xterm", Charset: "invalid-terminal-charset",
		SerialDevice: "COM7", BaudRate: 115200,
	}
	id, err := svc.Save(b)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := db.BookmarkRepo.GetBookmarkByID(id)
	if err != nil {
		t.Fatal(err)
	}
	for name, pair := range map[string][2]string{
		"login": {stored.Password, b.Password}, "key": {stored.PrivateKeyPassword, b.PrivateKeyPassword}, "proxy": {stored.ProxyPassword, b.ProxyPassword},
	} {
		if pair[0] == "" || pair[0] == pair[1] || pair[0] == PasswordMask {
			t.Fatalf("%s credential was not encrypted", name)
		}
		if got, err := secret.Decrypt("master", pair[0]); err != nil || got != pair[1] {
			t.Fatalf("%s credential did not decrypt", name)
		}
	}
	if stored.Protocol != "sftp" || stored.StartupCmd != "" || stored.EnvVars != "" || stored.Term != "" || stored.SerialDevice != "" || stored.BaudRate != 0 {
		t.Fatal("SFTP stored terminal or serial settings")
	}
	masked, err := svc.GetMasked(id)
	if err != nil {
		t.Fatal(err)
	}
	if masked.Password != PasswordMask || masked.PrivateKeyPassword != PasswordMask || masked.ProxyPassword != PasswordMask {
		t.Fatal("SFTP editor exposed saved credentials")
	}
	masked.Title = "files-edited"
	if _, err := svc.Save(*masked); err != nil {
		t.Fatal(err)
	}
	updated, err := db.BookmarkRepo.GetBookmarkByID(id)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Password != stored.Password || updated.PrivateKeyPassword != stored.PrivateKeyPassword || updated.ProxyPassword != stored.ProxyPassword {
		t.Fatal("masked SFTP update rewrote saved credentials")
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := database.NewDatabase(dir, zap.NewNop())
	if err := reopened.Initialize(); err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	reloaded := New(zap.NewNop(), reopened, func(string) (string, error) { return "master", nil }, nil, nil, nil, nil)
	got, err := reloaded.GetDecrypted(id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Protocol != "sftp" || got.Title != "files-edited" || got.Host != b.Host || got.Port != b.Port || got.User != b.User || got.ProxyJumpID != b.ProxyJumpID || got.Certificate != b.Certificate {
		t.Fatal("SFTP identity or connection fields did not survive reopen")
	}
	// The repository supplies a legacy UTF-8 default on read; SFTP dialing ignores it.
	if got.Endpoint().Charset != "" {
		t.Fatal("reopened SFTP bookmark retained terminal charset")
	}
	if got.Password != b.Password || got.PrivateKeyPassword != b.PrivateKeyPassword || got.ProxyPassword != b.ProxyPassword || got.PrivateKey != b.PrivateKey || got.ProxyMode != b.ProxyMode || got.ProxyUser != b.ProxyUser {
		t.Fatal("SFTP authentication or proxy fields did not survive reopen")
	}
}

func TestSFTPSaveRequiresVaultAndSharedSSHValidation(t *testing.T) {
	db := database.NewDatabase(t.TempDir(), zap.NewNop())
	if err := db.Initialize(); err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := New(zap.NewNop(), db, nil, nil, nil, nil, nil)
	valid := Bookmark{Title: "files", Protocol: "sftp", Host: "files.example.invalid", Port: 22, User: "user"}
	for _, tc := range []struct {
		name   string
		change func(*Bookmark)
		code   string
	}{
		{"host", func(b *Bookmark) { b.Host = " " }, "bookmark.host_required"},
		{"port", func(b *Bookmark) { b.Port = 0 }, "bookmark.port_required"},
		{"user", func(b *Bookmark) { b.User = " " }, "bookmark.user_required"},
		{"app-key", func(b *Bookmark) { b.SshKeyID = "missing-key" }, "bookmark.app_key_missing"},
		{"vault", func(b *Bookmark) { b.Password = "secret" }, "error.password_not_entered"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := valid
			tc.change(&b)
			_, err := svc.Save(b)
			if usererr.CodeOf(err) != tc.code {
				t.Fatalf("save error = %v, want %s", err, tc.code)
			}
		})
	}
	invalidProxy := valid
	invalidProxy.ProxyMode = "custom"
	if _, err := svc.Save(invalidProxy); err == nil {
		t.Fatal("SFTP accepted an incomplete custom proxy")
	}
	rows, err := db.BookmarkRepo.GetAllBookmarks()
	if err != nil || len(rows) != 0 {
		t.Fatal("failed SFTP save persisted a bookmark")
	}
}

func TestSFTPPrepareRestoresMaskedSecretsWithoutTerminalOptions(t *testing.T) {
	svc, id := testBookmarkService(t, "/keys/id_ed25519", "key-pass")
	prep, err := svc.PrepareTest(Bookmark{
		ID: id, Protocol: "sftp", Host: "h", Port: 22, User: "root", Password: PasswordMask,
		PrivateKey: "/keys/id_ed25519", PrivateKeyPassword: PasswordMask, ProxyPassword: PasswordMask,
		ProxyJumpID: "ssh-jump", StartupCmd: "do-not-run", EnvVars: "invalid JSON", Term: "xterm", Charset: "gbk",
	})
	if err != nil {
		t.Fatal(err)
	}
	ep := prep.Endpoint
	if ep.Password != "login-secret" || ep.KeyPassword != "key-pass" || prep.ProxyPassword != "proxy-secret" || prep.JumpID != "ssh-jump" {
		t.Fatal("SFTP test preparation did not restore masked SSH credentials")
	}
	if ep.StartupCmd != "" || ep.Term != "" || ep.Charset != "" || len(ep.Env) != 0 {
		t.Fatal("SFTP test preparation retained terminal settings")
	}
	prep, err = svc.PrepareTest(Bookmark{ID: id, Protocol: "sftp", Host: "h", Port: 22, User: "root", Password: PasswordMask, SshKeyID: "key-1"})
	if err != nil || prep.Endpoint.KeyPEM != "PEM" || prep.Endpoint.Key != "" || prep.Endpoint.KeyPassword != "" {
		t.Fatal("SFTP test preparation did not use application key")
	}
}

func TestSFTPTargetUsesOnlySSHJumpBookmarks(t *testing.T) {
	db := database.NewDatabase(t.TempDir(), zap.NewNop())
	if err := db.Initialize(); err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := New(zap.NewNop(), db, nil, nil, nil, nil, nil)
	jumpID, err := svc.Save(Bookmark{Title: "jump", Protocol: "ssh", Host: "jump.invalid", Port: 22, User: "jump-user", StartupCmd: "do-not-run"})
	if err != nil {
		t.Fatal(err)
	}
	target := Bookmark{Title: "files", Protocol: "sftp", Host: "files.invalid", Port: 22, User: "files-user", ProxyJumpID: jumpID}
	hops, err := svc.ResolveHopsBookmark(target)
	if err != nil || len(hops) != 2 || hops[0].Host != "jump.invalid" || hops[1].Host != "files.invalid" {
		t.Fatalf("SFTP target could not use SSH jump: %v", err)
	}
	if hops[0].StartupCmd != "" || hops[1].Term != "" || hops[1].Charset != "" {
		t.Fatal("jump chain retained interactive terminal settings")
	}
	for _, proto := range []string{"sftp", "ftp", "webdav", "serial"} {
		b := Bookmark{Title: "invalid-jump-" + proto, Protocol: proto, Host: "other.invalid", Port: 22, User: "user", SerialDevice: "COM7", BaudRate: 115200}
		if proto == "webdav" {
			b.Host = "http://other.invalid/dav/"
		}
		badJumpID, err := svc.Save(b)
		if err != nil {
			t.Fatal(err)
		}
		target.ProxyJumpID = badJumpID
		_, err = svc.ResolveHopsBookmark(target)
		if usererr.CodeOf(err) != "bookmark.jump_not_ssh" {
			t.Fatalf("%s was accepted as SSH jump: %v", proto, err)
		}
	}
}
