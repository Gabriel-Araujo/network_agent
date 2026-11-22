package agent

import (
	"fmt"
	"net/url"
	"os"
	"strings"

	"github.com/Gabriel-Araujo/network_agent/internal/logger"
)

// defaultEmbeddingModel mantém alinhamento com rag.DefaultEmbeddingModel
// (VECTOR(2560) em frr_docs) sem introduzir ciclo de import com internal/agent/rag.
const defaultEmbeddingModel = "text-embedding-qwen3-embedding-4b"

var log = logger.Named("MODELS")

func LoadTestAgent() *Agent {
	// Sem Workspace: estes dois agentes servem embedding e teste de modelo, e
	// nenhum dos dois chama file tool.
	_agent, err := Connect(getTestConfig(), "")

	if err != nil {
		log.Panicf("falha ao carregar o agente de teste: %v", err)
	}

	return _agent
}

func LoadEmbbedAgent() *Agent {
	_agent, err := Connect(getEmbedConfig(), "")

	if err != nil {
		log.Panicf("falha ao carregar o agente de embedding: %v", err)
	}

	return _agent
}

// ConnectEmbedAgent constrói o agente de embedding com retorno de erro
// explícito (sem log.Panicf), respeitando o modelo informado, depois a variável
// EMBEDDING_MODEL e por fim rag.DefaultEmbeddingModel. Permite sobrescrever o
// endpoint via EMBEDDING_BASE_URL e EMBEDDING_API_KEY.
func ConnectEmbedAgent(embeddingModel string) (*Agent, error) {
	cfg := getEmbedConfig()
	provider := &cfg.Providers[0]

	model := strings.TrimSpace(embeddingModel)
	if model == "" {
		model = strings.TrimSpace(os.Getenv("EMBEDDING_MODEL"))
	}
	if model == "" {
		model = defaultEmbeddingModel
	}
	provider.Models[provider.DefaultModel].Id = model

	if baseURL := strings.TrimSpace(os.Getenv("EMBEDDING_BASE_URL")); baseURL != "" {
		u, err := url.Parse(baseURL)
		if err != nil || u.Scheme == "" || u.Host == "" {
			return nil, fmt.Errorf("EMBEDDING_BASE_URL inválida %q", baseURL)
		}
		provider.Url = baseURL
	}
	if apiKey := strings.TrimSpace(os.Getenv("EMBEDDING_API_KEY")); apiKey != "" {
		provider.ApiKey = apiKey
	}

	return Connect(cfg, "")
}
