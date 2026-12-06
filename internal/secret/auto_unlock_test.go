package secret

import (
	"bytes"
	"os"
	"testing"
)

func TestAutoUnlockRoundTripAndClear(t *testing.T) {
	if !AutoUnlockSupported() {
		t.Skip("Windows CurrentUser DPAPI")
	}
	dir := t.TempDir()
	const password = "Only a temporary 测试 master password"
	if err := SaveVerifier(dir, password); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(VerifierPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	if err := SaveAutoUnlock(dir, password); err != nil {
		t.Fatal(err)
	}
	blob, err := os.ReadFile(AutoUnlockPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(blob, []byte(password)) {
		t.Fatal("master password persisted in plaintext")
	}
	vault := NewVault()
	ok, err := TryAutoUnlock(vault, dir, func(pw string) bool { return pw == password })
	if err != nil || !ok {
		t.Fatalf("DPAPI roundtrip = %v, %v", ok, err)
	}
	if got, err := vault.Get(); err != nil || got != password {
		t.Fatal("vault not unlocked with original password")
	}
	after, err := os.ReadFile(VerifierPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("automatic unlock changed existing verifier")
	}
	if err := ClearAutoUnlock(dir); err != nil {
		t.Fatal(err)
	}
	if err := ClearAutoUnlock(dir); err != nil {
		t.Fatal(err)
	}
	vault.Clear()
	if ok, err := TryAutoUnlock(vault, dir, nil); ok || err != nil {
		t.Fatalf("removed credential = %v, %v", ok, err)
	}
}

func TestAutoUnlockBadCacheNeverSetsVault(t *testing.T) {
	if !AutoUnlockSupported() {
		t.Skip("Windows CurrentUser DPAPI")
	}
	for _, scenario := range []string{"corrupt", "changed-verifier", "changed-data"} {
		t.Run(scenario, func(t *testing.T) {
			dir := t.TempDir()
			if err := SaveVerifier(dir, "original"); err != nil {
				t.Fatal(err)
			}
			if err := SaveAutoUnlock(dir, "original"); err != nil {
				t.Fatal(err)
			}
			probe := func(string) bool { return true }
			switch scenario {
			case "corrupt":
				if err := os.WriteFile(AutoUnlockPath(dir), []byte(autoUnlockHeader+"broken dpapi blob"), 0600); err != nil {
					t.Fatal(err)
				}
			case "changed-verifier":
				if err := SaveVerifier(dir, "new-master-password"); err != nil {
					t.Fatal(err)
				}
			case "changed-data":
				probe = func(string) bool { return false }
			}
			vault := NewVault()
			if ok, err := TryAutoUnlock(vault, dir, probe); ok || err == nil {
				t.Fatalf("bad cache = %v, %v", ok, err)
			}
			if _, err := vault.Get(); err == nil {
				t.Fatal("bad cache unlocked vault")
			}
			if _, err := os.Stat(AutoUnlockPath(dir)); !os.IsNotExist(err) {
				t.Fatalf("invalid credential not removed: %v", err)
			}
			if _, err := os.Stat(VerifierPath(dir)); err != nil {
				t.Fatal("fallback deleted user verifier")
			}
		})
	}
}

func TestAutoUnlockRefusesUnverifiedPassword(t *testing.T) {
	if !AutoUnlockSupported() {
		t.Skip("Windows CurrentUser DPAPI")
	}
	dir := t.TempDir()
	if err := SaveVerifier(dir, "correct"); err != nil {
		t.Fatal(err)
	}
	if err := SaveAutoUnlock(dir, "wrong"); err == nil {
		t.Fatal("unverified password accepted")
	}
	if _, err := os.Stat(AutoUnlockPath(dir)); !os.IsNotExist(err) {
		t.Fatalf("unexpected credential: %v", err)
	}
}
