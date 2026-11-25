package config

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"

	resources "github.com/Gabriel-Araujo/network_agent"
)

// Dir devolve o diretório de dados do aplicativo no home (~/.network_agent):
// o diretório que contém o config.json e, ao lado dele, o history/, o logs/ e
// o espelho do material do agente. O literal do nome mora em constants.go e
// não se repete: todo caminho do app no home se deriva daqui.
func Dir() string {
	return filepath.Dir(fileLocation)
}

// SetDir aponta o diretório de dados do app para dir e devolve a função que
// restaura o anterior (molde do SetCreator, para t.Cleanup). É a costura de
// teste do home, exportada porque quem grava nele mora fora deste pacote — o
// espelho do retrieval e o do briefing —, e um teste que não possa trocar o
// home escreveria no ~/.network_agent da máquina que roda o teste.
func SetDir(dir string) (restore func()) {
	materialMu.Lock()
	saved := fileLocation
	fileLocation = filepath.Join(dir, configFileName)
	seededDir = ""
	materialMu.Unlock()
	return func() {
		materialMu.Lock()
		fileLocation = saved
		seededDir = ""
		materialMu.Unlock()
	}
}

// materialMu serializa a reconciliação do espelho e o reset de SetDir dentro
// do processo. seededDir guarda o último Dir() projetado só para distinguir o
// log da primeira projeção de uma reconciliação por desvio externo.
var (
	materialMu sync.Mutex
	seededDir  string
)

// MaterialRoot reconcilia o espelho com o material embutido neste binário e
// devolve a raiz contra a qual um caminho "resources/..." resolve — o mesmo
// diretório que Dir(), porque a projeção preserva o caminho embutido (ADR 0004).
//
// Existe para quem precisa da raiz em vez de um arquivo: a regra de prefixo
// das file tools escolhe entre esta raiz e o Workspace e depois deixa o
// SafePath juntar o relativo, então ela pede a raiz, não o join.
func MaterialRoot() (string, error) {
	return syncMaterial()
}

// MaterialFile devolve o caminho absoluto de um arquivo de material do agente
// dentro do espelho, reconciliando-o antes contra o material embutido no
// binário.
//
// O relativo é o mesmo que a árvore de fonte usa — MaterialFile("resources/agents")
// —, porque o espelho preserva o caminho embutido (ADR 0004): é o que mantém o
// "resources/agents/teacher/tech-packs/" que o AGENT.md do Teacher ensina
// literalmente verdadeiro, agora resolvendo contra o home.
//
// Substitui paths.RepoFile no caminho de material do agente: a origem é o
// binário, não a árvore de fonte, logo nada aqui depende de o repo existir na
// máquina que roda o app.
func MaterialFile(rel string) (string, error) {
	root, err := syncMaterial()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, filepath.FromSlash(rel)), nil
}

// syncMaterial garante que todo arquivo embutido em resources.Material exista
// em Dir() com os mesmos bytes: resources/agents/x no embed.FS vira
// <Dir()>/resources/agents/x no disco.
//
// É projeção contínua, não cópia-uma-vez-por-processo: cada leitura de
// material compara o disco com o embutido e reescreve o que divergiu. Se outro
// processo (por exemplo, um binário ou teste de outra branch/worktree) ou uma
// edição externa sobrescrever o espelho com o app aberto, a próxima leitura
// restaura o conteúdo deste binário em vez de carregar arquivos de outra versão.
// Quando nada divergiu, nenhum arquivo é reescrito.
func syncMaterial() (string, error) {
	materialMu.Lock()
	defer materialMu.Unlock()

	root := Dir()
	updated := 0

	err := fs.WalkDir(resources.Material, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		embedded, err := resources.Material.ReadFile(path)
		if err != nil {
			return err
		}
		dst := filepath.Join(root, filepath.FromSlash(path))
		if onDisk, rErr := os.ReadFile(dst); rErr == nil && bytes.Equal(onDisk, embedded) {
			return nil
		}
		if err := writeMaterialAtomic(dst, embedded); err != nil {
			return err
		}
		updated++
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("config: falha ao projetar o material do agente em %s: %w", root, err)
	}

	if seededDir != root {
		seededDir = root
		log.Debugf("material do agente projetado em %s\n", root)
	} else if updated > 0 {
		log.Warnf("material do agente reconciliado em %s (%d arquivo(s) restaurado(s))\n", root, updated)
	}
	return root, nil
}

// writeMaterialAtomic grava data em dst via arquivo temporário único no mesmo
// diretório + rename, evitando leituras parciais entre processos concorrentes.
// As tentativas curtas no rename cobrem janelas de handle aberto no Windows.
func writeMaterialAtomic(dst string, data []byte) error {
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".material-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, 0o600); err != nil {
		return err
	}
	var renameErr error
	for attempt := range 5 {
		if attempt > 0 {
			time.Sleep(20 * time.Millisecond)
		}
		if renameErr = os.Rename(tmpName, dst); renameErr == nil {
			cleanup = false
			return nil
		}
	}
	return renameErr
}
