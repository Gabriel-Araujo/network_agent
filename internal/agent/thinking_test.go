package agent

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Gabriel-Araujo/network_agent/internal/history"
	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
	"github.com/openai/openai-go/v3/responses"
)

// TestStreamResponseSeparatesConsecutiveReasoningItems garante que dois itens
// `reasoning` consecutivos na mesma resposta SSE viram sessões distintas (com
// IDs próprios e deltas ao vivo em ordem), nunca concatenadas em uma só.
func TestStreamResponseSeparatesConsecutiveReasoningItems(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		events := []string{
			`{"type":"response.output_item.added","output_index":0,"item":{"id":"rs_1","type":"reasoning","summary":[],"content":[]}}`,
			`{"type":"response.reasoning_text.delta","item_id":"rs_1","output_index":0,"content_index":0,"delta":"Passo 1 "}`,
			`{"type":"response.reasoning_text.delta","item_id":"rs_1","output_index":0,"content_index":0,"delta":"analisado."}`,
			`{"type":"response.output_item.done","output_index":0,"item":{"id":"rs_1","type":"reasoning","summary":[],"content":[{"type":"reasoning_text","text":"Passo 1 analisado."}]}}`,
			`{"type":"response.output_item.added","output_index":1,"item":{"id":"rs_2","type":"reasoning","summary":[],"content":[]}}`,
			`{"type":"response.reasoning_text.delta","item_id":"rs_2","output_index":1,"content_index":0,"delta":"Passo 2 verificado."}`,
			`{"type":"response.output_item.done","output_index":1,"item":{"id":"rs_2","type":"reasoning","summary":[],"content":[{"type":"reasoning_text","text":"Passo 2 verificado."}]}}`,
			`{"type":"response.output_text.delta","item_id":"msg_1","output_index":2,"content_index":0,"delta":"Resposta final."}`,
			`{"type":"response.completed","response":{"id":"resp_1","object":"response","created_at":0,"status":"completed","model":"modelo","output":[{"id":"rs_1","type":"reasoning","summary":[],"content":[{"type":"reasoning_text","text":"Passo 1 analisado."}]},{"id":"rs_2","type":"reasoning","summary":[],"content":[{"type":"reasoning_text","text":"Passo 2 verificado."}]},{"type":"message","id":"msg_1","role":"assistant","status":"completed","content":[{"type":"output_text","text":"Resposta final.","annotations":[]}]}],"parallel_tool_calls":false,"tool_choice":"auto","tools":[]}}`,
		}
		for _, ev := range events {
			fmt.Fprintf(w, "data: %s\n\n", ev)
		}
	}))
	defer server.Close()

	client := openai.NewClient(option.WithBaseURL(server.URL), option.WithAPIKey("teste"))
	var live []ThinkingEvent
	res, err := StreamResponse(t.Context(), client, responses.ResponseNewParams{Model: "modelo"}, "01-intent", func(ev ThinkingEvent) {
		live = append(live, ev)
	})
	if err != nil {
		t.Fatalf("StreamResponse falhou: %v", err)
	}
	if res.Text != "Resposta final." {
		t.Fatalf("Text = %q, esperava %q", res.Text, "Resposta final.")
	}
	if len(res.Thinking) != 2 {
		t.Fatalf("esperava 2 sessões separadas, vieram %d: %+v", len(res.Thinking), res.Thinking)
	}
	if res.Thinking[0].ID == "" || res.Thinking[1].ID == "" || res.Thinking[0].ID == res.Thinking[1].ID {
		t.Errorf("IDs inválidos ou colidindo: %q vs %q", res.Thinking[0].ID, res.Thinking[1].ID)
	}
	if res.Thinking[0].Label != "01-intent" || res.Thinking[1].Label != "01-intent" {
		t.Errorf("labels inesperados: %+v", res.Thinking)
	}
	if res.Thinking[0].Content != "Passo 1 analisado." || res.Thinking[1].Content != "Passo 2 verificado." {
		t.Errorf("conteúdos inesperados: %+v", res.Thinking)
	}

	// Os eventos ao vivo devem usar os mesmos SessionIDs e fechar ambas as sessões.
	doneCount := 0
	for _, ev := range live {
		if ev.Done {
			doneCount++
		}
	}
	if doneCount != 2 {
		t.Errorf("esperava 2 eventos Done ao vivo, vieram %d (%+v)", doneCount, live)
	}
}

