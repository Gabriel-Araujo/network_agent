package env

import (
	"bufio"
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/Gabriel-Araujo/network_agent/internal/agent/rag"
	"github.com/Gabriel-Araujo/network_agent/internal/agent/rag/retriever"
	"github.com/Gabriel-Araujo/network_agent/internal/config"
	"github.com/Gabriel-Araujo/network_agent/internal/paths"
	"github.com/Gabriel-Araujo/network_agent/pkg/db"
)

// LoadEnv lê as variáveis usadas pelo retriever. Para cada chave,
// prioriza a variável de ambiente real; se ausente, procura em arquivos .env
// nesta ordem:
//  1. ~/.network_agent/.env (diretório de dados do app — config.Dir())
//  2. .env ao lado do executável
//  3. .env na raiz do repositório (paths.RepoFile(".env"))
//  4. .env no diretório de trabalho atual
func LoadEnv() (datasourceURL, embeddingModel string) {
	datasourceURL = firstNonEmpty(os.Getenv("DATABASE_URL"), envFileValue("DATABASE_URL"))
	embeddingModel = firstNonEmpty(os.Getenv("EMBEDDING_MODEL"), envFileValue("EMBEDDING_MODEL"))
	if embeddingModel == "" {
		embeddingModel = rag.DefaultEmbeddingModel
	}
	return datasourceURL, embeddingModel
}

// envFileValue lê a chave dada do primeiro arquivo .env candidato que a defina
// (sem sobrecarregar variáveis de ambiente). Retorna string vazia se não houver.
func envFileValue(key string) string {
	return readFirstEnvKey(envFileCandidates(), key)
}

func envFileCandidates() []string {
	var candidates []string
	if dir := config.Dir(); dir != "" {
		candidates = append(candidates, filepath.Join(dir, ".env"))
	}
	if exe, err := os.Executable(); err == nil {
		candidates = append(candidates, filepath.Join(filepath.Dir(exe), ".env"))
		if resolved, rErr := filepath.EvalSymlinks(exe); rErr == nil && resolved != exe {
			candidates = append(candidates, filepath.Join(filepath.Dir(resolved), ".env"))
		}
	}
	if repoEnv, err := paths.RepoFile(".env"); err == nil {
		candidates = append(candidates, repoEnv)
	}
	if wd, err := os.Getwd(); err == nil {
		candidates = append(candidates, filepath.Join(wd, ".env"))
	}
	return candidates
}

func readFirstEnvKey(filePaths []string, key string) string {
	seen := make(map[string]struct{}, len(filePaths))
	for _, p := range filePaths {
		if p == "" {
			continue
		}
		clean := filepath.Clean(p)
		if _, dup := seen[clean]; dup {
			continue
		}
		seen[clean] = struct{}{}
		if v := ReadEnvKey(clean, key); v != "" {
			return v
		}
	}
	return ""
}

// ReadEnvKey lê uma chave KEY=value de um arquivo .env, ignorando linhas
// vazias e comentários (#). Retorna string vazia se não encontrada.
func ReadEnvKey(envPath, key string) string {
	f, err := os.Open(envPath)
	if err != nil {
		return ""
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		if strings.TrimSpace(k) == key {
			return strings.Trim(strings.TrimSpace(v), `"'`)
		}
	}
	return ""
}

// firstNonEmpty retorna a primeira string não-vazia.
func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// SanityProbe resume uma verificação de sanidade leve contra o banco:
// contagem de chunks, hits de full-text e hits de busca vetorial.
type SanityProbe struct {
	ChunkCount int64
	FTSHits    int
	VectorHits int
}

// Probe executa as verificações de sanidade do schema, sem depender de
// chamadas de embedding reais (usa um vetor zero com a dimensão configurada apenas para
// exercitar o ORDER BY `embedding <=> $1::vector`).
func Probe(ctx context.Context, dsn string) (*SanityProbe, error) {
	s, err := db.OpenDB(ctx, dsn)
	if err != nil {
		return nil, err
	}

	// Vetor zero: válido para o operador <=>, dispensa chamada ao embedder.
	zero := make([]float64, rag.EmbeddingDimension)

	var p SanityProbe
	if err := s.Pool.QueryRow(ctx, `SELECT count(*) FROM frr_docs;`).Scan(&p.ChunkCount); err != nil {
		return nil, err
	}

	if err := s.Pool.QueryRow(ctx,
		`SELECT count(*) FROM frr_docs WHERE content_tsv @@ plainto_tsquery('english', 'bgp neighbor');`,
	).Scan(&p.FTSHits); err != nil {
		return nil, err
	}

	if err := s.Pool.QueryRow(ctx,
		`SELECT count(*) FROM (SELECT 1 FROM frr_docs ORDER BY embedding <=> $1::vector LIMIT 3) x;`,
		retriever.VectorLiteral(zero),
	).Scan(&p.VectorHits); err != nil {
		return nil, err
	}

	return &p, nil
}
