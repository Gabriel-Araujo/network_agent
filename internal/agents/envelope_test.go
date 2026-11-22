package agents

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
	"github.com/openai/openai-go/v3/packages/respjson"
	"github.com/openai/openai-go/v3/responses"
)

func TestParseArtifactEnvelope(t *testing.T) {
	policy := StageOutputPolicy{
		Required:    []string{"frr.conf"},
		Optional:    []string{"daemons", "vtysh.conf"},
		Allowed:     map[string]bool{"frr.conf": true, "daemons": true, "vtysh.conf": true},
		AllowFences: map[string]bool{},
	}

	t.Run("multi-artefato válido normalizando CRLF", func(t *testing.T) {
		raw := "<artifact path=\"frr.conf\">\r\nfrr defaults traditional\r\nhostname R1\r\n</artifact>\r\n<artifact path=\"daemons\">\r\nzebra=yes\r\nbgpd=yes\r\n</artifact>"
		got, err := ParseArtifactEnvelope(raw, policy)
		if err != nil {
			t.Fatalf("ParseArtifactEnvelope: %v", err)
		}
		if got["frr.conf"] != "frr defaults traditional\nhostname R1" {
			t.Errorf("frr.conf = %q", got["frr.conf"])
		}
		if got["daemons"] != "zebra=yes\nbgpd=yes" {
			t.Errorf("daemons = %q", got["daemons"])
		}
	})

	t.Run("artefato vazio aceito (questions.md)", func(t *testing.T) {
		p := StageOutputPolicy{
			Required:    []string{"brief.json", "questions.md"},
			Allowed:     map[string]bool{"brief.json": true, "questions.md": true},
			AllowFences: map[string]bool{"questions.md": true},
		}
		raw := "<artifact path=\"brief.json\">\n{}\n</artifact>\n<artifact path=\"questions.md\"></artifact>"
		got, err := ParseArtifactEnvelope(raw, p)
		if err != nil {
			t.Fatalf("ParseArtifactEnvelope: %v", err)
		}
		if got["questions.md"] != "" {
			t.Errorf("questions.md = %q, want empty", got["questions.md"])
		}
	})

	t.Run("rejeita sem tags", func(t *testing.T) {
		_, err := ParseArtifactEnvelope("frr defaults traditional", policy)
		if !errors.Is(err, ErrEnvelopeParse) {
			t.Fatalf("err = %v, want ErrEnvelopeParse", err)
		}
	})

	t.Run("rejeita tag não fechada", func(t *testing.T) {
		_, err := ParseArtifactEnvelope("<artifact path=\"frr.conf\">\nfrr defaults traditional", policy)
		if !errors.Is(err, ErrEnvelopeParse) {
			t.Fatalf("err = %v, want ErrEnvelopeParse", err)
		}
	})

	t.Run("rejeita path traversal", func(t *testing.T) {
		_, err := ParseArtifactEnvelope("<artifact path=\"../frr.conf\">\nx\n</artifact>", policy)
		if !errors.Is(err, ErrEnvelopeParse) {
			t.Fatalf("err = %v, want ErrEnvelopeParse", err)
		}
	})

	t.Run("rejeita artefato não declarado", func(t *testing.T) {
		_, err := ParseArtifactEnvelope("<artifact path=\"frr.conf\">\nx\n</artifact><artifact path=\"bgpd.conf\">\ny\n</artifact>", policy)
		if !errors.Is(err, ErrEnvelopeParse) {
			t.Fatalf("err = %v, want ErrEnvelopeParse", err)
		}
	})

	t.Run("rejeita artefato duplicado", func(t *testing.T) {
		_, err := ParseArtifactEnvelope("<artifact path=\"frr.conf\">\nx\n</artifact><artifact path=\"frr.conf\">\ny\n</artifact>", policy)
		if !errors.Is(err, ErrEnvelopeParse) {
			t.Fatalf("err = %v, want ErrEnvelopeParse", err)
		}
	})

	t.Run("rejeita obrigatório ausente", func(t *testing.T) {
		_, err := ParseArtifactEnvelope("<artifact path=\"daemons\">\nbgpd=yes\n</artifact>", policy)
		if !errors.Is(err, ErrEnvelopeParse) {
			t.Fatalf("err = %v, want ErrEnvelopeParse", err)
		}
	})

	t.Run("rejeita code fence em artefato não-Markdown", func(t *testing.T) {
		_, err := ParseArtifactEnvelope("<artifact path=\"frr.conf\">\n```conf\nfrr defaults traditional\n```\n</artifact>", policy)
		if !errors.Is(err, ErrEnvelopeParse) {
			t.Fatalf("err = %v, want ErrEnvelopeParse", err)
		}
	})

	t.Run("permite code fence em review.md", func(t *testing.T) {
		p := StageOutputPolicy{
			Required:    []string{"review.md"},
			Allowed:     map[string]bool{"review.md": true},
			AllowFences: map[string]bool{"review.md": true},
		}
		_, err := ParseArtifactEnvelope("<artifact path=\"review.md\">\n```bash\nfrr-reload.py --test\n```\n</artifact>", p)
		if err != nil {
			t.Fatalf("ParseArtifactEnvelope unexpected err: %v", err)
		}
	})
}

