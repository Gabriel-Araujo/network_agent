package paths

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFindRepoRootSkipsAuxiliaryModules(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module "+modulePath+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	auxDir := filepath.Join(root, "cmd", "ui", "build")
	if err := os.MkdirAll(auxDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(auxDir, "go.mod"), []byte("module buildassets\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	got, ok := findRepoRoot(auxDir)
	if !ok {
		t.Fatal("findRepoRoot deveria atravessar módulo auxiliar e achar a raiz")
	}
	if got != root {
		t.Fatalf("findRepoRoot(%q) = %q, want %q", auxDir, got, root)
	}
}

func TestFindRepoRootReturnsFalseOutsideModule(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/other\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if got, ok := findRepoRoot(dir); ok {
		t.Fatalf("findRepoRoot(%q) = (%q, true), esperado false fora do módulo", dir, got)
	}
}

func TestRepoRoot(t *testing.T) {
	root, err := RepoRoot()
	if err != nil {
		t.Fatalf("RepoRoot() error = %v", err)
	}
	if !isRepoRoot(root) {
		t.Fatalf("RepoRoot() = %q não contém o go.mod do módulo", root)
	}
}
