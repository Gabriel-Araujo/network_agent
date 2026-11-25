package filetools

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/Gabriel-Araujo/network_agent/pkg/util"
	"github.com/google/uuid"
)

const (
	writeRenameAttempts = 5
	writeRenameDelay    = 20 * time.Millisecond
)

// WriteFile grava content em filePath, resolvido contra workingDirectory,
// criando o diretório que falte. A escrita é atômica (arquivo temporário no
// mesmo diretório + rename com retry seguro para Windows/NTFS). Devolve o que
// o modelo lê e a falha tipada (ver ReadFile).
func WriteFile(workingDirectory string, filePath string, content string) (string, error) {
	path, err := util.SafePath(workingDirectory, filePath)

	if err != nil {
		log.Error("caminho inválido", "path", filePath, "err", err)
		return fmt.Sprintf("Error %s", err), fmt.Errorf("%w: %w", ErrOutsideRoot, err)
	}

	_, err = os.Stat(path)
	replaced := err == nil

	if len(content) > MAX_EDIT_FILE_SIZE {
		return fmt.Sprintf("Error: Content is too large. Content has %s bu the limit is %s", util.FormatFileSize(int64(len(content))), util.FormatFileSize(int64(MAX_EDIT_FILE_SIZE))), ErrTooLarge
	}

	dir := filepath.Dir(path)
	err = os.MkdirAll(dir, 0755)
	if err != nil {
		log.Error("falha ao criar diretório", "dir", dir, "err", err)
		return "Error: failed to create directory", fmt.Errorf("criando o diretório %s: %w", dir, err)
	}

	if err := writeFileAtomic(path, []byte(content)); err != nil {
		log.Error("falha ao escrever arquivo", "path", path, "err", err)
		return "Error: failed to write File content", fmt.Errorf("gravando o arquivo: %w", err)
	}

	if replaced {
		return WRITE_REPLACED_NOTICE + filepath.ToSlash(path) + "\n" + content, nil
	}
	return WRITE_CREATED_NOTICE + filepath.ToSlash(path) + "\n" + content, nil
}

func writeFileAtomic(path string, data []byte) error {
	tmp := path + "." + uuid.NewString()[:8] + ".tmp"
	if err := os.WriteFile(tmp, data, 0644); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	var renameErr error
	for i := range writeRenameAttempts {
		if i > 0 {
			time.Sleep(writeRenameDelay)
		}
		if renameErr = os.Rename(tmp, path); renameErr == nil {
			return nil
		}
	}
	_ = os.Remove(tmp)
	return renameErr
}
