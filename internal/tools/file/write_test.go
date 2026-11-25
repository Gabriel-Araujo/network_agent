package filetools

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteFileAtomicCreateAndReplace(t *testing.T) {
	root := t.TempDir()

	out, err := WriteFile(root, "rr1/frr.conf", "hostname rr1\n")
	if err != nil {
		t.Fatalf("WriteFile create failed: %v", err)
	}
	if !strings.HasPrefix(out, WRITE_CREATED_NOTICE) {
		t.Errorf("create notice mismatch: %q", out)
	}

	got, err := os.ReadFile(filepath.Join(root, "rr1", "frr.conf"))
	if err != nil {
		t.Fatalf("reading created file: %v", err)
	}
	if string(got) != "hostname rr1\n" {
		t.Errorf("content = %q, want %q", string(got), "hostname rr1\n")
	}

	// Replace existing file.
	out2, err := WriteFile(root, "rr1/frr.conf", "hostname rr1-v2\n")
	if err != nil {
		t.Fatalf("WriteFile replace failed: %v", err)
	}
	if !strings.HasPrefix(out2, WRITE_REPLACED_NOTICE) {
		t.Errorf("replace notice mismatch: %q", out2)
	}

	got2, err := os.ReadFile(filepath.Join(root, "rr1", "frr.conf"))
	if err != nil {
		t.Fatalf("reading replaced file: %v", err)
	}
	if string(got2) != "hostname rr1-v2\n" {
		t.Errorf("replaced content = %q, want %q", string(got2), "hostname rr1-v2\n")
	}

	// No stray .tmp files should remain.
	entries, err := os.ReadDir(filepath.Join(root, "rr1"))
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Errorf("stray temporary file left behind: %s", e.Name())
		}
	}
}

func TestWriteFileRejectsOutsideRootAndTooLarge(t *testing.T) {
	root := t.TempDir()

	if _, err := WriteFile(root, "../escape.conf", "bad"); !errors.Is(err, ErrOutsideRoot) {
		t.Errorf("outside root err = %v, want ErrOutsideRoot", err)
	}

	oversized := strings.Repeat("a", MAX_EDIT_FILE_SIZE+1)
	if _, err := WriteFile(root, "big.conf", oversized); !errors.Is(err, ErrTooLarge) {
		t.Errorf("too large err = %v, want ErrTooLarge", err)
	}
}
