package turn

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	agentapi "github.com/Gabriel-Araujo/network_agent/internal/agent"
	"github.com/Gabriel-Araujo/network_agent/internal/agent/rag"
	"github.com/Gabriel-Araujo/network_agent/internal/agents"
	"github.com/Gabriel-Araujo/network_agent/internal/config"
	"github.com/Gabriel-Araujo/network_agent/internal/frr/validate"
	"github.com/Gabriel-Araujo/network_agent/internal/history"
	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
	"github.com/openai/openai-go/v3/packages/respjson"
	"github.com/openai/openai-go/v3/responses"
)

type cannedStageResp struct {
	text         string
	inputTokens  int64
	outputTokens int64
}

// builderFakeLLM simula um provedor OpenAI-compatible para testes offline do
// Pipeline ICM do Builder em turn.Run, separando /chat/completions por lista
// classificada (subagent, filters, intent_action, plan_action, tech) e
// devolvendo envelopes <artifact> com telemetria por etapa em /responses.
type builderFakeLLM struct {
	mu                 sync.Mutex
	subagentReply      string
	filtersReply       string
	intentAction       string
	planAction         string
	failedStageAction  string
	failFailedStageCls bool
	techReply          string
	stageResponses     []cannedStageResp
	stageBodies        [][]byte
	chatBodies         [][]byte
	techReplies        []string
	responseCalls      int
	chatCalls          int
	routingCalls       int
	filterCalls        int
	resumeCalls        int
	techCalls          int
}

func (f *builderFakeLLM) start(t *testing.T) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()

		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")

		switch r.URL.Path {
		case "/chat/completions":
			f.chatCalls++
			f.chatBodies = append(f.chatBodies, body)
			var answer string
			switch {
			case bytes.Contains(body, []byte(`"failed_stage_action"`)):
				f.resumeCalls++
				if f.failFailedStageCls {
					http.Error(w, "classifier offline", http.StatusInternalServerError)
					return
				}
				answer = f.failedStageAction
			case bytes.Contains(body, []byte(`"intent_action"`)):
				f.resumeCalls++
				answer = f.intentAction
			case bytes.Contains(body, []byte(`"plan_action"`)):
				f.resumeCalls++
				answer = f.planAction
			case bytes.Contains(body, []byte(`"tech"`)) && !bytes.Contains(body, []byte(`"protocol"`)):
				idx := f.techCalls
				f.techCalls++
				if idx < len(f.techReplies) {
					answer = f.techReplies[idx]
				} else {
					answer = f.techReply
				}
			case bytes.Contains(body, []byte(`"protocol"`)):
				f.filterCalls++
				answer = f.filtersReply
			default:
				f.routingCalls++
				answer = f.subagentReply
			}
			io.WriteString(w, `{"id":"chat_1","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":`+
				strconv.Quote(answer)+`},"finish_reason":"stop"}]}`)

		case "/responses":
			f.stageBodies = append(f.stageBodies, body)
			idx := f.responseCalls
			f.responseCalls++
			resp := cannedStageResp{text: "ok", inputTokens: 100, outputTokens: 20}
			if idx < len(f.stageResponses) {
				resp = f.stageResponses[idx]
			} else if len(f.stageResponses) > 0 {
				resp = f.stageResponses[len(f.stageResponses)-1]
			}
			total := resp.inputTokens + resp.outputTokens
			respJSON := `{"id":"resp_` + strconv.Itoa(idx+1) + `","object":"response","created_at":0,"status":"completed","model":"test-model",` +
				`"output":[{"type":"message","id":"msg_1","role":"assistant","status":"completed","content":[{"type":"output_text","text":` +
				strconv.Quote(resp.text) + `,"annotations":[]}]}],` +
				`"usage":{"input_tokens":` + strconv.FormatInt(resp.inputTokens, 10) + `,"input_tokens_details":{"cached_tokens":0},` +
				`"output_tokens":` + strconv.FormatInt(resp.outputTokens, 10) + `,"output_tokens_details":{"reasoning_tokens":0},` +
				`"total_tokens":` + strconv.FormatInt(total, 10) + `},` +
				`"parallel_tool_calls":false,"tool_choice":"auto","tools":[]}`
			var reqMeta struct {
				Stream bool `json:"stream"`
			}
			_ = json.Unmarshal(body, &reqMeta)
			if reqMeta.Stream {
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":"+strconv.Quote(resp.text)+"}\n\n")
				io.WriteString(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":"+respJSON+"}\n\n")
			} else {
				io.WriteString(w, respJSON)
			}

		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.Close)
	return ts
}

func newBuilderTestAgent(t *testing.T, f *builderFakeLLM, workspace string) *agentapi.Agent {
	t.Helper()
	ts := f.start(t)
	client := openai.NewClient(option.WithBaseURL(ts.URL), option.WithAPIKey("test-key"))
	return agentapi.Init(client, "", "", "test-model", 0, nil, "", workspace)
}

func stubOfflineBuilderScripts(t *testing.T, daemonFn agents.DaemonValidatorFunc) {
	t.Helper()
	ret := func(_ context.Context, _ []rag.QuerySuggestion, _ rag.Filters) ([]rag.Chunk, error) {
		return []rag.Chunk{{
			ChunkID:     "chunk-1",
			ChunkType:   "command_reference",
			Daemon:      "bgpd",
			Protocol:    "bgp",
			SectionPath: "BGP > Neighbors",
			Content:     "neighbor PEER remote-as ASN",
			SourceURL:   "bgp.rst",
		}}, nil
	}
	if daemonFn == nil {
		daemonFn = func(_ context.Context, _ string, _ validate.Options) (*validate.Report, error) {
			return &validate.Report{Mode: validate.ModeDaemon, Findings: nil}, nil
		}
	}
	t.Cleanup(SetBuilderHooks(ret, daemonFn))
}

