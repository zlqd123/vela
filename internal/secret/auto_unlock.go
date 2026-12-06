package secret

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const AutoUnlockFileName = "vault_auto_unlock.dpapi"
const autoUnlockHeader = "vela-vault-auto-unlock-v1\x00"

var ErrAutoUnlockUnavailable = errors.New("automatic vault unlock is only available on Windows")
var ErrAutoUnlockStale = errors.New("saved vault credential is no longer valid")

type autoUnlockCredential struct {
	Password string `json:"password"`
	Verifier string `json:"verifier"`
}

// AutoUnlockPath is a local, Windows-account-protected credential, never a
// replacement for the existing vault verifier or encrypted user data.
func AutoUnlockPath(dir string) string { return filepath.Join(dir, AutoUnlockFileName) }

// SaveAutoUnlock requires an independently verified master password. Its only
// persisted representation is a DPAPI CurrentUser blob, bound to this verifier.
func SaveAutoUnlock(dir, password string) error {
	if !AutoUnlockSupported() {
		return ErrAutoUnlockUnavailable
	}
	if strings.TrimSpace(dir) == "" {
		return errors.New("user data dir is empty")
	}
	verifier, err := LoadVerifierCiphertext(dir)
	if err != nil {
		return err
	}
	if verifier == "" || CheckPassword(verifier, password) != nil {
		return ErrAutoUnlockStale
	}
	plain, err := json.Marshal(autoUnlockCredential{Password: password, Verifier: verifierFingerprint(verifier)})
	if err != nil {
		return err
	}
	defer clear(plain)
	sealed, err := protectAutoUnlock(plain)
	if err != nil {
		return fmt.Errorf("protect vault credential: %w", err)
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, ".vault-auto-unlock-*")
	if err != nil {
		return err
	}
	name := file.Name()
	defer func() { _ = os.Remove(name) }()
	if _, err = file.Write(append([]byte(autoUnlockHeader), sealed...)); err != nil {
		_ = file.Close()
		return err
	}
	if err = file.Close(); err != nil {
		return err
	}
	return os.Rename(name, AutoUnlockPath(dir))
}

// ClearAutoUnlock removes only the saved automatic credential. It never touches
// the master password, verifier, or any encrypted secrets.
func ClearAutoUnlock(dir string) error {
	if strings.TrimSpace(dir) == "" {
		return errors.New("user data dir is empty")
	}
	err := os.Remove(AutoUnlockPath(dir))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// TryAutoUnlock sets the process vault only after both verifier and optional
// current-data probe agree. Any error leaves it locked for the normal prompt.
func TryAutoUnlock(vault *Vault, dir string, probe func(string) bool) (bool, error) {
	if !AutoUnlockSupported() {
		return false, ErrAutoUnlockUnavailable
	}
	if vault == nil || strings.TrimSpace(dir) == "" {
		return false, ErrAutoUnlockStale
	}
	password, err := loadAutoUnlock(dir, probe)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			_ = ClearAutoUnlock(dir)
			return false, err
		}
		return false, nil
	}
	vault.Set(password)
	return true, nil
}

func loadAutoUnlock(dir string, probe func(string) bool) (string, error) {
	file, err := os.Open(AutoUnlockPath(dir))
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	blob, err := io.ReadAll(io.LimitReader(file, 64*1024+1))
	if err != nil {
		return "", err
	}
	if len(blob) > 64*1024 || !bytes.HasPrefix(blob, []byte(autoUnlockHeader)) {
		return "", ErrAutoUnlockStale
	}
	plain, err := unprotectAutoUnlock(blob[len(autoUnlockHeader):])
	if err != nil {
		return "", fmt.Errorf("unprotect vault credential: %w", err)
	}
	defer clear(plain)
	var credential autoUnlockCredential
	if json.Unmarshal(plain, &credential) != nil || credential.Password == "" {
		return "", ErrAutoUnlockStale
	}
	verifier, err := LoadVerifierCiphertext(dir)
	if err != nil {
		return "", err
	}
	if verifier == "" || credential.Verifier != verifierFingerprint(verifier) || CheckPassword(verifier, credential.Password) != nil {
		return "", ErrAutoUnlockStale
	}
	if probe != nil && !probe(credential.Password) {
		return "", ErrAutoUnlockStale
	}
	return credential.Password, nil
}

func verifierFingerprint(verifier string) string {
	digest := sha256.Sum256([]byte(verifier))
	return hex.EncodeToString(digest[:])
}