// TestStreamResponseReasoningSummaryFallback verifica provedores que emitem
// `reasoning_summary_text` em vez de `reasoning_text`.
func TestStreamResponseReasoningSummaryFallback(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		events := []string{
			`{"type":"response.reasoning_summary_text.delta","item_id":"rs_sum","output_index":0,"summary_index":0,"delta":"Resumo do raciocínio."}`,
			`{"type":"response.output_item.done","output_index":0,"item":{"id":"rs_sum","type":"reasoning","summary":[{"type":"summary_text","text":"Resumo do raciocínio."}]}}`,
			`{"type":"response.completed","response":{"id":"resp_sum","object":"response","created_at":0,"status":"completed","model":"modelo","output":[{"id":"rs_sum","type":"reasoning","summary":[{"type":"summary_text","text":"Resumo do raciocínio."}]},{"type":"message","id":"msg_1","role":"assistant","status":"completed","content":[{"type":"output_text","text":"Ok","annotations":[]}]}],"parallel_tool_calls":false,"tool_choice":"auto","tools":[]}}`,
		}
		for _, ev := range events {
			fmt.Fprintf(w, "data: %s\n\n", ev)
		}
	}))
	defer server.Close()

	client := openai.NewClient(option.WithBaseURL(server.URL), option.WithAPIKey("teste"))
	res, err := StreamResponse(t.Context(), client, responses.ResponseNewParams{Model: "modelo"}, "", nil)
	if err != nil {
		t.Fatalf("StreamResponse falhou: %v", err)
	}
	if len(res.Thinking) != 1 || res.Thinking[0].Content != "Resumo do raciocínio." {
		t.Fatalf("Thinking = %+v, esperava 1 sessão com o resumo", res.Thinking)
	}
}