const (
	cannedIntentIncomplete = `<artifact path="brief.json">
{
  "objective": "Configure eBGP session on r1",
  "devices": [
    {"label": "r1", "role": "edge", "platform": "FRR", "managed": true, "daemons": ["zebra", "bgpd"]},
    {"label": "isp1", "role": "upstream", "platform": "peer", "managed": false, "daemons": []}
  ],
  "sessions": [
    {"from": "r1", "to": "isp1", "type": "eBGP"}
  ],
  "known_facts": ["local ASN 65001"],
  "assumptions": ["FRR version unknown"]
}
</artifact>
<artifact path="questions.md">
1. Qual o router-id de r1, o IP do vizinho isp1 e o ASN remoto?
   why: Necessário para definir o bloco BGP e a sessão eBGP sem inventar endereços.
</artifact>`

	cannedIntentComplete = `<artifact path="brief.json">
{
  "objective": "Configure eBGP session on r1 with isp1",
  "devices": [
    {"label": "r1", "role": "edge", "platform": "FRR", "managed": true, "daemons": ["zebra", "bgpd"]},
    {"label": "isp1", "role": "upstream", "platform": "peer", "managed": false, "daemons": []}
  ],
  "sessions": [
    {"from": "r1", "to": "isp1", "type": "eBGP"}
  ],
  "known_facts": ["local ASN 65001", "router-id 10.0.0.1", "peer 10.0.0.2 remote ASN 65002", "advertise 192.168.10.0/24"],
  "assumptions": ["FRR version unknown"]
}
</artifact>
<artifact path="questions.md"></artifact>`

	cannedPlanValid = `<artifact path="plan.md">
## Files touched
- ` + "`frr.conf`" + ` — configuração BGP do roteador r1.
- ` + "`daemons`" + ` — habilita zebra e bgpd no roteador r1.

## Daemons
- zebra
- bgpd

## Blocks
- Integrated header for r1
- Prefix list and route-map for 192.168.10.0/24
- BGP process for r1 in ASN 65001 with router-id 10.0.0.1 peering with isp1 at 10.0.0.2 in ASN 65002

## Security posture
- Explicit import and export policies applied to the eBGP neighbor.

## Performance posture
- Default timers with graceful policy updates.

## Rollback
- Restore previous frr.conf backup and run frr-reload.py --reload.

## Version notes
- FRR version unknown: conservative syntax only.
</artifact>
<artifact path="example.md">
ebgp-peer.md
why: Closest canonical shape for a single eBGP peer with explicit policy.
</artifact>`

	cannedPlanRevised = `<artifact path="plan.md">
## Files touched
- ` + "`frr.conf`" + ` — configuração BGP revisada do roteador r1.
- ` + "`daemons`" + ` — habilita zebra e bgpd no roteador r1.

## Daemons
- zebra
- bgpd

## Blocks
- Integrated header for r1
- Prefix list and route-map for 192.168.10.0/24 with max-prefix 500
- BGP process for r1 in ASN 65001 with router-id 10.0.0.1 peering with isp1 at 10.0.0.2 in ASN 65002

## Security posture
- Explicit import and export policies with maximum-prefix protection.

## Performance posture
- Default timers.

## Rollback
- Restore previous frr.conf backup and run frr-reload.py --reload.

## Version notes
- FRR version unknown: conservative syntax only.
</artifact>
<artifact path="example.md">
ebgp-peer.md
why: Revised eBGP peer shape with maximum-prefix limit.
</artifact>`

	cannedRenderWithDanglingRef = `<artifact path="frr.conf">
frr defaults traditional
hostname r1
service integrated-vtysh-config
!
router bgp 65001
 bgp router-id 10.0.0.1
 no bgp ebgp-requires-policy
 neighbor 10.0.0.2 remote-as 65002
 !
 address-family ipv4 unicast
  network 192.168.10.0/24
  neighbor 10.0.0.2 route-map MISSING-IN in
 exit-address-family
exit
!
end
</artifact>
<artifact path="daemons">
zebra=yes
bgpd=yes
</artifact>`

	cannedRenderValid = `<artifact path="frr.conf">
frr defaults traditional
hostname r1
service integrated-vtysh-config
!
ip prefix-list PL-OUT seq 10 permit 192.168.10.0/24
!
route-map RM-OUT permit 10
 match ip address prefix-list PL-OUT
exit
!
route-map RM-IN permit 10
exit
!
router bgp 65001
 bgp router-id 10.0.0.1
 neighbor 10.0.0.2 remote-as 65002
 !
 address-family ipv4 unicast
  network 192.168.10.0/24
  neighbor 10.0.0.2 route-map RM-IN in
  neighbor 10.0.0.2 route-map RM-OUT out
 exit-address-family
exit
!
end
</artifact>
<artifact path="daemons">
zebra=yes
bgpd=yes
</artifact>`

	cannedReviewValid = `<artifact path="review.md">
## Checklist
- PASS: Integrated header present and no literal secrets.

## Operator Commands
- Test: frr-reload.py --test /etc/frr/frr.conf
- Apply: frr-reload.py --reload /etc/frr/frr.conf
- Verify: show bgp summary

ASSUMPTIONS:
- FRR version unknown; conservative syntax applied.

RISKS:
- Sem riscos adicionais quando validado via Carga em daemon.
</artifact>
<artifact path="README.md">
# Guia de Uso — r1

## Arquivos
- ` + "`frr.conf`" + ` -> ` + "`/etc/frr/frr.conf`" + `
- ` + "`daemons`" + ` -> ` + "`/etc/frr/daemons`" + `

## Aplicação
` + "```bash" + `
frr-reload.py --test /etc/frr/frr.conf
frr-reload.py --reload /etc/frr/frr.conf
vtysh -c "show bgp summary"
` + "```" + `
</artifact>`
)

// TestBuilderMultiTurnLifecycleAndWorkspaceDelivery prova a jornada completa:
// pedido incompleto -> 01-intent (questions.md) -> resposta -> 02-evidence +
// 03-plan (plan.md) -> aprovação -> 04-render -> 05-validate -> 06-review ->
// gravação de frr.conf e daemons no Workspace, com ZERO chamadas ao retrieval()
// genérico de turn.Run, preservação de State e telemetria Usage/ContextPeak.
func TestBuilderMultiTurnLifecycleAndWorkspaceDelivery(t *testing.T) {
	t.Cleanup(config.SetDir(t.TempDir()))
	stubOfflineBuilderScripts(t, nil)

	workspace := t.TempDir()
	fake := &builderFakeLLM{
		subagentReply: `{"subagent":"builder"}`,
		filtersReply:  `{"protocol":"bgp","daemon":"bgpd","chunk_type":"command_reference"}`,
		intentAction:  `{"intent_action":"answer"}`,
		stageResponses: []cannedStageResp{
			{text: cannedIntentIncomplete, inputTokens: 800, outputTokens: 120},
			{text: cannedIntentComplete, inputTokens: 1100, outputTokens: 140},
			{text: cannedPlanValid, inputTokens: 2400, outputTokens: 300},
			{text: cannedRenderValid, inputTokens: 3200, outputTokens: 260},
			{text: cannedReviewValid, inputTokens: 1900, outputTokens: 180},
		},
	}
	base := newBuilderTestAgent(t, fake, workspace)
	if base.Workspace() != workspace {
		t.Fatalf("Agent.Workspace() = %q, want %q", base.Workspace(), workspace)
	}
	var nilAgent *agentapi.Agent
	if nilAgent.Workspace() != "" {
		t.Fatalf("nil Agent.Workspace() = %q, want empty", nilAgent.Workspace())
	}

	retrievalCalls := stubRetrieval(t, []rag.Result{{Query: "never"}}, nil)

	// Pré-popula State para provar que o Pipeline do Builder preserva prevRAG e
	// lastContext sem tocar neles.
	initialState := State{
		prevRAG:     map[string]string{"protocol": "ospf", "daemon": "ospfd", "chunk_type": "concept"},
		lastContext: `[{"doc":"kept"}]`,
	}

	var stagesSeen []string
	statusOpt := WithStatusFunc(func(label string) {
		stagesSeen = append(stagesSeen, label)
	})
	convOpt := WithConversationID("conv-builder-1")

	// Turno 1: pedido incompleto -> pausa no Checkpoint 01-intent.
	out1, state1, err := Run(context.Background(), base, nil, "Crie uma config BGP no AS 65001", initialState, convOpt, statusOpt)
	if err != nil {
		t.Fatalf("turn 1 Run: %v", err)
	}
	if out1.Subagent != "builder" {
		t.Errorf("turn 1 Subagent = %q, want builder", out1.Subagent)
	}
	if !strings.Contains(out1.Text, "router-id") {
		t.Errorf("turn 1 Text = %q, want questions.md content", out1.Text)
	}
	if out1.MermaidChecked {
		t.Error("turn 1 MermaidChecked = true, want false on Builder Pipeline")
	}
	if out1.RecoveredContext != "" {
		t.Errorf("turn 1 RecoveredContext = %q, want empty", out1.RecoveredContext)
	}
	if *retrievalCalls != 0 {
		t.Fatalf("generic retrieval calls = %d after turn 1, want 0", *retrievalCalls)
	}

	// `status` durante Checkpoint pausado (sem LLM nem retrieval).
	statusOut, stateStatus, err := Run(context.Background(), base, nil, "status", state1, convOpt)
	if err != nil {
		t.Fatalf("status Run: %v", err)
	}
	if statusOut.Subagent != "builder" || !strings.Contains(statusOut.Text, "awaiting_answers") || !strings.Contains(statusOut.Text, "01-intent") {
		t.Errorf("status output = %q (subagent=%q), want awaiting_answers at 01-intent", statusOut.Text, statusOut.Subagent)
	}
	if stateStatus.lastContext != initialState.lastContext {
		t.Error("status mutated turn.State")
	}

	// Turno 2: usuário responde perguntas -> 01-intent (resume) -> 02-evidence -> 03-plan (Checkpoint).
	out2, state2, err := Run(context.Background(), base, nil, "router-id 10.0.0.1, peer 10.0.0.2 AS 65002, anunciar 192.168.10.0/24", stateStatus, convOpt, statusOpt)
	if err != nil {
		t.Fatalf("turn 2 Run: %v", err)
	}
	if out2.Subagent != "builder" || !strings.Contains(out2.Text, "## Blocks") || !strings.Contains(out2.Text, "ebgp-peer.md") {
		t.Errorf("turn 2 Text = %q, want plan.md + example.md checkpoint", out2.Text)
	}
	if out2.Usage.InputTokens != 3500 || !out2.Usage.JSON.InputTokens.Valid() {
		t.Errorf("turn 2 Usage = %+v (valid=%v), want InputTokens=3500 valid=true", out2.Usage, out2.Usage.JSON.InputTokens.Valid())
	}
	if out2.ContextPeak != 2400 {
		t.Errorf("turn 2 ContextPeak = %d, want 2400", out2.ContextPeak)
	}
	if *retrievalCalls != 0 {
		t.Fatalf("generic retrieval calls = %d after turn 2, want 0", *retrievalCalls)
	}

	// Turno 3: aprovação por palavra-chave -> 04-render -> 05-validate -> 06-review -> Workspace.
	out3, state3, err := Run(context.Background(), base, nil, "aprovar", state2, convOpt, statusOpt)
	if err != nil {
		t.Fatalf("turn 3 Run: %v", err)
	}
	if out3.Subagent != "builder" {
		t.Errorf("turn 3 Subagent = %q, want builder", out3.Subagent)
	}
	if *retrievalCalls != 0 {
		t.Fatalf("generic retrieval calls = %d after turn 3, want 0", *retrievalCalls)
	}
	if state3.lastContext != initialState.lastContext || state3.prevRAG["protocol"] != "ospf" {
		t.Errorf("Builder pipeline mutated turn.State: got %+v", state3)
	}
	if !strings.Contains(out3.Text, "Created new file:") || !strings.Contains(out3.Text, "router bgp 65001") || !strings.Contains(out3.Text, "frr-reload.py --reload") {
		t.Errorf("turn 3 final reply missing delivery/frr.conf/review:\n%s", out3.Text)
	}
	if out3.Usage.InputTokens != 5100 || out3.Usage.OutputTokens != 440 || out3.Usage.TotalTokens != 5540 {
		t.Errorf("turn 3 Usage = %+v, want 5100/440/5540", out3.Usage)
	}
	if !out3.Usage.JSON.InputTokens.Valid() || !out3.Usage.JSON.OutputTokens.Valid() || !out3.Usage.JSON.TotalTokens.Valid() {
		t.Error("turn 3 Usage lost JSON.*.Valid flags")
	}
	if out3.ContextPeak != 3200 {
		t.Errorf("turn 3 ContextPeak = %d, want 3200", out3.ContextPeak)
	}

	// Confirma os arquivos gravados no Workspace.
	for _, name := range []string{"frr.conf", "daemons"} {
		data, rErr := os.ReadFile(filepath.Join(workspace, name))
		if rErr != nil {
			t.Fatalf("Workspace missing %s: %v", name, rErr)
		}
		if strings.TrimSpace(string(data)) == "" {
			t.Errorf("Workspace %s is empty", name)
		}
	}

	// Confirma callbacks de progresso de Stage.
	for _, want := range []string{"01-intent", "02-evidence", "03-plan", "04-render", "05-validate", "06-review"} {
		found := slices.ContainsFunc(stagesSeen, func(s string) bool { return strings.Contains(s, want) })
		if !found {
			t.Errorf("WithStatusFunc did not receive stage %q (got %v)", want, stagesSeen)
		}
	}

	// `status` após conclusão mostra completed + arquivos do Workspace.
	afterStatus, _, err := Run(context.Background(), base, nil, "status", state3, convOpt)
	if err != nil {
		t.Fatalf("status after completion: %v", err)
	}
	if !strings.Contains(afterStatus.Text, "completed") || !strings.Contains(afterStatus.Text, "frr.conf") {
		t.Errorf("status after completion = %q, want completed + frr.conf", afterStatus.Text)
	}
}

