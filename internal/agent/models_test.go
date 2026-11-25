package agent

import (
	"testing"
)

func TestConnectEmbedAgentDefaultsAndEnv(t *testing.T) {
	t.Run("fallback para defaultEmbeddingModel quando vazio", func(t *testing.T) {
		t.Setenv("EMBEDDING_MODEL", "")
		t.Setenv("EMBEDDING_BASE_URL", "")
		t.Setenv("EMBEDDING_API_KEY", "")

		a, err := ConnectEmbedAgent("")
		if err != nil {
			t.Fatalf("ConnectEmbedAgent(\"\") error = %v", err)
		}
		if a.ModelName != defaultEmbeddingModel {
			t.Errorf("ModelName = %q, want %q", a.ModelName, defaultEmbeddingModel)
		}
	})

	t.Run("respeita EMBEDDING_MODEL do ambiente", func(t *testing.T) {
		t.Setenv("EMBEDDING_MODEL", "custom-embed-v1")
		t.Setenv("EMBEDDING_BASE_URL", "http://127.0.0.1:9999/v1")

		a, err := ConnectEmbedAgent("")
		if err != nil {
			t.Fatalf("ConnectEmbedAgent error = %v", err)
		}
		if a.ModelName != "custom-embed-v1" {
			t.Errorf("ModelName = %q, want %q", a.ModelName, "custom-embed-v1")
		}
	})

	t.Run("argumento explícito vence EMBEDDING_MODEL", func(t *testing.T) {
		t.Setenv("EMBEDDING_MODEL", "env-model")
		a, err := ConnectEmbedAgent("explicit-model")
		if err != nil {
			t.Fatalf("ConnectEmbedAgent error = %v", err)
		}
		if a.ModelName != "explicit-model" {
			t.Errorf("ModelName = %q, want %q", a.ModelName, "explicit-model")
		}
	})

	t.Run("EMBEDDING_BASE_URL inválida retorna erro sem panic", func(t *testing.T) {
		t.Setenv("EMBEDDING_BASE_URL", "not-a-url")
		if _, err := ConnectEmbedAgent(""); err == nil {
			t.Fatal("esperava erro para EMBEDDING_BASE_URL inválida")
		}
	})
}
