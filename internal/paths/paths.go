// Package paths resolves module-relative paths (e.g. resources/) from any
// working directory, so tests and binaries work regardless of the CWD.
package paths

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const modulePath = "github.com/Gabriel-Araujo/network_agent"

// RepoRoot returns the absolute path of the module root (the directory
// containing this module's go.mod). It tries the compile-time source file path
// first (so dev/test runs work from any CWD), and falls back to walking up from
// the current working directory and the running executable path so binaries
// built with -trimpath still resolve the repo root when launched from inside it.
func RepoRoot() (string, error) {
	if _, file, _, ok := runtime.Caller(0); ok && filepath.IsAbs(file) {
		if root, found := findRepoRoot(filepath.Dir(file)); found {
			return root, nil
		}
	}

	if wd, err := os.Getwd(); err == nil {
		if root, found := findRepoRoot(wd); found {
			return root, nil
		}
	}

	if exe, err := os.Executable(); err == nil {
		if root, found := findRepoRoot(filepath.Dir(exe)); found {
			return root, nil
		}
		if resolved, rErr := filepath.EvalSymlinks(exe); rErr == nil && resolved != exe {
			if root, found := findRepoRoot(filepath.Dir(resolved)); found {
				return root, nil
			}
		}
	}

	return "", fmt.Errorf("go.mod de %s não encontrado", modulePath)
}

func findRepoRoot(start string) (string, bool) {
	dir, err := filepath.Abs(start)
	if err != nil {
		return "", false
	}
	for {
		if isRepoRoot(dir) {
			return dir, true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", false
		}
		dir = parent
	}
}

// isRepoRoot confirma que dir tem o go.mod do módulo principal, evitando parar
// em módulos auxiliares dentro do repositório (como cmd/ui/build/go.mod).
func isRepoRoot(dir string) bool {
	f, err := os.Open(filepath.Join(dir, "go.mod"))
	if err != nil {
		return false
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) >= 2 && fields[0] == "module" {
			return fields[1] == modulePath
		}
	}
	return false
}

// RepoFile returns the absolute path of a file under the module root,
// e.g. RepoFile("resources/agent/skills").
func RepoFile(rel string) (string, error) {
	root, err := RepoRoot()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, filepath.FromSlash(rel)), nil
}