// TestBuilderPlanReviseDiskEditAndInvalidExample prova revisão em chat,
// edição manual em disco de plan.md e bloqueio limpo de example.md inválido.
func TestBuilderPlanReviseDiskEditAndInvalidExample(t *testing.T) {
	t.Cleanup(config.SetDir(t.TempDir()))
	stubOfflineBuilderScripts(t, nil)

	workspace := t.TempDir()
	fake := &builderFakeLLM{
		subagentReply: `{"subagent":"builder"}`,
		filtersReply:  `{"protocol":"bgp","daemon":"bgpd","chunk_type":"command_reference"}`,
		planAction:    `{"plan_action":"revise"}`,
		stageResponses: []cannedStageResp{
			{text: cannedIntentComplete, inputTokens: 600, outputTokens: 80},
			{text: cannedPlanValid, inputTokens: 1500, outputTokens: 200},
			{text: cannedPlanRevised, inputTokens: 1800, outputTokens: 210},
			{text: cannedRenderValid, inputTokens: 2200, outputTokens: 250},
			{text: cannedReviewValid, inputTokens: 1400, outputTokens: 150},
		},
	}
	base := newBuilderTestAgent(t, fake, workspace)
	stubRetrieval(t, nil, nil)
	convOpt := WithConversationID("conv-revise")

	// Turno 1: pedido completo -> pausa em 03-plan.
	out1, st, err := Run(context.Background(), base, nil, "Crie BGP completo para r1", State{}, convOpt)
	if err != nil {
		t.Fatalf("turn 1: %v", err)
	}
	if !strings.Contains(out1.Text, "## Blocks") {
		t.Fatalf("expected 03-plan checkpoint, got %q", out1.Text)
	}

	// Turno 2: revisão em chat -> re-executa 03-plan e pausa de novo.
	out2, st, err := Run(context.Background(), base, nil, "Adicione limite max-prefix 500 ao plano", st, convOpt)
	if err != nil {
		t.Fatalf("turn 2 revise: %v", err)
	}
	if !strings.Contains(out2.Text, "max-prefix 500") {
		t.Errorf("revised plan did not reflect feedback: %q", out2.Text)
	}

	// Edição manual em disco: coloca example.md inválido e tenta aprovar.
	runStore, err := agents.OpenRunStore("builder")
	if err != nil {
		t.Fatalf("OpenRunStore: %v", err)
	}
	if _, err := runStore.WriteArtifact("03-plan", "example.md", []byte("nao-existe.md\nwhy: bad\n")); err != nil {
		t.Fatalf("WriteArtifact bad example: %v", err)
	}
	outBad, st, err := Run(context.Background(), base, nil, "aprovar", st, convOpt)
	if err != nil {
		t.Fatalf("approve with bad example returned error instead of actionable message: %v", err)
	}
	if !strings.Contains(outBad.Text, "ebgp-peer.md") {
		t.Errorf("bad example reply = %q, want valid example list including ebgp-peer.md", outBad.Text)
	}
	// Checkpoint deve continuar intacto em 03-plan.
	curState, err := runStore.LoadState()
	if err != nil || curState.Status != agents.RunStatusAwaitingApproval {
		t.Fatalf("Run state after bad example = %+v (err=%v), want awaiting_approval", curState, err)
	}

	// Corrige example.md e edita plan.md no disco com um marcador observável.
	const diskMarker = "DISK_EDIT_MARKER_9911"
	planText, err := runStore.ReadArtifactText("03-plan", "plan.md")
	if err != nil {
		t.Fatalf("ReadArtifactText plan.md: %v", err)
	}
	if _, err := runStore.WriteArtifact("03-plan", "plan.md", []byte(planText+"\n- "+diskMarker+"\n")); err != nil {
		t.Fatalf("WriteArtifact plan.md: %v", err)
	}
	if _, err := runStore.WriteArtifact("03-plan", "example.md", []byte("ebgp-peer.md\nwhy: restored\n")); err != nil {
		t.Fatalf("WriteArtifact example.md: %v", err)
	}

	// Aprova -> 04-render precisa receber a edição manual feita no disco!
	outFinal, _, err := Run(context.Background(), base, nil, "ok", st, convOpt)
	if err != nil {
		t.Fatalf("final approve: %v", err)
	}
	if !strings.Contains(outFinal.Text, "Created new file:") {
		t.Errorf("expected Workspace delivery notice, got %q", outFinal.Text)
	}

	// A 4ª chamada /responses (índice 3) é 04-render.
	if len(fake.stageBodies) < 4 || !bytes.Contains(fake.stageBodies[3], []byte(diskMarker)) {
		t.Errorf("04-render prompt did not contain manual disk edit marker %q", diskMarker)
	}
}

