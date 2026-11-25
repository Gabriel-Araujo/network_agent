package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Gabriel-Araujo/network_agent/internal/agent/rag"
	"github.com/Gabriel-Araujo/network_agent/internal/agents"
	"github.com/Gabriel-Araujo/network_agent/internal/config"
	"github.com/Gabriel-Araujo/network_agent/internal/frr/validate"
	"github.com/Gabriel-Araujo/network_agent/internal/history"
	"github.com/Gabriel-Araujo/network_agent/internal/turn"
	"github.com/Gabriel-Araujo/network_agent/internal/types"
	"github.com/openai/openai-go/v3/packages/respjson"
	"github.com/openai/openai-go/v3/responses"
)

type uiCannedResp struct {
	text         string
	inputTokens  int64
	outputTokens int64
}

// uiBuilderFakeProvider simula um provedor OpenAI-compatible + /api/v1/models
// para provar a integração do Pipeline do Builder no cmd/ui sem rede externa.
type uiBuilderFakeProvider struct {
	mu           sync.Mutex
	windowBody   string
	responses    []uiCannedResp
	responseIdx  int
	routeByInput func(reqBody string) string
}

func (f *uiBuilderFakeProvider) handler(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		if r.URL.Path == "/api/v1/models" && f.windowBody != "" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, f.windowBody)
			return
		}
		http.NotFound(w, r)
		return
	}

	raw, _ := io.ReadAll(r.Body)
	body := string(raw)

	if strings.HasPrefix(r.URL.Path, "/api/v1/models") {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{}`)
		return
	}

	if strings.HasSuffix(r.URL.Path, "/chat/completions") {
		content := `{"subagent":"teacher"}`
		switch {
		case strings.Contains(body, `"subagent"`):
			if f.routeByInput != nil {
				content = f.routeByInput(body)
			}
		case strings.Contains(body, `"protocol"`):
			if strings.Contains(strings.ToLower(body), "bgp") {
				content = `{"protocol":"bgp","daemon":"bgpd","chunk_type":"command_reference"}`
			} else {
				content = `{"protocol":"","daemon":"","chunk_type":""}`
			}
		case strings.Contains(body, `"plan_action"`):
			content = `{"plan_action":"approve"}`
		case strings.Contains(body, `"intent_action"`):
			content = `{"intent_action":"answer"}`
		case strings.Contains(body, `"tech"`):
			content = `{"tech":"bgp"}`
		}
		resp := map[string]any{
			"id": "chatcmpl_1", "object": "chat.completion", "created": 0, "model": "modelo-de-mentira",
			"choices": []any{map[string]any{
				"index": 0, "finish_reason": "stop",
				"message": map[string]any{"role": "assistant", "content": content},
			}},
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
		return
	}

	// /responses: separa reescrita de queries do rag-retriever (turnos single-turn)
	// das respostas enfileiradas para estágios do Builder e Subagentes.
	var canned uiCannedResp
	if strings.Contains(body, "RAG Query Rewriting") {
		canned = uiCannedResp{text: `["asn"]`, inputTokens: 10, outputTokens: 5}
	} else {
		f.mu.Lock()
		if f.responseIdx < len(f.responses) {
			canned = f.responses[f.responseIdx]
			f.responseIdx++
		} else {
			canned = uiCannedResp{text: "ok", inputTokens: 100, outputTokens: 10}
		}
		f.mu.Unlock()
	}

	resp := map[string]any{
		"id": "resp_1", "object": "response", "created_at": 0,
		"status": "completed", "model": "modelo-de-mentira",
		"output": []any{map[string]any{
			"type": "message", "id": "msg_1", "role": "assistant", "status": "completed",
			"content": []any{map[string]any{"type": "output_text", "text": canned.text, "annotations": []any{}}},
		}},
		"parallel_tool_calls": false, "tool_choice": "auto", "tools": []any{},
		"usage": map[string]any{
			"input_tokens":  canned.inputTokens,
			"output_tokens": canned.outputTokens,
			"total_tokens":  canned.inputTokens + canned.outputTokens,
		},
	}
	var reqMeta struct {
		Stream bool `json:"stream"`
	}
	_ = json.Unmarshal([]byte(body), &reqMeta)
	if reqMeta.Stream {
		respBytes, _ := json.Marshal(resp)
		deltaBytes, _ := json.Marshal(map[string]any{
			"type":  "response.output_text.delta",
			"delta": canned.text,
		})
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprintf(w, "event: response.output_text.delta\ndata: %s\n\n", deltaBytes)
		_, _ = fmt.Fprintf(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":%s}\n\n", respBytes)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func novoAppBuilderOffline(t *testing.T, prov *uiBuilderFakeProvider, workspace string) (*App, *eventCollector) {
	t.Helper()
	t.Cleanup(config.SetDir(t.TempDir()))
	// Garante que nenhuma consulta RAG real tente abrir Postgres em turnos
	// single-turn (teacher/modifier/illustrator): falha instantânea no parse do DSN.
	t.Setenv("DATABASE_URL", "://offline-test")

	// Garante que o caminho de produção (turn.Run com WithConversationID e
	// WithStatusFunc) seja exercitado.
	prevRunTurn := runTurn
	runTurn = nil
	t.Cleanup(func() { runTurn = prevRunTurn })

	stubRet := func(_ context.Context, _ []rag.QuerySuggestion, _ rag.Filters) ([]rag.Chunk, error) {
		return []rag.Chunk{{
			ChunkID:     "chunk-ui-1",
			ChunkType:   "command_reference",
			Daemon:      "bgpd",
			Protocol:    "bgp",
			SectionPath: "BGP > Neighbors",
			Content:     "neighbor PEER remote-as ASN",
			SourceURL:   "bgp.rst",
		}}, nil
	}
	stubVal := func(_ context.Context, _ string, _ validate.Options) (*validate.Report, error) {
		return &validate.Report{Mode: validate.ModeDaemon, Findings: nil}, nil
	}
	t.Cleanup(turn.SetBuilderHooks(stubRet, stubVal))

	srv := httptest.NewServer(http.HandlerFunc(prov.handler))
	t.Cleanup(srv.Close)

	a := &App{}
	a.ctx = context.Background()
	a.store = history.NewFileStore(t.TempDir())
	events := &eventCollector{}
	a.emit = events.emit

	a.reconnect(types.Config{
		Workspace: workspace,
		Providers: []types.Provider{{
			Name:   "Provedor de mentira",
			Url:    srv.URL,
			ApiKey: "teste",
			Models: []types.Model{{Id: "modelo-de-mentira", Name: "Modelo", ContextSize: 128000}},
		}},
	})
	esperaConectar(t, a)
	return a, events
}

const (
	uiCannedIntentComplete = `<artifact path="brief.json">
{
  "objective": "Configure eBGP on r1",
  "devices": [
    {"label": "r1", "role": "edge", "platform": "FRR", "managed": true, "daemons": ["zebra", "bgpd"]},
    {"label": "isp1", "role": "upstream", "platform": "peer", "managed": false, "daemons": []}
  ],
  "sessions": [
    {"from": "r1", "to": "isp1", "type": "eBGP", "local_as": 65001, "remote_as": 65002}
  ],
  "known_facts": ["r1 router-id 10.0.0.1", "peer 198.51.100.2"],
  "assumptions": []
}
</artifact>
<artifact path="questions.md"></artifact>`

	uiCannedIntentIncomplete = `<artifact path="brief.json">
{
  "objective": "Configure eBGP on r1",
  "devices": [{"label": "r1", "role": "edge", "platform": "FRR", "managed": true, "daemons": ["zebra", "bgpd"]}],
  "sessions": [],
  "known_facts": [],
  "assumptions": []
}
</artifact>
<artifact path="questions.md">
1. Qual o ASN e IP do vizinho?
   why: Dados obrigatórios.
</artifact>`

	uiCannedPlan = `<artifact path="plan.md">
# Plano BGP r1

## Files touched
- ` + "`frr.conf`" + ` — configuração integrada FRR do roteador r1.

## Daemons
- zebra
- bgpd

## Blocks
- Integrated header for r1
- BGP process for r1 AS 65001 with router-id 10.0.0.1 peering with isp1 at 198.51.100.2 AS 65002

## Security posture
- Explicit eBGP peer activation.

## Performance posture
- Default timers.

## Rollback
- Restore backup and reload.

## Version notes
- Conservative syntax.
</artifact>
<artifact path="example.md">
ebgp-peer.md
why: Single eBGP peer example.
</artifact>`

	uiCannedRender = `<artifact path="frr.conf">
frr defaults traditional
hostname r1
service integrated-vtysh-config
!
route-map RM-IN permit 10
exit
!
route-map RM-OUT permit 10
exit
!
router bgp 65001
 bgp router-id 10.0.0.1
 neighbor 198.51.100.2 remote-as 65002
 !
 address-family ipv4 unicast
  neighbor 198.51.100.2 route-map RM-IN in
  neighbor 198.51.100.2 route-map RM-OUT out
 exit-address-family
exit
!
end
</artifact>`

	uiCannedReview = `<artifact path="review.md">
## Checklist
- PASS: Integrated header and eBGP policies present.

## Operator Commands
- Test: frr-reload.py --test /etc/frr/frr.conf
- Apply: frr-reload.py --reload /etc/frr/frr.conf
- Verify: show bgp summary

ASSUMPTIONS:
- Sessao eBGP pronta.

RISKS:
- None.
</artifact>
<artifact path="README.md">
# FRR Configuration Guide — r1

## Files
- ` + "`frr.conf`" + ` -> ` + "`/etc/frr/frr.conf`" + ` on ` + "`r1`" + `

## Apply
` + "```bash" + `
frr-reload.py --test /etc/frr/frr.conf
frr-reload.py --reload /etc/frr/frr.conf
vtysh -c "show bgp summary"
` + "```" + `
</artifact>`
)

// TestUIBuilderConversationIsolationUsageAndStatus prova na ponta do App (UI):
//  1. Conversa A inicia Run do Builder e pausa no Checkpoint 03-plan;
//  2. Conversa B conversa normalmente com teacher, modifier e illustrator sem
//     ser interceptada pela Run pausada de A;
//  3. Conversa A aprova, grava frr.conf no Workspace, emite eventos agent:status
//     por etapa e persiste TokenUsage com Input/Output/Total somados e
//     ContextUsed igual ao pico (ContextPeak), não à soma entre estágios.
func TestUIBuilderConversationIsolationUsageAndStatus(t *testing.T) {
	workspace := t.TempDir()
	prov := &uiBuilderFakeProvider{
		windowBody: windowBodyLMStudio,
		routeByInput: func(body string) string {
			switch {
			case strings.Contains(body, "Crie BGP r1"):
				return `{"subagent":"builder"}`
			case strings.Contains(body, "O que é ASN"):
				return `{"subagent":"teacher"}`
			case strings.Contains(body, "Modifique"):
				return `{"subagent":"modifier"}`
			case strings.Contains(body, "Desenhe"):
				return `{"subagent":"illustrator"}`
			default:
				return `{"subagent":"teacher"}`
			}
		},
		responses: []uiCannedResp{
			// Turno 1 (Conv A -> Builder 01-intent + 03-plan): soma in=1500, out=140, pico=1100
			{text: uiCannedIntentComplete, inputTokens: 400, outputTokens: 40},
			{text: uiCannedPlan, inputTokens: 1100, outputTokens: 100},
			// Turno 2 (Conv B -> teacher)
			{text: "ASN identifica um sistema autônomo.", inputTokens: 250, outputTokens: 30},
			// Turno 3 (Conv B -> modifier)
			{text: "Ajuste o timer hold para 90s.", inputTokens: 280, outputTokens: 35},
			// Turno 4 (Conv B -> illustrator)
			{text: "Topologia r1 conectado a isp1.", inputTokens: 260, outputTokens: 25},
			// Turno 5 (Conv A -> "aprovar" -> Builder 04-render + 06-review): soma in=2700, out=180, pico=1800
			{text: uiCannedRender, inputTokens: 1800, outputTokens: 120},
			{text: uiCannedReview, inputTokens: 900, outputTokens: 60},
		},
	}

	app, events := novoAppBuilderOffline(t, prov, workspace)

	convA, err := app.CreateConversation("Builder BGP")
	if err != nil {
		t.Fatalf("CreateConversation A: %v", err)
	}
	convB, err := app.CreateConversation("Outras perguntas")
	if err != nil {
		t.Fatalf("CreateConversation B: %v", err)
	}

	// Turno 1: Conv A entra no Pipeline do Builder e pausa no Checkpoint 03-plan.
	resA1, err := app.AskAgent(convA.ID, "Crie BGP r1 AS 65001 peer 198.51.100.2 AS 65002")
	if err != nil {
		t.Fatalf("AskAgent A1: %v", err)
	}
	msgA1 := resA1.Messages[len(resA1.Messages)-1]
	if msgA1.Subagent != "builder" {
		t.Fatalf("A1 Subagent = %q (status=%q err=%+v), want builder", msgA1.Subagent, msgA1.Status, msgA1.Error)
	}
	if !strings.Contains(msgA1.Content, "Plano BGP r1") {
		t.Errorf("A1 Content = %q, want plan.md", msgA1.Content)
	}
	if msgA1.Usage == nil {
		t.Fatal("A1 Usage = nil, want persisted TokenUsage")
	}
	if msgA1.Usage.Input != 1500 || msgA1.Usage.Output != 140 || msgA1.Usage.Total != 1640 {
		t.Errorf("A1 Usage totals = %+v, want Input=1500 Output=140 Total=1640", msgA1.Usage)
	}
	if msgA1.Usage.ContextUsed != 1100 {
		t.Errorf("A1 Usage.ContextUsed = %d, want 1100 (ContextPeak, not sum 1500)", msgA1.Usage.ContextUsed)
	}
	if msgA1.Usage.ContextTotal != 65024 || msgA1.Usage.ContextSource != "provider" {
		t.Errorf("A1 Usage window = %d/%q, want 65024/provider", msgA1.Usage.ContextTotal, msgA1.Usage.ContextSource)
	}

	// Turnos em Conv B enquanto Conv A está pausada: teacher, modifier e illustrator
	// devem responder normalmente, sem interferência da Run pausada de Conv A.
	for _, tc := range []struct {
		prompt   string
		subagent string
		wantText string
	}{
		{"O que é ASN?", "teacher", "sistema autônomo"},
		{"Modifique o timer do meu config", "modifier", "timer hold"},
		{"Desenhe a topologia simples", "illustrator", "Topologia r1"},
	} {
		resB, err := app.AskAgent(convB.ID, tc.prompt)
		if err != nil {
			t.Fatalf("AskAgent B (%s): %v", tc.subagent, err)
		}
		lastB := resB.Messages[len(resB.Messages)-1]
		if lastB.Subagent != tc.subagent {
			t.Errorf("Conv B (%s) Subagent = %q, want %q", tc.prompt, lastB.Subagent, tc.subagent)
		}
		if !strings.Contains(lastB.Content, tc.wantText) {
			t.Errorf("Conv B (%s) Content = %q, want %q", tc.prompt, lastB.Content, tc.wantText)
		}
	}

	// Run de Conv A deve continuar intacta e pausada em awaiting_approval.
	runStore, err := agents.OpenRunStore("builder")
	if err != nil {
		t.Fatalf("OpenRunStore: %v", err)
	}
	stMid, err := runStore.LoadState()
	if err != nil {
		t.Fatalf("LoadState mid: %v", err)
	}
	if stMid.ConversationID != convA.ID || stMid.Status != agents.RunStatusAwaitingApproval {
		t.Fatalf("Run mid = %+v, want awaiting_approval owned by %s", stMid, convA.ID)
	}

	// Turno 5: Conv A aprova e conclui o Pipeline + grava frr.conf no Workspace.
	resA2, err := app.AskAgent(convA.ID, "aprovar")
	if err != nil {
		t.Fatalf("AskAgent A2 (aprovar): %v", err)
	}
	msgA2 := resA2.Messages[len(resA2.Messages)-1]
	if msgA2.Subagent != "builder" {
		t.Fatalf("A2 Subagent = %q, want builder", msgA2.Subagent)
	}
	if !strings.Contains(msgA2.Content, "frr.conf") || !strings.Contains(msgA2.Content, "Sessao eBGP pronta") {
		t.Errorf("A2 Content = %q, want frr.conf delivery + review.md", msgA2.Content)
	}
	if msgA2.Usage == nil {
		t.Fatal("A2 Usage = nil")
	}
	if msgA2.Usage.Input != 2700 || msgA2.Usage.Output != 180 || msgA2.Usage.Total != 2880 {
		t.Errorf("A2 Usage totals = %+v, want Input=2700 Output=180 Total=2880", msgA2.Usage)
	}
	if msgA2.Usage.ContextUsed != 1800 {
		t.Errorf("A2 Usage.ContextUsed = %d, want 1800 (ContextPeak of 04-render)", msgA2.Usage.ContextUsed)
	}

	// Arquivo projetado no Workspace.
	written, err := os.ReadFile(filepath.Join(workspace, "frr.conf"))
	if err != nil {
		t.Fatalf("frr.conf missing in Workspace: %v", err)
	}
	if !strings.Contains(string(written), "router bgp 65001") {
		t.Errorf("Workspace frr.conf = %q, want router bgp 65001", string(written))
	}

	// Status por etapa do Builder emitido via agent:status.
	var labels []string
	for _, p := range events.payloads("agent:status") {
		labels = append(labels, p["label"])
	}
	for _, want := range []string{
		"Builder: analisando pedido (01-intent)",
		"Builder: buscando documentação FRR (02-evidence)",
		"Builder: elaborando plano (03-plan)",
		"Builder: gerando configuração FRR (04-render)",
		"Builder: validando configuração (05-validate)",
		"Builder: revisando entrega (06-review)",
	} {
		if !slices.Contains(labels, want) {
			t.Errorf("agent:status labels = %v, missing %q", labels, want)
		}
	}
}

// TestUIDeleteConversationClearsOwnedBuilderRunOnly prova que DeleteConversation
// limpa a Run tree do Builder se, e somente se, a Run ativa pertencer à
// Conversa apagada.
func TestUIDeleteConversationClearsOwnedBuilderRunOnly(t *testing.T) {
	prov := &uiBuilderFakeProvider{
		routeByInput: func(string) string { return `{"subagent":"builder"}` },
		responses: []uiCannedResp{
			{text: uiCannedIntentIncomplete, inputTokens: 300, outputTokens: 40},
		},
	}
	app, _ := novoAppBuilderOffline(t, prov, t.TempDir())

	convA, err := app.CreateConversation("Builder A")
	if err != nil {
		t.Fatalf("CreateConversation A: %v", err)
	}
	convB, err := app.CreateConversation("Outra B")
	if err != nil {
		t.Fatalf("CreateConversation B: %v", err)
	}

	if _, err := app.AskAgent(convA.ID, "Crie BGP r1"); err != nil {
		t.Fatalf("AskAgent A: %v", err)
	}

	runStore, err := agents.OpenRunStore("builder")
	if err != nil {
		t.Fatalf("OpenRunStore: %v", err)
	}
	st, err := runStore.LoadState()
	if err != nil || st.ConversationID != convA.ID {
		t.Fatalf("LoadState = %+v (err=%v), want owned by %s", st, err, convA.ID)
	}

	// Apagar Conv B não deve tocar na Run tree pertencente a Conv A.
	if err := app.DeleteConversation(convB.ID); err != nil {
		t.Fatalf("DeleteConversation B: %v", err)
	}
	stStill, err := runStore.LoadState()
	if err != nil || stStill.ConversationID != convA.ID {
		t.Fatalf("Run after deleting Conv B = %+v (err=%v), want still owned by %s", stStill, err, convA.ID)
	}

	// Apagar Conv A deve limpar a Run tree do Builder.
	if err := app.DeleteConversation(convA.ID); err != nil {
		t.Fatalf("DeleteConversation A: %v", err)
	}
	if _, err := runStore.LoadState(); !errors.Is(err, agents.ErrNoActiveRun) {
		t.Fatalf("LoadState after deleting Conv A err = %v, want ErrNoActiveRun", err)
	}
}

// TestProjectUsagePrefersContextPeakOverSum verifica a projeção de ContextUsed
// com e sem ContextPeak para turnos multi-estágio do Builder.
func TestProjectUsagePrefersContextPeakOverSum(t *testing.T) {
	var u responses.ResponseUsage
	u.InputTokens, u.OutputTokens, u.TotalTokens = 2500, 300, 2800
	u.JSON.InputTokens = respjson.NewField("2500")
	u.JSON.OutputTokens = respjson.NewField("300")
	u.JSON.TotalTokens = respjson.NewField("2800")

	win := contextWindow{Total: 65024, Source: "provider"}

	if got := projectUsage(u, win); got == nil || got.ContextUsed != 2500 {
		t.Fatalf("2-arg projectUsage = %+v, want ContextUsed=2500", got)
	}
	if got := projectUsage(u, win, 0); got == nil || got.ContextUsed != 2500 {
		t.Fatalf("zero-peak projectUsage = %+v, want ContextUsed=2500", got)
	}
	got := projectUsage(u, win, 1400)
	if got == nil || got.ContextUsed != 1400 || got.Input != 2500 || got.Output != 300 || got.Total != 2800 {
		t.Fatalf("peak projectUsage = %+v, want ContextUsed=1400 with summed totals", got)
	}

	if gotNil := projectUsage(responses.ResponseUsage{}, win, 1400); gotNil != nil {
		t.Errorf("empty usage with peak = %+v, want nil", gotNil)
	}
}

// TestUIBuilderStageFailureClassificationTelemetryAndRetry prova na ponta da UI:
//  1. Uma falha de formato em 04-render persiste StatusError com o diagnóstico do
//     Builder (nunca atribuindo ao provedor), preserva Subagent="builder" e Usage;
//  2. run.json fica em RunStatusFailedStage (04-render);
//  3. Enviar "tente novamente" retoma a Run pelo Walker, conclui 04-render +
//     05-validate + 06-review e grava frr.conf + README.md no Workspace.
func TestUIBuilderStageFailureClassificationTelemetryAndRetry(t *testing.T) {
	workspace := t.TempDir()
	prov := &uiBuilderFakeProvider{
		windowBody: windowBodyLMStudio,
		routeByInput: func(body string) string {
			return `{"subagent":"builder"}`
		},
		responses: []uiCannedResp{
			// Turno 1: 01-intent + 03-plan -> pausa em awaiting_approval
			{text: uiCannedIntentComplete, inputTokens: 400, outputTokens: 40},
			{text: uiCannedPlan, inputTokens: 900, outputTokens: 90},
			// Turno 2 ("aprovar"): 3 tentativas inválidas em 04-render -> StageError(StageFailureFormat)
			{text: "sem envelope algum 1", inputTokens: 1200, outputTokens: 30},
			{text: "sem envelope algum 2", inputTokens: 1300, outputTokens: 35},
			{text: "sem envelope algum 3", inputTokens: 1400, outputTokens: 40},
			// Turno 3 ("tente novamente"): retoma 04-render + 06-review -> completed
			{text: uiCannedRender, inputTokens: 1500, outputTokens: 110},
			{text: uiCannedReview, inputTokens: 800, outputTokens: 60},
		},
	}

	app, _ := novoAppBuilderOffline(t, prov, workspace)
	conv, err := app.CreateConversation("Builder falha e retry")
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}

	// Turno 1: gera plano e pausa.
	if _, err := app.AskAgent(conv.ID, "Crie BGP r1 AS 65001 peer 198.51.100.2 AS 65002"); err != nil {
		t.Fatalf("AskAgent 1: %v", err)
	}

	// Turno 2: aprova, falha no 04-render por formato.
	resFail, err := app.AskAgent(conv.ID, "aprovar")
	if err != nil {
		t.Fatalf("AskAgent 2 (aprovar): %v", err)
	}
	failMsg := resFail.Messages[len(resFail.Messages)-1]
	if failMsg.Status != history.StatusError || failMsg.Error == nil {
		t.Fatalf("expected StatusError after 04-render failure, got %+v", failMsg)
	}
	if failMsg.Subagent != "builder" {
		t.Errorf("failMsg.Subagent = %q, want builder", failMsg.Subagent)
	}
	if !strings.HasPrefix(failMsg.Error.What, "O Builder não concluiu o estágio 04-render") {
		t.Errorf("failMsg.Error.What = %q, want Builder stage error (not provider)", failMsg.Error.What)
	}
	if !strings.Contains(failMsg.Error.Next, "tente novamente") || !strings.Contains(failMsg.Error.Next, "ajuste no plano") {
		t.Errorf("failMsg.Error.Next = %q, want retry + plan hint", failMsg.Error.Next)
	}
	if failMsg.Usage == nil {
		t.Fatal("failMsg.Usage = nil, want preserved partial usage from failed stage")
	}
	if failMsg.Usage.Input != 3900 || failMsg.Usage.Output != 105 || failMsg.Usage.Total != 4005 {
		t.Errorf("failMsg.Usage = %+v, want Input=3900 Output=105 Total=4005", *failMsg.Usage)
	}
	if failMsg.Usage.ContextUsed != 1400 {
		t.Errorf("failMsg.Usage.ContextUsed = %d, want peak 1400", failMsg.Usage.ContextUsed)
	}
	if failMsg.Tokens != 105 {
		t.Errorf("failMsg.Tokens = %d, want 105", failMsg.Tokens)
	}

	runStore, err := agents.OpenRunStore("builder")
	if err != nil {
		t.Fatalf("OpenRunStore: %v", err)
	}
	stFail, err := runStore.LoadState()
	if err != nil {
		t.Fatalf("LoadState failed: %v", err)
	}
	if stFail.Status != agents.RunStatusFailedStage || stFail.CurrentStage != agents.StageRender {
		t.Fatalf("RunState after failure = %+v, want failed_stage at 04-render", stFail)
	}

	// Turno 3: "tente novamente" retoma naturalmente no Walker e conclui.
	resOK, err := app.AskAgent(conv.ID, "tente novamente")
	if err != nil {
		t.Fatalf("AskAgent 3 (tente novamente): %v", err)
	}
	okMsg := resOK.Messages[len(resOK.Messages)-1]
	if okMsg.Status != history.StatusDone || okMsg.Subagent != "builder" {
		t.Fatalf("expected StatusDone builder after retry, got status=%q subagent=%q err=%+v", okMsg.Status, okMsg.Subagent, okMsg.Error)
	}
	if len(okMsg.Warnings) != 0 {
		t.Errorf("successful delivery must not emit Warnings, got %v", okMsg.Warnings)
	}
	if _, err := os.Stat(filepath.Join(workspace, "frr.conf")); err != nil {
		t.Errorf("frr.conf missing after retry: %v", err)
	}
	if _, err := os.Stat(filepath.Join(workspace, "README.md")); err != nil {
		t.Errorf("README.md missing after retry: %v", err)
	}
}