// TestStreamResponseSignalsStartAndStopImmediately verifica que o evento
// `Done: true` é emitido assim que uma sessão de thinking para — seja por
// `reasoning_text.done`, pelo início de uma nova sessão de reasoning ou pelo
// início do texto de resposta (`output_text.delta`), sem depender de
// `output_item.done` nem do fim do stream.
func TestStreamResponseSignalsStartAndStopImmediately(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		events := []string{
			// Sessão 1: fecha via reasoning_text.done (sem output_item.done).
			`{"type":"response.reasoning_text.delta","item_id":"rs_1","output_index":0,"content_index":0,"delta":"Passo 1"}`,
			`{"type":"response.reasoning_text.done","item_id":"rs_1","output_index":0,"content_index":0,"text":"Passo 1"}`,
			// Sessão 2: sem .done próprio — deve fechar assim que a sessão 3 começar.
			`{"type":"response.reasoning_text.delta","item_id":"rs_2","output_index":1,"content_index":0,"delta":"Passo 2"}`,
			// Sessão 3: sem .done próprio — deve fechar assim que o texto da resposta começar.
			`{"type":"response.reasoning_text.delta","item_id":"rs_3","output_index":2,"content_index":0,"delta":"Passo 3"}`,
			`{"type":"response.output_text.delta","item_id":"msg_1","output_index":3,"content_index":0,"delta":"Texto final."}`,
			`{"type":"response.completed","response":{"id":"resp_stop","object":"response","created_at":0,"status":"completed","model":"modelo","output":[{"type":"message","id":"msg_1","role":"assistant","status":"completed","content":[{"type":"output_text","text":"Texto final.","annotations":[]}]}],"parallel_tool_calls":false,"tool_choice":"auto","tools":[]}}`,
		}
		for _, ev := range events {
			fmt.Fprintf(w, "data: %s\n\n", ev)
		}
	}))
	defer server.Close()

	client := openai.NewClient(option.WithBaseURL(server.URL), option.WithAPIKey("teste"))
	var live []ThinkingEvent
	res, err := StreamResponse(t.Context(), client, responses.ResponseNewParams{Model: "modelo"}, "", func(ev ThinkingEvent) {
		live = append(live, ev)
	})
	if err != nil {
		t.Fatalf("StreamResponse falhou: %v", err)
	}
	if len(res.Thinking) != 3 {
		t.Fatalf("esperava 3 sessões, vieram %d: %+v", len(res.Thinking), res.Thinking)
	}

	// Ordem esperada: [s1 delta, s1 done, s2 delta, s2 done, s3 delta, s3 done].
	if len(live) != 6 {
		t.Fatalf("esperava 6 eventos ao vivo (3 deltas + 3 dones em ordem), vieram %d: %+v", len(live), live)
	}
	for i := 0; i < 3; i++ {
		wantID := res.Thinking[i].ID
		startEv := live[i*2]
		stopEv := live[i*2+1]
		if startEv.SessionID != wantID || startEv.Done || startEv.Delta == "" {
			t.Errorf("evento de início #%d inesperado: %+v (wantID=%s)", i, startEv, wantID)
		}
		if stopEv.SessionID != wantID || !stopEv.Done {
			t.Errorf("evento de parada #%d inesperado: %+v (wantID=%s)", i, stopEv, wantID)
		}
	}
}

// TestStreamResponseInlineThinkBlocksFallback verifica a extração de múltiplos
// blocos <think>...</think> fora de code fences, preservando <think> literais
// dentro de blocos de código Markdown.
func TestStreamResponseInlineThinkBlocksFallback(t *testing.T) {
	rawText := "<think>Primeiro bloco inline</think>\n<think>Segundo bloco inline</think>\nResposta final.\n\n```xml\n<think>literal em codigo</think>\n```"
	clean, blocks := ExtractInlineThinkBlocks(rawText)
	if len(blocks) != 2 {
		t.Fatalf("esperava 2 blocos <think>, vieram %d: %q", len(blocks), blocks)
	}
	if blocks[0] != "Primeiro bloco inline" || blocks[1] != "Segundo bloco inline" {
		t.Errorf("blocos inesperados: %q", blocks)
	}
	if strings.Contains(clean, "Primeiro bloco inline") || strings.Contains(clean, "Segundo bloco inline") {
		t.Errorf("texto limpo ainda contém conteúdo de <think>: %q", clean)
	}
	if !strings.Contains(clean, "<think>literal em codigo</think>") {
		t.Errorf("texto dentro de code fence foi alterado indevidamente: %q", clean)
	}
}