// TestBuilderValidationRetryAndExhaustion prova o laço 04-render <-> 05-validate:
// recuperação na 2ª passagem gravando no Workspace e parada limpa na 3ª falha
// sem gravar nada no Workspace.
func TestBuilderValidationRetryAndExhaustion(t *testing.T) {
	t.Run("recovers on retry", func(t *testing.T) {
		t.Cleanup(config.SetDir(t.TempDir()))
		stubOfflineBuilderScripts(t, nil)

		workspace := t.TempDir()
		fake := &builderFakeLLM{
			subagentReply: `{"subagent":"builder"}`,
			filtersReply:  `{"protocol":"bgp","daemon":"bgpd","chunk_type":"command_reference"}`,
			stageResponses: []cannedStageResp{
				{text: cannedIntentComplete, inputTokens: 500, outputTokens: 60},
				{text: cannedPlanValid, inputTokens: 1200, outputTokens: 150},
				{text: cannedRenderWithDanglingRef, inputTokens: 2000, outputTokens: 180}, // falha em 05-validate (static.dangling_ref)
				{text: cannedRenderValid, inputTokens: 2500, outputTokens: 200},           // retry corrige
				{text: cannedReviewValid, inputTokens: 1300, outputTokens: 140},
			},
		}
		base := newBuilderTestAgent(t, fake, workspace)
		stubRetrieval(t, nil, nil)
		convOpt := WithConversationID("conv-retry-ok")

		_, st, err := Run(context.Background(), base, nil, "Crie BGP r1", State{}, convOpt)
		if err != nil {
			t.Fatalf("start: %v", err)
		}
		out, _, err := Run(context.Background(), base, nil, "aprovar", st, convOpt)
		if err != nil {
			t.Fatalf("approve: %v", err)
		}
		if !strings.Contains(out.Text, "Created new file:") {
			t.Errorf("expected successful Workspace delivery after retry, got %q", out.Text)
		}
		if _, err := os.Stat(filepath.Join(workspace, "frr.conf")); err != nil {
			t.Errorf("frr.conf missing in Workspace after retry recovery: %v", err)
		}
	})

	t.Run("stops on third failure without writing Workspace", func(t *testing.T) {
		t.Cleanup(config.SetDir(t.TempDir()))
		stubOfflineBuilderScripts(t, nil)

		workspace := t.TempDir()
		fake := &builderFakeLLM{
			subagentReply: `{"subagent":"builder"}`,
			filtersReply:  `{"protocol":"bgp","daemon":"bgpd","chunk_type":"command_reference"}`,
			stageResponses: []cannedStageResp{
				{text: cannedIntentComplete, inputTokens: 500, outputTokens: 60},
				{text: cannedPlanValid, inputTokens: 1200, outputTokens: 150},
				{text: cannedRenderWithDanglingRef, inputTokens: 2000, outputTokens: 180},
				{text: cannedRenderWithDanglingRef, inputTokens: 2100, outputTokens: 180},
				{text: cannedRenderWithDanglingRef, inputTokens: 2200, outputTokens: 180},
			},
		}
		base := newBuilderTestAgent(t, fake, workspace)
		stubRetrieval(t, nil, nil)
		convOpt := WithConversationID("conv-retry-fail")

		_, st, err := Run(context.Background(), base, nil, "Crie BGP r1", State{}, convOpt)
		if err != nil {
			t.Fatalf("start: %v", err)
		}
		out, _, err := Run(context.Background(), base, nil, "aprovar", st, convOpt)
		if err != nil {
			t.Fatalf("approve: %v", err)
		}
		if !strings.Contains(out.Text, "03-plan") || !strings.Contains(out.Text, "MISSING-IN") {
			t.Errorf("validation failure reply = %q, want report.json findings + 03-plan guidance", out.Text)
		}
		entries, _ := os.ReadDir(workspace)
		if len(entries) != 0 {
			t.Errorf("Workspace must remain empty on failed_validation, got %d files", len(entries))
		}
	})
}

// TestBuilderTechPolicyFallbackUnroutableAndTieBreaker prova:
// 1. Tecnologia FRR sem Tech pack (bmp) -> fallback Builder single-turn + Aviso;
// 2. Tecnologia não identificável -> UNROUTABLE sem chamar retrieval();
// 3. Desempate via Classificador quando Protocol vem vazio.
func TestBuilderTechPolicyFallbackUnroutableAndTieBreaker(t *testing.T) {
	t.Run("FRR tech without pack falls back to single-turn with Aviso", func(t *testing.T) {
		t.Cleanup(config.SetDir(t.TempDir()))
		fake := &builderFakeLLM{
			subagentReply: `{"subagent":"builder"}`,
			filtersReply:  `{"protocol":"bmp","daemon":"bgpd","chunk_type":"command_reference"}`,
			stageResponses: []cannedStageResp{
				{text: "single-turn bmp reply", inputTokens: 300, outputTokens: 50},
			},
		}
		base := newBuilderTestAgent(t, fake, t.TempDir())
		retCalls := stubRetrieval(t, []rag.Result{{Query: "bmp"}}, nil)

		out, _, err := Run(context.Background(), base, nil, "Crie config BMP para exportar dados BGP", State{}, WithConversationID("conv-bmp"))
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if out.Subagent != "builder" {
			t.Errorf("Subagent = %q, want builder", out.Subagent)
		}
		if out.Text != "single-turn bmp reply" {
			t.Errorf("Text = %q, want single-turn reply", out.Text)
		}
		if *retCalls != 1 {
			t.Errorf("single-turn fallback retrieval calls = %d, want 1", *retCalls)
		}
		hasPackWarn := slices.ContainsFunc(out.Warnings, func(w string) bool {
			return strings.Contains(w, "bmp") && strings.Contains(w, "Tech pack")
		})
		if !hasPackWarn {
			t.Errorf("Warnings = %v, want Tech pack fallback Aviso for bmp", out.Warnings)
		}
	})

	t.Run("unidentifiable technology returns UNROUTABLE without retrieval", func(t *testing.T) {
		t.Cleanup(config.SetDir(t.TempDir()))
		fake := &builderFakeLLM{
			subagentReply: `{"subagent":"builder"}`,
			filtersReply:  `{"protocol":"","daemon":"","chunk_type":""}`,
			techReply:     `{"tech":""}`,
		}
		base := newBuilderTestAgent(t, fake, t.TempDir())
		retCalls := stubRetrieval(t, nil, nil)

		out, _, err := Run(context.Background(), base, nil, "Crie uma configuração de roteamento", State{}, WithConversationID("conv-unroutable"))
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if out.Subagent != "builder" {
			t.Errorf("Subagent = %q, want builder", out.Subagent)
		}
		if !strings.HasPrefix(out.Text, "UNROUTABLE:") {
			t.Errorf("Text = %q, want UNROUTABLE prefix", out.Text)
		}
		if *retCalls != 0 {
			t.Errorf("UNROUTABLE retrieval calls = %d, want 0", *retCalls)
		}
	})

	t.Run("empty protocol tie-breaks to installed pack and starts pipeline", func(t *testing.T) {
		t.Cleanup(config.SetDir(t.TempDir()))
		stubOfflineBuilderScripts(t, nil)

		fake := &builderFakeLLM{
			subagentReply: `{"subagent":"builder"}`,
			filtersReply:  `{"protocol":"","daemon":"","chunk_type":""}`,
			techReply:     `{"tech":"bgp"}`,
			stageResponses: []cannedStageResp{
				{text: cannedIntentIncomplete, inputTokens: 400, outputTokens: 60},
			},
		}
		base := newBuilderTestAgent(t, fake, t.TempDir())
		retCalls := stubRetrieval(t, nil, nil)

		out, _, err := Run(context.Background(), base, nil, "Crie sessão AS 65001", State{}, WithConversationID("conv-tie"))
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if fake.techCalls != 1 {
			t.Errorf("tie-breaker classifier calls = %d, want 1", fake.techCalls)
		}
		if out.Filters.Protocol != "bgp" {
			t.Errorf("Filters.Protocol = %q, want bgp", out.Filters.Protocol)
		}
		if *retCalls != 0 {
			t.Errorf("retrieval calls = %d, want 0", *retCalls)
		}
	})
}

