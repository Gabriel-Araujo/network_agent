package turn

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	agentapi "github.com/Gabriel-Araujo/network_agent/internal/agent"
	"github.com/Gabriel-Araujo/network_agent/internal/agent/rag"
	"github.com/Gabriel-Araujo/network_agent/internal/config"
	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
)

// TestRunCollectsThinkingFromSingleTurnAndMermaidRecheck verifica que turn.Run
// coleta sessões de thinking da resposta principal e do re-ask do scanner de
// Mermaid em elementos separados (nunca mesclados) e dispara WithThinkingFunc
// em tempo real.
func TestRunCollectsThinkingFromSingleTurnAndMermaidRecheck(t *testing.T) {
	t.Cleanup(config.SetDir(t.TempDir()))
	stubRetrieval(t, []rag.Result{{Query: "q", Protocol: "bgp"}}, nil)

	var responseCalls int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/chat/completions":
			body, _ := io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "application/json")
			answer := `{"protocol":"bgp","daemon":"","chunk_type":"concept"}`
			if strings.Contains(string(body), `"subagent"`) {
				answer = `{"subagent":"illustrator"}`
			}
			fmt.Fprintf(w, `{"id":"c1","object":"chat.completion","created":0,"model":"test-model","choices":[{"index":0,"message":{"role":"assistant","content":%q},"finish_reason":"stop"}]}`, answer)
		case "/responses":
			responseCalls++
			var payload string
			if responseCalls == 1 {
				// Resposta com bloco Mermaid inválido (dispara recheckMermaid) + 2 sessões seguidas de thinking.
				badDiagram := "```mermaid\nflowchart TD\n    A[R1] --> B[R2]\n    linkStyle 0 stroke:#00ff00;\n```"
				badJSON, _ := json.Marshal(badDiagram)
				payload = `{"id":"resp_1","object":"response","created_at":0,"status":"completed","model":"test-model",
					"output":[
						{"id":"rs_1","type":"reasoning","summary":[],"content":[{"type":"reasoning_text","text":"Pensamento inicial 1"}]},
						{"id":"rs_2","type":"reasoning","summary":[],"content":[{"type":"reasoning_text","text":"Pensamento inicial 2"}]},
						{"type":"message","id":"msg_1","role":"assistant","status":"completed","content":[{"type":"output_text","text":` + string(badJSON) + `,"annotations":[]}]}
					],
					"parallel_tool_calls":false,"tool_choice":"auto","tools":[]}`
			} else {
				goodDiagram := "```mermaid\nflowchart TD\n    A[R1] --> B[R2]\n```"
				goodJSON, _ := json.Marshal(goodDiagram)
				payload = `{"id":"resp_2","object":"response","created_at":0,"status":"completed","model":"test-model",
					"output":[
						{"id":"rs_3","type":"reasoning","summary":[],"content":[{"type":"reasoning_text","text":"Corrigindo o linkStyle"}]},
						{"type":"message","id":"msg_2","role":"assistant","status":"completed","content":[{"type":"output_text","text":` + string(goodJSON) + `,"annotations":[]}]}
					],
					"parallel_tool_calls":false,"tool_choice":"auto","tools":[]}`
			}
			var compact bytes.Buffer
			_ = json.Compact(&compact, []byte(payload))
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":%s}\n\n", compact.String())
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	client := openai.NewClient(option.WithBaseURL(ts.URL), option.WithAPIKey("test-key"))
	ag := agentapi.Init(client, "", "", "test-model", 0, nil, "", t.TempDir())

	var live []ThinkingEvent
	out, _, err := Run(t.Context(), ag, nil, "desenhe um grafo BGP", State{}, WithThinkingFunc(func(ev ThinkingEvent) {
		live = append(live, ev)
	}))
	if err != nil {
		t.Fatalf("Run falhou: %v", err)
	}
	if !out.MermaidRetried {
		t.Fatalf("esperava MermaidRetried = true")
	}
	if len(out.Thinking) != 3 {
		t.Fatalf("esperava 3 sessões separadas (2 iniciais + 1 do re-ask), vieram %d: %+v", len(out.Thinking), out.Thinking)
	}
	wantContents := []string{"Pensamento inicial 1", "Pensamento inicial 2", "Corrigindo o linkStyle"}
	for i, want := range wantContents {
		if out.Thinking[i].Content != want {
			t.Errorf("Thinking[%d].Content = %q, esperava %q", i, out.Thinking[i].Content, want)
		}
	}
	if len(live) != 3 {
		t.Errorf("esperava 3 eventos ao vivo (fallback completed), vieram %d: %+v", len(live), live)
	}
}