// TestChatTurnAccumulatesThinkingAcrossToolRoundsAndNeverResendsIt prova duas
// invariantes:
//  1. Cada ida ao provedor dentro de um turno com tool call produz sessões de
//     thinking próprias (nunca mescladas).
//  2. No turno seguinte, mesmo com Thinking presente no histórico, o input
//     enviado ao provedor não contém nenhum texto de thinking.
func TestChatTurnAccumulatesThinkingAcrossToolRoundsAndNeverResendsIt(t *testing.T) {
	var requests []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("corpo ilegível: %v", err)
		}
		requests = append(requests, body)

		switch len(requests) {
		case 1:
			writeMockResponse(w, body, `{"id":"resp_1","object":"response","created_at":0,"status":"completed","model":"modelo",
				"output":[
					{"id":"rs_a","type":"reasoning","summary":[],"content":[{"type":"reasoning_text","text":"SEGREDO_ROUND_1"}]},
					{"type":"function_call","id":"fc_1","call_id":"call_1","name":"tool_inexistente","arguments":"{}","status":"completed"}
				],
				"parallel_tool_calls":false,"tool_choice":"auto","tools":[]}`)
		case 2:
			writeMockResponse(w, body, `{"id":"resp_2","object":"response","created_at":0,"status":"completed","model":"modelo",
				"output":[
					{"id":"rs_b","type":"reasoning","summary":[],"content":[{"type":"reasoning_text","text":"SEGREDO_ROUND_2"}]},
					{"type":"message","id":"msg_1","role":"assistant","status":"completed","content":[{"type":"output_text","text":"Resposta limpa.","annotations":[]}]}
				],
				"parallel_tool_calls":false,"tool_choice":"auto","tools":[]}`)
		default:
			writeMockResponse(w, body, `{"id":"resp_3","object":"response","created_at":0,"status":"completed","model":"modelo",
				"output":[
					{"type":"message","id":"msg_2","role":"assistant","status":"completed","content":[{"type":"output_text","text":"Segundo turno.","annotations":[]}]}
				],
				"parallel_tool_calls":false,"tool_choice":"auto","tools":[]}`)
		}
	}))
	defer server.Close()

	var live []ThinkingEvent
	a := (&Agent{
		Client:       openai.NewClient(option.WithBaseURL(server.URL), option.WithAPIKey("teste")),
		ModelName:    "modelo",
		systemPrompt: "PROMPT",
	}).WithThinkingFunc(func(ev ThinkingEvent) {
		live = append(live, ev)
	})

	res1, err := a.ChatTurn(t.Context(), nil, "primeiro pedido")
	if err != nil {
		t.Fatalf("ChatTurn 1 falhou: %v", err)
	}
	if res1.Text != "Resposta limpa." {
		t.Fatalf("Text = %q, esperava %q", res1.Text, "Resposta limpa.")
	}
	if len(res1.Thinking) != 2 {
		t.Fatalf("esperava 2 sessões de thinking nos dois rounds, vieram %d: %+v", len(res1.Thinking), res1.Thinking)
	}
	if res1.Thinking[0].Content != "SEGREDO_ROUND_1" || res1.Thinking[1].Content != "SEGREDO_ROUND_2" {
		t.Errorf("conteúdos de thinking inesperados: %+v", res1.Thinking)
	}
	if len(live) < 2 {
		t.Errorf("esperava eventos ao vivo para as duas sessões, vieram %d", len(live))
	}

	// Na segunda ida do mesmo turno (após a tool call), o reasoning do round 1
	// NÃO pode ter sido reenviado ao modelo.
	req2JSON, _ := json.Marshal(requests[1])
	if strings.Contains(string(req2JSON), "SEGREDO_ROUND_1") {
		t.Errorf("reasoning do round 1 vazou no reenvio da tool call: %s", req2JSON)
	}

	// No turno seguinte, mesmo passando um histórico com Thinking preenchido,
	// nenhum conteúdo de thinking pode entrar na requisição ao provedor.
	transcript := []history.Message{
		{Role: history.RoleUser, Content: "primeiro pedido", Status: history.StatusDone},
		{Role: history.RoleAgent, Content: res1.Text, Status: history.StatusDone, Thinking: res1.Thinking},
	}
	if _, err := a.ChatTurn(t.Context(), transcript, "segundo pedido"); err != nil {
		t.Fatalf("ChatTurn 2 falhou: %v", err)
	}
	req3JSON, _ := json.Marshal(requests[2])
	if strings.Contains(string(req3JSON), "SEGREDO_ROUND_1") || strings.Contains(string(req3JSON), "SEGREDO_ROUND_2") {
		t.Errorf("thinking do histórico vazou para o provedor no turno seguinte: %s", req3JSON)
	}
}