// TestBuilderMissingWorkspaceCompletesInRunTreeWithAviso prova que, sem
// Workspace válido (vazio ou removido), o Pipeline conclui na Run tree,
// devolve o conteúdo na conversa e emite Aviso.
func TestBuilderMissingWorkspaceCompletesInRunTreeWithAviso(t *testing.T) {
	cases := []struct {
		name      string
		workspace func(t *testing.T) string
		wantWarn  string
	}{
		{
			name:      "empty workspace",
			workspace: func(t *testing.T) string { return "" },
			wantWarn:  "nenhuma pasta escolhida",
		},
		{
			name: "gone workspace",
			workspace: func(t *testing.T) string {
				return filepath.Join(t.TempDir(), "does-not-exist")
			},
			wantWarn: "a pasta escolhida não existe mais",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Cleanup(config.SetDir(t.TempDir()))
			stubOfflineBuilderScripts(t, nil)

			fake := &builderFakeLLM{
				subagentReply: `{"subagent":"builder"}`,
				filtersReply:  `{"protocol":"bgp","daemon":"bgpd","chunk_type":"command_reference"}`,
				stageResponses: []cannedStageResp{
					{text: cannedIntentComplete, inputTokens: 500, outputTokens: 60},
					{text: cannedPlanValid, inputTokens: 1200, outputTokens: 150},
					{text: cannedRenderValid, inputTokens: 2000, outputTokens: 200},
					{text: cannedReviewValid, inputTokens: 1100, outputTokens: 120},
				},
			}
			base := newBuilderTestAgent(t, fake, tc.workspace(t))
			stubRetrieval(t, nil, nil)
			convOpt := WithConversationID("conv-no-ws")

			_, st, err := Run(context.Background(), base, nil, "Crie BGP r1", State{}, convOpt)
			if err != nil {
				t.Fatalf("start: %v", err)
			}
			out, _, err := Run(context.Background(), base, nil, "aprovar", st, convOpt)
			if err != nil {
				t.Fatalf("approve: %v", err)
			}
			if !strings.Contains(out.Text, "router bgp 65001") || !strings.Contains(out.Text, "frr-reload.py --reload") {
				t.Errorf("reply should still deliver frr.conf and review.md: %q", out.Text)
			}
			hasWarn := slices.ContainsFunc(out.Warnings, func(w string) bool { return strings.Contains(w, tc.wantWarn) })
			if !hasWarn {
				t.Errorf("Warnings = %v, want substring %q", out.Warnings, tc.wantWarn)
			}

			runStore, err := agents.OpenRunStore("builder")
			if err != nil {
				t.Fatalf("OpenRunStore: %v", err)
			}
			saved, err := runStore.LoadState()
			if err != nil || saved.Status != agents.RunStatusCompleted {
				t.Errorf("Run tree state = %+v (err=%v), want completed", saved, err)
			}
		})
	}
}

// TestBuilderAsideSetupCancelAndCrossConversationReplacement prova:
// - `aside` em Checkpoint despacha ao Teacher mantendo a Run pausada;
// - `setup` informa defaults sem chamar LLM nem retrieval;
// - nova Run de outra Conversa substitui Run pausada emitindo Aviso;
// - `cancelar` encerra a Run pausada.
func TestBuilderAsideSetupCancelAndCrossConversationReplacement(t *testing.T) {
	t.Cleanup(config.SetDir(t.TempDir()))
	stubOfflineBuilderScripts(t, nil)

	fake := &builderFakeLLM{
		subagentReply: `{"subagent":"builder"}`,
		filtersReply:  `{"protocol":"bgp","daemon":"bgpd","chunk_type":"concept"}`,
		intentAction:  `{"intent_action":"aside"}`,
		stageResponses: []cannedStageResp{
			{text: cannedIntentIncomplete, inputTokens: 600, outputTokens: 80},
			{text: "Explicação do Teacher sobre eBGP.", inputTokens: 400, outputTokens: 90},
			{text: cannedIntentIncomplete, inputTokens: 650, outputTokens: 85},
		},
	}
	base := newBuilderTestAgent(t, fake, t.TempDir())
	retCalls := stubRetrieval(t, []rag.Result{{Query: "ebgp"}}, nil)

	// `setup` devolve defaults sem chamar LLM nem retrieval.
	setupOut, _, err := Run(context.Background(), base, nil, "setup", State{}, WithConversationID("conv-A"))
	if err != nil {
		t.Fatalf("setup: %v", err)
	}
	if setupOut.Subagent != "builder" || !strings.Contains(setupOut.Text, "setup/questionnaire.md") {
		t.Errorf("setup reply = %q (subagent=%q)", setupOut.Text, setupOut.Subagent)
	}
	if fake.responseCalls != 0 || *retCalls != 0 {
		t.Fatalf("setup should not call LLM or retrieval (llm=%d, ret=%d)", fake.responseCalls, *retCalls)
	}

	// Conv A inicia Builder e pausa em 01-intent.
	_, stA, err := Run(context.Background(), base, nil, "Crie BGP AS 65001", State{}, WithConversationID("conv-A"))
	if err != nil {
		t.Fatalf("conv A start: %v", err)
	}

	// Pergunta `aside` em Conv A -> Teacher responde, Run continua pausada em 01-intent.
	asideOut, _, err := Run(context.Background(), base, nil, "O que é eBGP multihop?", stA, WithConversationID("conv-A"))
	if err != nil {
		t.Fatalf("aside: %v", err)
	}
	if asideOut.Subagent != rag.DefaultSubagent {
		t.Errorf("aside Subagent = %q, want %q", asideOut.Subagent, rag.DefaultSubagent)
	}
	if !strings.Contains(asideOut.Text, "Explicação do Teacher") {
		t.Errorf("aside Text = %q", asideOut.Text)
	}
	runStore, _ := agents.OpenRunStore("builder")
	stAfterAside, err := runStore.LoadState()
	if err != nil || stAfterAside.Status != agents.RunStatusAwaitingAnswers || stAfterAside.ConversationID != "conv-A" {
		t.Fatalf("Run after aside = %+v (err=%v), want awaiting_answers owned by conv-A", stAfterAside, err)
	}

	// Conv B inicia nova Run do Builder -> substitui Run de Conv A com Aviso.
	outB, stB, err := Run(context.Background(), base, nil, "Crie BGP AS 65099", State{}, WithConversationID("conv-B"))
	if err != nil {
		t.Fatalf("conv B start: %v", err)
	}
	hasReplaceWarn := slices.ContainsFunc(outB.Warnings, func(w string) bool {
		return strings.Contains(w, "substituída") && strings.Contains(w, "outra conversa")
	})
	if !hasReplaceWarn {
		t.Errorf("Conv B Warnings = %v, want replacement Aviso", outB.Warnings)
	}
	stAfterB, err := runStore.LoadState()
	if err != nil || stAfterB.ConversationID != "conv-B" {
		t.Fatalf("Run after conv B = %+v (err=%v), want owned by conv-B", stAfterB, err)
	}

	// Conv B cancela explicitamente.
	cancelOut, _, err := Run(context.Background(), base, nil, "cancelar", stB, WithConversationID("conv-B"))
	if err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if cancelOut.Subagent != "builder" || !strings.Contains(strings.ToLower(cancelOut.Text), "cancelada") {
		t.Errorf("cancel reply = %q", cancelOut.Text)
	}
	stCancelled, err := runStore.LoadState()
	if err != nil || stCancelled.Status != agents.RunStatusCancelled {
		t.Fatalf("Run after cancel = %+v (err=%v), want cancelled", stCancelled, err)
	}
}

// TestSumUsagePreservesJSONValid prova que sumUsage não descarta as flags
// JSON.*.Valid consumidas por projectUsage na UI.
func TestSumUsagePreservesJSONValid(t *testing.T) {
	var a, b responses.ResponseUsage
	a.InputTokens, a.OutputTokens, a.TotalTokens = 100, 20, 120
	a.JSON.InputTokens = respjson.NewField("100")
	a.JSON.OutputTokens = respjson.NewField("20")
	a.JSON.TotalTokens = respjson.NewField("120")

	b.InputTokens, b.OutputTokens, b.TotalTokens = 250, 50, 300
	b.JSON.InputTokens = respjson.NewField("250")
	b.JSON.OutputTokens = respjson.NewField("50")
	b.JSON.TotalTokens = respjson.NewField("300")

	got := sumUsage(a, b)
	if got.InputTokens != 350 || got.OutputTokens != 70 || got.TotalTokens != 420 {
		t.Errorf("sumUsage totals = %d/%d/%d, want 350/70/420", got.InputTokens, got.OutputTokens, got.TotalTokens)
	}
	if !got.JSON.InputTokens.Valid() || !got.JSON.OutputTokens.Valid() || !got.JSON.TotalTokens.Valid() {
		t.Error("sumUsage lost JSON.*.Valid flags")
	}
}

