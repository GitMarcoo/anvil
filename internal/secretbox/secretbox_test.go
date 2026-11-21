package secretbox

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSealOpenAndBinding(t *testing.T) {
	path := filepath.Join(t.TempDir(), "keys", "master.key")
	box, created, err := Load("", path, true)
	if err != nil || !created {
		t.Fatalf("Load: created=%v err=%v", created, err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("key file mode: %v %v", info, err)
	}
	sealed, err := box.Seal("ghp_secret", "conn_1")
	if err != nil {
		t.Fatal(err)
	}
	if sealed == "ghp_secret" || len(sealed) < 20 {
		t.Fatalf("not encrypted: %q", sealed)
	}
	if plain, err := box.Open(sealed, "conn_1"); err != nil || plain != "ghp_secret" {
		t.Fatalf("Open = %q, %v", plain, err)
	}
	if _, err := box.Open(sealed, "conn_2"); err == nil {
		t.Fatal("ciphertext moved to another row must not decrypt")
	}
	// The same file loads the same key.
	again, created, err := Load("", path, true)
	if err != nil || created {
		t.Fatalf("reload: created=%v err=%v", created, err)
	}
	if plain, err := again.Open(sealed, "conn_1"); err != nil || plain != "ghp_secret" {
		t.Fatalf("reloaded Open = %q, %v", plain, err)
	}
	other, _, _ := Load("", filepath.Join(t.TempDir(), "other.key"), true)
	if _, err := other.Open(sealed, "conn_1"); err == nil {
		t.Fatal("a different key must not decrypt")
	}
}

func TestLoadRejectsBadKeysAndMissingFile(t *testing.T) {
	if _, _, err := Load("too-short", "", false); err == nil {
		t.Fatal("short env key accepted")
	}
	if _, _, err := Load("", filepath.Join(t.TempDir(), "missing.key"), false); err == nil {
		t.Fatal("missing key file accepted without create")
	}
}