func TestSumUsagePreservesJSONValidFlags(t *testing.T) {
	// Zero + zero mantém todas as flags inválidas ("não reportado").
	zero := SumUsage(responses.ResponseUsage{}, responses.ResponseUsage{})
	if zero.JSON.InputTokens.Valid() || zero.JSON.OutputTokens.Valid() || zero.JSON.TotalTokens.Valid() {
		t.Fatalf("zero + zero marcou Valid()=true indevidamente")
	}

	// Zero + reportado preserva Valid()=true (cenário clássico do acumulador inicializado em zero).
	u1 := responses.ResponseUsage{InputTokens: 1200, OutputTokens: 300, TotalTokens: 1500}
	u1.JSON.InputTokens = respjson.NewField("1200")
	u1.JSON.OutputTokens = respjson.NewField("300")
	u1.JSON.TotalTokens = respjson.NewField("1500")

	acc := SumUsage(responses.ResponseUsage{}, u1)
	if !acc.JSON.InputTokens.Valid() || !acc.JSON.OutputTokens.Valid() || !acc.JSON.TotalTokens.Valid() {
		t.Fatalf("SumUsage(zero, u1) perdeu flags JSON.*.Valid")
	}
	if acc.InputTokens != 1200 || acc.OutputTokens != 300 || acc.TotalTokens != 1500 {
		t.Fatalf("SumUsage(zero, u1) = %+v", acc)
	}

	// Acumulação de uma 2ª chamada com apenas InputTokens reportado preserva Output/Total do 1º e soma Input.
	u2 := responses.ResponseUsage{InputTokens: 2500}
	u2.JSON.InputTokens = respjson.NewField("2500")

	acc2 := SumUsage(acc, u2)
	if !acc2.JSON.InputTokens.Valid() || !acc2.JSON.OutputTokens.Valid() || !acc2.JSON.TotalTokens.Valid() {
		t.Fatalf("SumUsage(acc, u2) perdeu flags JSON.*.Valid")
	}
	if acc2.InputTokens != 3700 || acc2.OutputTokens != 300 || acc2.TotalTokens != 1500 {
		t.Fatalf("SumUsage(acc, u2) = %+v", acc2)
	}

	peak := MaxContextPeak(0, u1)
	peak = MaxContextPeak(peak, u2)
	if peak != 2500 {
		t.Fatalf("ContextPeak = %d, want 2500", peak)
	}
}

func TestNewResponsesLLMCallerNoToolsAndContextCancel(t *testing.T) {
	var seenPath string
	var seenBody map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath = r.URL.Path
		if err := json.NewDecoder(r.Body).Decode(&seenBody); err != nil {
			t.Errorf("decode request: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id": "resp_1",
			"object": "response",
			"status": "completed",
			"model": "test-model",
			"output": [
				{
					"id": "msg_1",
					"type": "message",
					"status": "completed",
					"role": "assistant",
					"content": [{"type": "output_text", "text": "<artifact path=\"review.md\">\nok\n</artifact>"}]
				}
			],
			"usage": {"input_tokens": 420, "output_tokens": 80, "total_tokens": 500}
		}`))
	}))
	defer srv.Close()

	client := openai.NewClient(
		option.WithBaseURL(srv.URL+"/v1"),
		option.WithAPIKey("test-key"),
	)
	caller := NewResponsesLLMCaller(client, "test-model")

	resp, err := caller(context.Background(), []StageMessage{
		{Role: "system", Content: "Layer 3"},
		{Role: "user", Content: "Layer 4"},
	})
	if err != nil {
		t.Fatalf("caller: %v", err)
	}
	if seenPath != "/v1/responses" {
		t.Errorf("path = %q, want /v1/responses", seenPath)
	}
	if tools, exists := seenBody["tools"]; exists && tools != nil {
		t.Errorf("tools deve estar ausente/nil em Stages LLM, recebeu %v", tools)
	}
	if !strings.Contains(resp.Text, "<artifact path=\"review.md\">") {
		t.Errorf("resp.Text = %q", resp.Text)
	}
	if !resp.Usage.JSON.InputTokens.Valid() || resp.Usage.InputTokens != 420 || resp.Usage.OutputTokens != 80 {
		t.Errorf("Usage = %+v (InputValid=%v)", resp.Usage, resp.Usage.JSON.InputTokens.Valid())
	}

	// Cancelamento de contexto antes da chamada falha imediatamente com context.Canceled.
	cancelCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := caller(cancelCtx, []StageMessage{{Role: "user", Content: "x"}}); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled ctx err = %v, want context.Canceled", err)
	}
}