// TestBuilderReceivesConversationHistoryAndResolvesTechFromTranscript prova que
// o Builder carrega o histórico da conversa no Stage 01-intent (filtrando
// <recovered_context> antigos e mensagens de erro) e usa esse histórico para
// resolver {{TECH}} quando o pedido atual omite o nome do protocolo.
func TestBuilderReceivesConversationHistoryAndResolvesTechFromTranscript(t *testing.T) {
	restoreDir := config.SetDir(t.TempDir())
	defer restoreDir()
	stubOfflineBuilderScripts(t, nil)

	fake := &builderFakeLLM{
		subagentReply: `{"subagent":"builder"}`,
		filtersReply:  `{"protocol":"","daemon":"","chunk_type":""}`,
		// 1ª chamada de tech (só input curto) devolve vazio; 2ª (com histórico) resolve "bgp".
		techReplies: []string{`{"tech":""}`, `{"tech":"bgp"}`},
		stageResponses: []cannedStageResp{
			{text: cannedIntentComplete, inputTokens: 320, outputTokens: 90},
			{text: cannedPlanValid, inputTokens: 540, outputTokens: 160},
		},
	}
	base := newBuilderTestAgent(t, fake, t.TempDir())

	transcript := []history.Message{
		{
			Role:    history.RoleUser,
			Content: "Quero configurar BGP no roteador r1 (AS 65001, router-id 10.0.0.1) com peer 10.0.0.2 AS 65002 anunciando 192.168.10.0/24.\n\n<recovered_context>\n{\"junk\":\"should-be-stripped\"}\n</recovered_context>",
			Status:  history.StatusDone,
		},
		{
			Role:    history.RoleAgent,
			Content: "Entendido, podemos gerar o frr.conf com esses parâmetros.",
			Status:  history.StatusDone,
		},
		{
			Role:    history.RoleAgent,
			Content: "ERRO_NAO_DEVE_APARECER",
			Status:  history.StatusError,
		},
	}

	out, _, err := Run(context.Background(), base, transcript, "Agora gere o frr.conf para o r1.", State{}, WithConversationID("conv-hist"))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if out.Subagent != "builder" {
		t.Fatalf("Subagent = %q, want builder", out.Subagent)
	}
	if out.Filters.Protocol != "bgp" {
		t.Fatalf("Filters.Protocol = %q, want bgp", out.Filters.Protocol)
	}
	if fake.techCalls != 2 {
		t.Fatalf("techCalls = %d, want 2 (input isolado + fallback com histórico)", fake.techCalls)
	}
	if len(fake.stageBodies) < 1 {
		t.Fatalf("stageBodies vazio")
	}

	intentPayload := string(fake.stageBodies[0])
	for _, want := range []string{"AS 65001", "10.0.0.1", "192.168.10.0/24", "Agora gere o frr.conf para o r1."} {
		if !strings.Contains(intentPayload, want) {
			t.Errorf("payload de 01-intent não recebeu %q do histórico:\n%s", want, intentPayload)
		}
	}
	for _, forbidden := range []string{"should-be-stripped", "ERRO_NAO_DEVE_APARECER"} {
		if strings.Contains(intentPayload, forbidden) {
			t.Errorf("payload de 01-intent vazou conteúdo filtrado %q", forbidden)
		}
	}
}

// TestBuilderResumeClassifierReceivesPendingQuestionsContext prova que a
// classificação de retomada em 01-intent recebe as perguntas pendentes para
// contextualizar respostas curtas como "não" ou "padrão".
func TestBuilderResumeClassifierReceivesPendingQuestionsContext(t *testing.T) {
	restoreDir := config.SetDir(t.TempDir())
	defer restoreDir()
	stubOfflineBuilderScripts(t, nil)

	fake := &builderFakeLLM{
		subagentReply: `{"subagent":"builder"}`,
		filtersReply:  `{"protocol":"bgp","daemon":"","chunk_type":""}`,
		intentAction:  `{"intent_action":"answer"}`,
		stageResponses: []cannedStageResp{
			{text: cannedIntentIncomplete, inputTokens: 250, outputTokens: 70},
			{text: cannedIntentComplete, inputTokens: 310, outputTokens: 90},
			{text: cannedPlanValid, inputTokens: 520, outputTokens: 150},
		},
	}
	base := newBuilderTestAgent(t, fake, t.TempDir())

	_, st, err := Run(context.Background(), base, nil, "Crie BGP no r1", State{}, WithConversationID("conv-cls"))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	if _, _, err := Run(context.Background(), base, nil, "10.0.0.1, padrão", st, WithConversationID("conv-cls")); err != nil {
		t.Fatalf("Resume: %v", err)
	}

	var intentClsBody string
	for _, b := range fake.chatBodies {
		if bytes.Contains(b, []byte(`"intent_action"`)) {
			intentClsBody = string(b)
			break
		}
	}
	if intentClsBody == "" {
		t.Fatalf("classificador intent_action não foi chamado")
	}
	if !strings.Contains(intentClsBody, "Pending questions from the FRR Builder") || !strings.Contains(intentClsBody, "router-id") {
		t.Errorf("classificador intent_action não recebeu contexto de questions.md:\n%s", intentClsBody)
	}
}

