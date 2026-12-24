package bangumi

import (
	"os"
	"path/filepath"
	"testing"

	"doriyamedia/internal/config"
)

func testService(dir, secret string) *Service {
	return &Service{Cfg: &config.Config{DataDir: dir, Secret: secret}}
}

func TestTokenKeySurvivesConfigSecretChange(t *testing.T) {
	dir := t.TempDir()

	first := testService(dir, "old-secret")
	enc, err := first.encryptUserToken(42, "bgm-token")
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}

	// A fresh process with a different config secret must still read the token:
	// the encryption key lives beside the database, not in config.json.
	second := testService(dir, "new-secret")
	token, legacy, err := second.decryptUserToken(42, enc)
	if err != nil {
		t.Fatalf("decrypt after secret change: %v", err)
	}
	if token != "bgm-token" || legacy {
		t.Fatalf("got token=%q legacy=%v", token, legacy)
	}

	info, err := os.Stat(filepath.Join(dir, tokenKeyFile))
	if err != nil {
		t.Fatalf("stat key file: %v", err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("key file permissions too open: %v", info.Mode().Perm())
	}
}

func TestLegacySecretTokenDecryptsAndReportsMigration(t *testing.T) {
	dir := t.TempDir()
	legacyEnc, err := encryptTokenWithKey(tokenKey("legacy-secret"), 7, "legacy-token")
	if err != nil {
		t.Fatalf("encrypt legacy: %v", err)
	}

	s := testService(dir, "legacy-secret")
	token, legacy, err := s.decryptUserToken(7, legacyEnc)
	if err != nil {
		t.Fatalf("decrypt legacy: %v", err)
	}
	if token != "legacy-token" || !legacy {
		t.Fatalf("expected legacy migration, got token=%q legacy=%v", token, legacy)
	}
}
