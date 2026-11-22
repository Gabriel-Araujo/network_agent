package tools

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Gabriel-Araujo/network_agent/internal/config"
	filetools "github.com/Gabriel-Araujo/network_agent/internal/tools/file"
)

func TestWriteWorkspaceFileCreatesReplacesAndEnforcesGuards(t *testing.T) {
	t.Cleanup(config.SetDir(t.TempDir()))

	workspace := t.TempDir()

	// 1. Cria novo arquivo no Workspace.
	res, rep := WriteWorkspaceFile(workspace, "frr.conf", "frr defaults traditional\nhostname r1\n")
	if rep != nil {
		t.Fatalf("WriteWorkspaceFile create failed: %+v", rep)
	}
	if res.Replaced {
		t.Errorf("Replaced = true on first write, want false")
	}
	if !strings.HasPrefix(res.Notice, filetools.WRITE_CREATED_NOTICE) {
		t.Errorf("Notice = %q, want prefix %q", res.Notice, filetools.WRITE_CREATED_NOTICE)
	}
	raw, err := os.ReadFile(filepath.Join(workspace, "frr.conf"))
	if err != nil {
		t.Fatalf("reading written frr.conf: %v", err)
	}
	if string(raw) != "frr defaults traditional\nhostname r1\n" {
		t.Errorf("content = %q", string(raw))
	}

	// 2. Substitui arquivo existente no Workspace.
	res2, rep := WriteWorkspaceFile(workspace, "frr.conf", "frr defaults traditional\nhostname r2\n")
	if rep != nil {
		t.Fatalf("WriteWorkspaceFile replace failed: %+v", rep)
	}
	if !res2.Replaced {
		t.Errorf("Replaced = false on second write, want true")
	}
	if !strings.HasPrefix(res2.Notice, filetools.WRITE_REPLACED_NOTICE) {
		t.Errorf("Notice = %q, want prefix %q", res2.Notice, filetools.WRITE_REPLACED_NOTICE)
	}

	// 3. Guarda ErrNoWorkspace (workspace vazio).
	_, rep = WriteWorkspaceFile("", "frr.conf", "x")
	if rep == nil || !errors.Is(rep.Err, filetools.ErrNoWorkspace) {
		t.Errorf("empty workspace report = %+v, want ErrNoWorkspace", rep)
	}

	// 4. Guarda ErrWorkspaceGone (pasta removida).
	gone := filepath.Join(t.TempDir(), "removed-workspace")
	_, rep = WriteWorkspaceFile(gone, "frr.conf", "x")
	if rep == nil || !errors.Is(rep.Err, filetools.ErrWorkspaceGone) {
		t.Errorf("gone workspace report = %+v, want ErrWorkspaceGone", rep)
	}

	// 5. Guarda ErrReadOnlyRoot (prefixo resources/ e raiz do app).
	_, rep = WriteWorkspaceFile(workspace, "resources/agents/builder/CONTEXT.md", "x")
	if rep == nil || !errors.Is(rep.Err, filetools.ErrReadOnlyRoot) {
		t.Errorf("mirror prefix report = %+v, want ErrReadOnlyRoot", rep)
	}
	appRoot, err := config.MaterialRoot()
	if err != nil {
		t.Fatalf("MaterialRoot: %v", err)
	}
	_, rep = WriteWorkspaceFile(appRoot, "frr.conf", "x")
	if rep == nil || !errors.Is(rep.Err, filetools.ErrReadOnlyRoot) {
		t.Errorf("appRoot workspace report = %+v, want ErrReadOnlyRoot", rep)
	}
}