// TestBuilderMultiDeviceWorkspaceDeliveryAndSafeReadmeFence prova a entrega
// multi-dispositivo (<device>/frr.conf + <device>/daemons + README.md) no
// Workspace e garante que README.md com blocos ``` internos seja exibido no
// chat com cercas Markdown mais longas (````markdown) sem quebrar o bloco.
func TestBuilderMultiDeviceWorkspaceDeliveryAndSafeReadmeFence(t *testing.T) {
	t.Cleanup(config.SetDir(t.TempDir()))
	var daemonValidated int
	stubOfflineBuilderScripts(t, func(_ context.Context, _ string, _ validate.Options) (*validate.Report, error) {
		daemonValidated++
		return &validate.Report{Mode: validate.ModeDaemon}, nil
	})

	multiIntent := `<artifact path="brief.json">
{
  "objective": "Configure two FRR routers rr and c1 with iBGP",
  "devices": [
    {"label": "rr", "role": "route-reflector", "platform": "FRR", "managed": true, "daemons": ["zebra", "bgpd"]},
    {"label": "c1", "role": "client", "platform": "FRR", "managed": true, "daemons": ["zebra", "bgpd"]}
  ],
  "sessions": [
    {"from": "rr", "to": "c1", "type": "iBGP"}
  ],
  "known_facts": ["AS 65001", "rr 10.0.0.1", "c1 10.0.0.2"],
  "assumptions": []
}
</artifact>
<artifact path="questions.md"></artifact>`

	multiPlan := `<artifact path="plan.md">
# Plano iBGP Multi-Device

## Files touched
- ` + "`rr/frr.conf`" + ` — configuração iBGP do route reflector rr.
- ` + "`rr/daemons`" + ` — habilita zebra e bgpd no rr.
- ` + "`c1/frr.conf`" + ` — configuração iBGP do cliente c1.

## Daemons
- rr: zebra, bgpd
- c1: zebra, bgpd

## Blocks
### rr/frr.conf
- BGP AS 65001 router-id 10.0.0.1 reflecting c1 10.0.0.2.

### c1/frr.conf
- BGP AS 65001 router-id 10.0.0.2 peering with rr 10.0.0.1.

## Security posture
- No security regressions introduced.

## Performance posture
- Default timers.

## Rollback
- Restore backups on rr and c1 and run frr-reload.py --reload.

## Version notes
- Conservative FRR syntax.
</artifact>
<artifact path="example.md">
ibgp-route-reflector.md
why: Multi-device iBGP route reflector topology.
</artifact>`

	multiRenderAll := `<artifact path="rr/frr.conf">
frr defaults traditional
hostname rr
service integrated-vtysh-config
!
router bgp 65001
 bgp router-id 10.0.0.1
 neighbor 10.0.0.2 remote-as 65001
 !
 address-family ipv4 unicast
  neighbor 10.0.0.2 activate
  neighbor 10.0.0.2 route-reflector-client
 exit-address-family
exit
!
end
</artifact>
<artifact path="rr/daemons">
zebra=yes
bgpd=yes
</artifact>
<artifact path="c1/frr.conf">
frr defaults traditional
hostname c1
service integrated-vtysh-config
!
router bgp 65001
 bgp router-id 10.0.0.2
 neighbor 10.0.0.1 remote-as 65001
 !
 address-family ipv4 unicast
  neighbor 10.0.0.1 activate
 exit-address-family
exit
!
end
</artifact>`

	multiReview := "<artifact path=\"review.md\">\n## Checklist\n- PASS\n\n## Comandos\nfrr-reload.py --test /etc/frr/frr.conf\nfrr-reload.py --reload /etc/frr/frr.conf\n\nASSUMPTIONS:\n- FRR version unknown.\n\nRISKS:\n- None.\n</artifact>\n<artifact path=\"README.md\">\n# Guia Multi-Device (rr + c1)\n\n## Arquivos\n- `rr/frr.conf`\n- `rr/daemons`\n- `c1/frr.conf`\n\n```bash\nfrr-reload.py --test /etc/frr/frr.conf\nfrr-reload.py --reload /etc/frr/frr.conf\n```\n</artifact>"

	workspace := t.TempDir()
	fake := &builderFakeLLM{
		subagentReply: `{"subagent":"builder"}`,
		filtersReply:  `{"protocol":"bgp","daemon":"bgpd","chunk_type":"command_reference"}`,
		stageResponses: []cannedStageResp{
			{text: multiIntent, inputTokens: 600, outputTokens: 100},
			{text: multiPlan, inputTokens: 900, outputTokens: 150},
			{text: multiRenderAll, inputTokens: 1600, outputTokens: 270},
			{text: multiReview, inputTokens: 1100, outputTokens: 160},
		},
	}
	base := newBuilderTestAgent(t, fake, workspace)
	convOpt := WithConversationID("conv-multi-device")

	var statusLabels []string
	statusOpt := WithStatusFunc(func(s string) { statusLabels = append(statusLabels, s) })

	out1, st1, err := Run(context.Background(), base, nil, "Configure iBGP RR rr e cliente c1 AS 65001", State{}, convOpt, statusOpt)
	if err != nil {
		t.Fatalf("turn 1: %v", err)
	}
	if strings.Contains(out1.Text, "SECURITY WARNING") {
		t.Errorf("não esperava SECURITY WARNING para plano sem regressão:\n%s", out1.Text)
	}

	out2, _, err := Run(context.Background(), base, nil, "aprovar", st1, convOpt, statusOpt)
	if err != nil {
		t.Fatalf("turn 2 approve: %v", err)
	}
	if daemonValidated != 2 {
		t.Errorf("daemonValidated = %d, want 2 (rr/frr.conf + c1/frr.conf)", daemonValidated)
	}
	if len(out2.Warnings) != 0 {
		t.Errorf("entrega bem-sucedida não deveria emitir Avisos: %v", out2.Warnings)
	}

	// Ordem preservada conforme ## Files touched (rr antes de c1, mesmo que alfabeticamente c1 < rr).
	idxRR := strings.Index(out2.Text, "**`rr/frr.conf`**")
	idxC1 := strings.Index(out2.Text, "**`c1/frr.conf`**")
	idxReadme := strings.Index(out2.Text, "**`README.md`**")
	if idxRR < 0 || idxC1 < 0 || idxReadme < 0 || !(idxRR < idxC1 && idxC1 < idxReadme) {
		t.Errorf("ordem dos blocos não seguiu RenderedOrder (rr -> c1 -> README.md): rr=%d c1=%d readme=%d", idxRR, idxC1, idxReadme)
	}

	// Status único de 04-render em passada única (sem sub-etapas por dispositivo).
	if !slices.Contains(statusLabels, "Builder: gerando configuração FRR (04-render)") {
		t.Errorf("statusLabels faltou status único de 04-render (got %v)", statusLabels)
	}
	for _, lbl := range statusLabels {
		if strings.Contains(lbl, "04-render — ") {
			t.Errorf("statusLabels não deveria conter progresso fragmentado por dispositivo: %q", lbl)
		}
	}

	for _, rel := range []string{"rr/frr.conf", "rr/daemons", "c1/frr.conf", "README.md"} {
		data, rErr := os.ReadFile(filepath.Join(workspace, filepath.FromSlash(rel)))
		if rErr != nil {
			t.Fatalf("Workspace missing %s: %v", rel, rErr)
		}
		if strings.TrimSpace(string(data)) == "" {
			t.Errorf("Workspace %s is empty", rel)
		}
	}

	// README.md possui blocos ``` internos, logo a cerca externa deve usar ````markdown.
	if !strings.Contains(out2.Text, "````markdown\n# Guia Multi-Device") {
		t.Errorf("esperava cerca segura ````markdown ao redor de README.md:\n%s", out2.Text)
	}
}

