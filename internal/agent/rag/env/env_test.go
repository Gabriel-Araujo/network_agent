package env

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Gabriel-Araujo/network_agent/internal/config"
)

func TestLoadEnvReadsFromAppConfigDir(t *testing.T) {
	dir := t.TempDir()
	t.Cleanup(config.SetDir(dir))
	t.Setenv("DATABASE_URL", "")
	t.Setenv("EMBEDDING_MODEL", "")

	content := "DATABASE_URL=postgres://app:secret@localhost:5433/frr_rag\nEMBEDDING_MODEL=custom-embed\n"
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	dsn, model := LoadEnv()
	if dsn != "postgres://app:secret@localhost:5433/frr_rag" {
		t.Fatalf("dsn = %q, want config dir .env value", dsn)
	}
	if model != "custom-embed" {
		t.Fatalf("model = %q, want custom-embed", model)
	}
}

func TestLoadEnvProcessEnvOverridesConfigDir(t *testing.T) {
	dir := t.TempDir()
	t.Cleanup(config.SetDir(dir))
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("DATABASE_URL=postgres://from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DATABASE_URL", "postgres://from-env")

	dsn, _ := LoadEnv()
	if dsn != "postgres://from-env" {
		t.Fatalf("dsn = %q, want postgres://from-env", dsn)
	}
}

func TestReadFirstEnvKeyFallsBackAcrossCandidates(t *testing.T) {
	dir := t.TempDir()
	first := filepath.Join(dir, "first.env")
	second := filepath.Join(dir, "second.env")

	if err := os.WriteFile(first, []byte("OTHER_KEY=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(second, []byte("DATABASE_URL=postgres://fallback\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	got := readFirstEnvKey([]string{
		filepath.Join(dir, "missing.env"),
		first,
		second,
	}, "DATABASE_URL")
	if got != "postgres://fallback" {
		t.Fatalf("readFirstEnvKey = %q, want postgres://fallback", got)
	}
}
