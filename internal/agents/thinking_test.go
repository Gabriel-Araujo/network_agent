package agents

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	agentapi "github.com/Gabriel-Araujo/network_agent/internal/agent"
	"github.com/Gabriel-Araujo/network_agent/internal/history"
	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
)

func TestNewResponsesLLMCallerWithThinkingPropagatesStageLabel(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		events := []string{
			`{"type":"response.output_item.added","output_index":0,"item":{"id":"rs_1","type":"reasoning","summary":[],"content":[]}}`,
			`{"type":"response.reasoning_text.delta","item_id":"rs_1","output_index":0,"content_index":0,"delta":"Planejando BGP"}`,
			`{"type":"response.output_item.done","output_index":0,"item":{"id":"rs_1","type":"reasoning","summary":[],"content":[{"type":"reasoning_text","text":"Planejando BGP"}]}}`,
			`{"type":"response.completed","response":{"id":"resp_1","object":"response","created_at":0,"status":"completed","model":"modelo","output":[{"id":"rs_1","type":"reasoning","summary":[],"content":[{"type":"reasoning_text","text":"Planejando BGP"}]},{"type":"message","id":"msg_1","role":"assistant","status":"completed","content":[{"type":"output_text","text":"ok","annotations":[]}]}],"parallel_tool_calls":false,"tool_choice":"auto","tools":[]}}`,
		}
		for _, ev := range events {
			fmt.Fprintf(w, "data: %s\n\n", ev)
		}
	}))
	defer server.Close()

	client := openai.NewClient(option.WithBaseURL(server.URL), option.WithAPIKey("teste"))
	var live []agentapi.ThinkingEvent
	caller := NewResponsesLLMCallerWithThinking(client, "modelo", func(ev agentapi.ThinkingEvent) {
		live = append(live, ev)
	})

	ctx := withStageLabel(t.Context(), StagePlan)
	resp, err := caller(ctx, []StageMessage{{Role: "user", Content: "crie plano"}})
	if err != nil {
		t.Fatalf("caller falhou: %v", err)
	}
	if resp.Text != "ok" {
		t.Fatalf("Text = %q, want ok", resp.Text)
	}
	if len(resp.Thinking) != 1 {
		t.Fatalf("Thinking len = %d, want 1", len(resp.Thinking))
	}
	if resp.Thinking[0].Label != StagePlan || resp.Thinking[0].Content != "Planejando BGP" {
		t.Errorf("Thinking[0] = %+v", resp.Thinking[0])
	}
	if len(live) == 0 || live[0].Label != StagePlan {
		t.Errorf("evento ao vivo sem stage label: %+v", live)
	}
}

func TestWalkerAccumulatesThinkingPerStageWithoutMerging(t *testing.T) {
	ag, run := setupRealBuilderEnv(t)

	llm := func(ctx context.Context, msgs []StageMessage) (StageLLMResponse, error) {
		stage := stageLabelFromContext(ctx)
		sys := msgs[0].Content
		switch {
		case strings.Contains(sys, "# Intent"):
			return StageLLMResponse{
				Text:  wrapArtifacts(map[string]string{"brief.json": testBriefComplete, "questions.md": ""}),
				Usage: makeUsage(1000, 200),
				Thinking: []history.ThinkingSession{
					{ID: "t-intent-1", Label: stage, Content: "Raciocínio 1 do intent"},
					{ID: "t-intent-2", Label: stage, Content: "Raciocínio 2 do intent"},
				},
			}, nil
		case strings.Contains(sys, "# Plan"):
			return StageLLMResponse{
				Text:  wrapArtifacts(map[string]string{"plan.md": testPlanClean, "example.md": testExampleValid}),
				Usage: makeUsage(2500, 400),
				Thinking: []history.ThinkingSession{
					// Sem ID/Label explícitos para provar que o Walker os preenche.
					{Content: "Raciocínio do plano"},
				},
			}, nil
		default:
			return StageLLMResponse{}, fmt.Errorf("prompt inesperado: %.80s", sys)
		}
	}

	w, err := NewWalker(WalkerConfig{
		Agent:           ag,
		Run:             run,
		LLM:             llm,
		Retriever:       fakeRetrieverOK(),
		DaemonValidator: fakeDaemonOK(),
	})
	if err != nil {
		t.Fatalf("NewWalker: %v", err)
	}

	res, err := w.Start(context.Background(), StartRequest{
		ConversationID: "conv-thinking",
		Tech:           "bgp",
		Request:        "Configurar eBGP no R1-EDGE",
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if len(res.Thinking) != 3 {
		t.Fatalf("esperava 3 sessões de thinking separadas (2 de 01-intent + 1 de 03-plan), vieram %d: %+v", len(res.Thinking), res.Thinking)
	}
	if res.Thinking[0].Label != StageIntent || res.Thinking[1].Label != StageIntent || res.Thinking[2].Label != StagePlan {
		t.Errorf("labels inesperados: %+v", res.Thinking)
	}
	if res.Thinking[2].ID == "" {
		t.Errorf("Walker não preencheu ID vazio em Thinking[2]")
	}
}