func TestBuilderFailedStageAndOrphanRunningInterception(t *testing.T) {
	setupFailedRun := func(t *testing.T, status agents.RunStatus, convID string) *agents.RunStore {
		t.Helper()
		runStore, err := agents.OpenRunStore("builder")
		if err != nil {
			t.Fatalf("OpenRunStore: %v", err)
		}
		st := agents.RunState{
			ConversationID:  convID,
			Tech:            "bgp",
			Status:          status,
			CurrentStage:    agents.StageRender,
			OriginalRequest: "Configure eBGP r1",
			LastError:       "simulated render error",
			FailedKind:      agents.StageFailureFormat,
		}
		if err := runStore.Reset(&st); err != nil {
			t.Fatalf("Reset: %v", err)
		}
		// Persiste artefatos válidos até 03-plan para permitir retry direto em 04-render.
		brief := `{"objective":"Configure eBGP on r1","devices":[{"label":"r1","role":"edge","platform":"FRR","managed":true,"daemons":["zebra","bgpd"]},{"label":"isp1","role":"upstream","platform":"peer","managed":false,"daemons":[]}],"sessions":[{"from":"r1","to":"isp1","type":"eBGP"}],"known_facts":["AS 65001"],"assumptions":[]}`
		if _, err := runStore.WriteArtifact(agents.StageIntent, "brief.json", []byte(brief)); err != nil {
			t.Fatal(err)
		}
		if _, err := runStore.WriteArtifact(agents.StageEvidence, "evidence.json", []byte(`{"degraded":false,"chunks":[]}`)); err != nil {
			t.Fatal(err)
		}
		plan := "## Files touched\n- `frr.conf` — r1 config\n- `daemons` — r1 daemons\n\n## Daemons\nzebra, bgpd\n\n## Blocks\n- BGP r1\n\n## Security posture\nOK\n\n## Performance posture\nOK\n\n## Rollback\nOK\n\n## Version notes\nOK\n"
		if _, err := runStore.WriteArtifact(agents.StagePlan, "plan.md", []byte(plan)); err != nil {
			t.Fatal(err)
		}
		if _, err := runStore.WriteArtifact(agents.StagePlan, "example.md", []byte("ebgp-peer.md\nwhy: test\n")); err != nil {
			t.Fatal(err)
		}
		return runStore
	}

	t.Run("tente novamente retoma failed_stage sem chamar classificador geral", func(t *testing.T) {
		t.Cleanup(config.SetDir(t.TempDir()))
		stubOfflineBuilderScripts(t, nil)
		ws := t.TempDir()
		setupFailedRun(t, agents.RunStatusFailedStage, "conv-retry")

		fake := &builderFakeLLM{
			stageResponses: []cannedStageResp{
				{text: cannedRenderValid, inputTokens: 1000, outputTokens: 100},
				{text: cannedReviewValid, inputTokens: 900, outputTokens: 100},
			},
		}
		base := newBuilderTestAgent(t, fake, ws)
		out, _, err := Run(context.Background(), base, nil, "tente novamente", State{}, WithConversationID("conv-retry"))
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if out.Subagent != "builder" || !strings.Contains(out.Text, "Created new file:") {
			t.Errorf("esperava conclusão do Builder após 'tente novamente', got subagent=%q text=%q", out.Subagent, out.Text)
		}
		if fake.routingCalls != 0 || fake.resumeCalls != 0 {
			t.Errorf("fast-path 'tente novamente' não deveria chamar classificador (routing=%d resume=%d)", fake.routingCalls, fake.resumeCalls)
		}
	})

	t.Run("aprovar com plan.md em disco retoma running órfão", func(t *testing.T) {
		t.Cleanup(config.SetDir(t.TempDir()))
		stubOfflineBuilderScripts(t, nil)
		ws := t.TempDir()
		setupFailedRun(t, agents.RunStatusRunning, "conv-orphan")

		fake := &builderFakeLLM{
			stageResponses: []cannedStageResp{
				{text: cannedRenderValid, inputTokens: 1000, outputTokens: 100},
				{text: cannedReviewValid, inputTokens: 900, outputTokens: 100},
			},
		}
		base := newBuilderTestAgent(t, fake, ws)
		out, _, err := Run(context.Background(), base, nil, "aprovar", State{}, WithConversationID("conv-orphan"))
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if out.Subagent != "builder" || !strings.Contains(out.Text, "Created new file:") {
			t.Errorf("esperava retomada de running órfão via 'aprovar', got %q", out.Text)
		}
	})

	t.Run("cancelar encerra failed_stage", func(t *testing.T) {
		t.Cleanup(config.SetDir(t.TempDir()))
		stubOfflineBuilderScripts(t, nil)
		runStore := setupFailedRun(t, agents.RunStatusFailedStage, "conv-cancel")
		fake := &builderFakeLLM{}
		base := newBuilderTestAgent(t, fake, t.TempDir())

		out, _, err := Run(context.Background(), base, nil, "cancelar", State{}, WithConversationID("conv-cancel"))
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if out.Subagent != "builder" || !strings.Contains(strings.ToLower(out.Text), "cancelada") {
			t.Errorf("esperava confirmação de cancelamento, got %q", out.Text)
		}
		st, _ := runStore.LoadState()
		if st.Status != agents.RunStatusCancelled {
			t.Errorf("status = %q, want cancelled", st.Status)
		}
	})

	t.Run("aside em failed_stage despacha ao Teacher preservando failed_stage", func(t *testing.T) {
		t.Cleanup(config.SetDir(t.TempDir()))
		stubOfflineBuilderScripts(t, nil)
		runStore := setupFailedRun(t, agents.RunStatusFailedStage, "conv-aside")

		fake := &builderFakeLLM{
			failedStageAction: `{"failed_stage_action":"aside"}`,
			filtersReply:      `{"protocol":"bgp","daemon":"","chunk_type":"concept"}`,
			stageResponses:    []cannedStageResp{{text: "Resposta do Teacher.", inputTokens: 200, outputTokens: 50}},
		}
		base := newBuilderTestAgent(t, fake, t.TempDir())
		stubRetrieval(t, []rag.Result{{Query: "bgp"}}, nil)

		out, _, err := Run(context.Background(), base, nil, "O que é local-preference?", State{}, WithConversationID("conv-aside"))
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if out.Subagent != rag.DefaultSubagent {
			t.Errorf("aside subagent = %q, want %q", out.Subagent, rag.DefaultSubagent)
		}
		st, _ := runStore.LoadState()
		if st.Status != agents.RunStatusFailedStage {
			t.Errorf("aside não deve alterar failed_stage, got %q", st.Status)
		}
	})

	t.Run("falha do classificador em failed_stage recai em retry com Aviso sem vazar ao Teacher", func(t *testing.T) {
		t.Cleanup(config.SetDir(t.TempDir()))
		stubOfflineBuilderScripts(t, nil)
		ws := t.TempDir()
		setupFailedRun(t, agents.RunStatusFailedStage, "conv-cls-fail")

		fake := &builderFakeLLM{
			failFailedStageCls: true,
			stageResponses: []cannedStageResp{
				{text: cannedRenderValid, inputTokens: 1000, outputTokens: 100},
				{text: cannedReviewValid, inputTokens: 900, outputTokens: 100},
			},
		}
		base := newBuilderTestAgent(t, fake, ws)

		out, _, err := Run(context.Background(), base, nil, "manda ver de novo", State{}, WithConversationID("conv-cls-fail"))
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if out.Subagent != "builder" {
			t.Errorf("fallback não deve vazar ao Teacher, got subagent=%q", out.Subagent)
		}
		if len(out.Warnings) == 0 || !strings.Contains(out.Warnings[0], "classificação de retomada") {
			t.Errorf("esperava Aviso de fallback do classificador, got %v", out.Warnings)
		}
		if !strings.Contains(out.Text, "Created new file:") {
			t.Errorf("fallback para retry deveria concluir a entrega: %q", out.Text)
		}
	})
}

func TestBuilderOppositeTopologyLeftoversNoteWithoutWarnings(t *testing.T) {
	t.Run("multi-device detecta frr.conf na raiz como nota informativa sem Aviso", func(t *testing.T) {
		ws := t.TempDir()
		if err := os.WriteFile(filepath.Join(ws, "frr.conf"), []byte("old single"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(ws, "daemons"), []byte("bgpd=yes"), 0o644); err != nil {
			t.Fatal(err)
		}
		order := []string{"rr1/frr.conf", "leaf1/frr.conf", "README.md"}
		leftovers := detectOppositeTopologyLeftovers(ws, order)
		if !slices.Equal(leftovers, []string{"frr.conf", "daemons"}) {
			t.Fatalf("leftovers = %v, want [frr.conf daemons]", leftovers)
		}
		reply := composeFinalBuilderReply([]string{"Created new file: rr1/frr.conf"}, leftovers, false,
			map[string]string{"rr1/frr.conf": "hostname RR1", "README.md": "# Guia"},
			[]string{"rr1/frr.conf", "README.md"}, "review ok")
		if !strings.Contains(reply, "não foram removidos automaticamente") || !strings.Contains(reply, "`frr.conf`") || !strings.Contains(reply, "`daemons`") {
			t.Errorf("nota informativa de sobra ausente:\n%s", reply)
		}
	})

	t.Run("single-device detecta subpastas não ocultas com frr.conf e ignora ocultas", func(t *testing.T) {
		ws := t.TempDir()
		for _, dir := range []string{"rr1", "leaf1", ".hidden"} {
			if err := os.MkdirAll(filepath.Join(ws, dir), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(ws, dir, "frr.conf"), []byte("old"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		leftovers := detectOppositeTopologyLeftovers(ws, []string{"frr.conf", "README.md"})
		if !slices.Equal(leftovers, []string{"leaf1/frr.conf", "rr1/frr.conf"}) {
			t.Fatalf("leftovers = %v, want [leaf1/frr.conf rr1/frr.conf]", leftovers)
		}
	})
}

func TestBuilderConsolidatedNoWorkspaceAvisoAndExplicitHeader(t *testing.T) {
	t.Cleanup(config.SetDir(t.TempDir()))
	stubOfflineBuilderScripts(t, nil)

	fake := &builderFakeLLM{
		subagentReply: `{"subagent":"builder"}`,
		filtersReply:  `{"protocol":"bgp","daemon":"bgpd","chunk_type":"command_reference"}`,
		stageResponses: []cannedStageResp{
			{text: cannedIntentComplete, inputTokens: 500, outputTokens: 60},
			{text: cannedPlanValid, inputTokens: 1200, outputTokens: 150},
			{text: cannedRenderValid, inputTokens: 2000, outputTokens: 200},
			{text: cannedReviewValid, inputTokens: 1100, outputTokens: 120},
		},
	}
	base := newBuilderTestAgent(t, fake, "")
	convOpt := WithConversationID("conv-consolidated-warn")

	_, st, err := Run(context.Background(), base, nil, "Crie BGP r1", State{}, convOpt)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	out, _, err := Run(context.Background(), base, nil, "aprovar", st, convOpt)
	if err != nil {
		t.Fatalf("approve: %v", err)
	}
	if len(out.Warnings) != 1 {
		t.Fatalf("esperava exatamente 1 Aviso consolidado sem Workspace, obteve %d: %v", len(out.Warnings), out.Warnings)
	}
	if !strings.Contains(out.Warnings[0], "não gravou os arquivos no Workspace: nenhuma pasta escolhida") {
		t.Errorf("Aviso = %q, want consolidated root refusal", out.Warnings[0])
	}
	if !strings.Contains(out.Text, "Nenhum arquivo foi gravado no Workspace (os artefatos concluídos permanecem salvos na Run tree).") {
		t.Errorf("cabeçalho explícito sem Workspace ausente:\n%s", out.Text)
	}
}
