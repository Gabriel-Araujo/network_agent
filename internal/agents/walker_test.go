package agents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/Gabriel-Araujo/network_agent/internal/agent/rag"
	"github.com/Gabriel-Araujo/network_agent/internal/config"
	"github.com/Gabriel-Araujo/network_agent/internal/frr/container"
	"github.com/Gabriel-Araujo/network_agent/internal/frr/validate"
	"github.com/Gabriel-Araujo/network_agent/internal/history"
	"github.com/openai/openai-go/v3/packages/respjson"
	"github.com/openai/openai-go/v3/responses"
)

const (
	testBriefComplete = `{
  "objective": "Configure eBGP on R1-EDGE with Upstream-ISP to advertise 203.0.113.0/24",
  "devices": [
    {"label": "R1-EDGE", "role": "edge router", "platform": "FRR", "managed": true, "daemons": ["zebra", "bgpd"]},
    {"label": "Upstream-ISP", "role": "upstream peer", "platform": "unknown", "managed": false, "daemons": []}
  ],
  "sessions": [
    {"from": "R1-EDGE", "to": "Upstream-ISP", "type": "eBGP", "interface": "eth0"}
  ],
  "known_facts": [
    "Hostname: R1-EDGE",
    "Local AS: 65100",
    "Peer AS: 65200",
    "Peer IP: 198.51.100.2",
    "Router-ID: 10.255.0.1",
    "Advertise: 203.0.113.0/24"
  ],
  "assumptions": ["FRR version unknown"]
}`

	testBriefIncomplete = `{
  "objective": "Configure eBGP on R1-EDGE with Upstream-ISP to advertise 203.0.113.0/24",
  "devices": [
    {"label": "R1-EDGE", "role": "edge router", "platform": "FRR", "managed": true, "daemons": ["zebra", "bgpd"]},
    {"label": "Upstream-ISP", "role": "upstream peer", "platform": "unknown", "managed": false, "daemons": []}
  ],
  "sessions": [
    {"from": "R1-EDGE", "to": "Upstream-ISP", "type": "eBGP"}
  ],
  "known_facts": [
    "Hostname: R1-EDGE",
    "Local AS: 65100",
    "Advertise: 203.0.113.0/24"
  ],
  "assumptions": []
}`

	testQuestionsMD = `Qual é o ASN e o IP do peer Upstream-ISP?
why: necessário em 04-render para neighbor e remote-as.

Qual é o router-id do R1-EDGE?
why: necessário em 04-render para bgp router-id.`

	testPlanClean = `## Files touched
- ` + "`frr.conf`" + ` — configuração eBGP do roteador R1-EDGE.

## Daemons
zebra e bgpd.

## Blocks
- Cabeçalho do roteador R1-EDGE (router-id 10.255.0.1, interface eth0).
- Lista de prefixos anunciando 203.0.113.0/24 e aceitando 0.0.0.0/0.
- Bloco BGP para AS 65100 com vizinho Upstream-ISP (198.51.100.2, AS 65200).

## Security posture
Todos os controles de doutrina atendidos; nenhuma regressão.

## Performance posture
Timers padrão BGP (keepalive 60s, hold 180s).

## Rollback
Restaurar frr.conf anterior e executar hot reload sem reiniciar daemons.

## Version notes
ASSUMPTION: FRR version unknown.`

	testPlanRegression = `## Files touched
- ` + "`frr.conf`" + ` — configuração eBGP do roteador R1-EDGE.

## Daemons
zebra e bgpd.

## Blocks
- Cabeçalho do roteador R1-EDGE (router-id 10.255.0.1, interface eth0).
- Lista de prefixos anunciando 203.0.113.0/24.
- Bloco BGP para AS 65100 com vizinho Upstream-ISP (198.51.100.2, AS 65200).

## Security posture
- Autenticação TCP MD5/AO: regressão explícita — desabilitada a pedido do usuário.

## Performance posture
Timers padrão.

## Rollback
Restaurar frr.conf e recarregar.

## Version notes
ASSUMPTION: FRR version unknown.`

	testExampleValid = `ebgp-peer.md
why: sessão eBGP única com upstream`

	testFRRClean = `frr defaults traditional
hostname R1-EDGE
log syslog informational
!
ip prefix-list OWN-OUT seq 5 permit 203.0.113.0/24
ip prefix-list OWN-OUT seq 10 deny any
!
router bgp 65100
 bgp router-id 10.255.0.1
 neighbor 198.51.100.2 remote-as 65200
 !
 address-family ipv4 unicast
  neighbor 198.51.100.2 activate
  neighbor 198.51.100.2 prefix-list OWN-OUT out
  network 203.0.113.0/24
 exit-address-family
exit
!`

	// Dangling prefix-list (passa auditoria mecânica do 04-render, falha em 05-validate).
	testFRRDanglingRef = `frr defaults traditional
hostname R1-EDGE
log syslog informational
!
router bgp 65100
 bgp router-id 10.255.0.1
 neighbor 198.51.100.2 remote-as 65200
 !
 address-family ipv4 unicast
  neighbor 198.51.100.2 activate
  neighbor 198.51.100.2 prefix-list MISSING-OUT out
  network 203.0.113.0/24
 exit-address-family
exit
!`

	testReviewValid = `## Checklist
1. Conformidade verificada.

## Comandos do operador
` + "```bash" + `
frr-reload.py --test /etc/frr/frr.conf
frr-reload.py --reload /etc/frr/frr.conf
vtysh -c "show bgp summary"
` + "```" + `

## Rollback
Restaurar o backup de /etc/frr/frr.conf e recarregar.

ASSUMPTIONS:
- FRR version unknown.

RISKS:
- 02-evidence degradado (sem consulta RAG) e 05-validate degradado (passe estático apenas) quando aplicável.`

	testReadmeValid = `# Guia de Uso — R1-EDGE

## Arquivos
- ` + "`frr.conf`" + ` -> ` + "`/etc/frr/frr.conf`" + `

## Aplicação e Verificação
` + "```bash" + `
frr-reload.py --test /etc/frr/frr.conf
frr-reload.py --reload /etc/frr/frr.conf
vtysh -c "show bgp summary"
` + "```" + `

## Rollback
Restaurar o backup de /etc/frr/frr.conf e executar frr-reload.py --reload.`

	testReadmeDegraded = testReadmeValid + `

## Limitações de verificação
- 02-evidence degradado (sem consulta RAG).
- 05-validate degradado (validação estática apenas).`
)

func makeUsage(in, out int64) responses.ResponseUsage {
	tot := in + out
	u := responses.ResponseUsage{
		InputTokens:  in,
		OutputTokens: out,
		TotalTokens:  tot,
	}
	u.JSON.InputTokens = respjson.NewField(strconv.FormatInt(in, 10))
	u.JSON.OutputTokens = respjson.NewField(strconv.FormatInt(out, 10))
	u.JSON.TotalTokens = respjson.NewField(strconv.FormatInt(tot, 10))
	return u
}

func wrapArtifacts(files map[string]string) string {
	var names []string
	for k := range files {
		names = append(names, k)
	}
	slices.Sort(names)
	var b strings.Builder
	for _, name := range names {
		val := files[name]
		if val == "" {
			fmt.Fprintf(&b, "<artifact path=%q></artifact>\n", name)
		} else {
			fmt.Fprintf(&b, "<artifact path=%q>\n%s\n</artifact>\n", name, val)
		}
	}
	return b.String()
}

func setupRealBuilderEnv(t *testing.T) (*Agent, *RunStore) {
	t.Helper()
	restore := config.SetDir(t.TempDir())
	t.Cleanup(restore)

	ag, err := Load("builder")
	if err != nil {
		t.Fatalf("Load(builder): %v", err)
	}
	run, err := OpenRunStore("builder")
	if err != nil {
		t.Fatalf("OpenRunStore: %v", err)
	}
	return ag, run
}

func fakeRetrieverOK() ChunkRetrieverFunc {
	return func(_ context.Context, _ []rag.QuerySuggestion, _ rag.Filters) ([]rag.Chunk, error) {
		return []rag.Chunk{
			{
				ChunkID:       "bgp-1",
				SourceURL:     "bgp.rst",
				SectionPath:   "BGP Router Configuration",
				ParentContent: "router bgp ASN\n bgp router-id A.B.C.D",
			},
		}, nil
	}
}

func fakeDaemonOK() DaemonValidatorFunc {
	return func(_ context.Context, _ string, _ validate.Options) (*validate.Report, error) {
		return &validate.Report{Pass: true, Mode: validate.ModeDaemon}, nil
	}
}

func TestWalkerHappyPathWithoutQuestions(t *testing.T) {
	ag, run := setupRealBuilderEnv(t)
	var stagesVisited []string

	callNum := 0
	llm := func(_ context.Context, msgs []StageMessage) (StageLLMResponse, error) {
		callNum++
		sys := msgs[0].Content
		switch {
		case strings.Contains(sys, "# Intent"):
			return StageLLMResponse{
				Text:  wrapArtifacts(map[string]string{"brief.json": testBriefComplete, "questions.md": ""}),
				Usage: makeUsage(1000, 200),
			}, nil
		case strings.Contains(sys, "# Plan"):
			return StageLLMResponse{
				Text:  wrapArtifacts(map[string]string{"plan.md": testPlanClean, "example.md": testExampleValid}),
				Usage: makeUsage(2500, 400),
			}, nil
		case strings.Contains(sys, "# Render"):
			return StageLLMResponse{
				Text:  wrapArtifacts(map[string]string{"frr.conf": testFRRClean}),
				Usage: makeUsage(3200, 350),
			}, nil
		case strings.Contains(sys, "# Review"):
			return StageLLMResponse{
				Text:  wrapArtifacts(map[string]string{"review.md": testReviewValid, "README.md": testReadmeValid}),
				Usage: makeUsage(2100, 300),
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
		OnStage: func(name string) {
			stagesVisited = append(stagesVisited, name)
		},
	})
	if err != nil {
		t.Fatalf("NewWalker: %v", err)
	}

	// Turno 1: Start -> 01-intent (sem perguntas) -> 02-evidence -> pausa em 03-plan.
	res1, err := w.Start(context.Background(), StartRequest{
		ConversationID: "conv-1",
		Tech:           "bgp",
		Request:        "Configurar eBGP no R1-EDGE com Upstream-ISP",
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if res1.Status != RunStatusAwaitingApproval || res1.Checkpoint != StagePlan {
		t.Fatalf("Start status=%q checkpoint=%q, want awaiting_approval/03-plan", res1.Status, res1.Checkpoint)
	}
	if res1.SecurityWarning {
		t.Errorf("não esperava SecurityWarning em plano limpo")
	}
	if !strings.Contains(res1.Message, "## Blocks") || !strings.Contains(res1.Message, "ebgp-peer.md") {
		t.Errorf("mensagem de checkpoint 03-plan incompleta: %s", res1.Message)
	}
	if res1.Usage.InputTokens != 3500 || res1.Usage.OutputTokens != 600 || !res1.Usage.JSON.InputTokens.Valid() {
		t.Errorf("res1.Usage = %+v (Valid=%v)", res1.Usage, res1.Usage.JSON.InputTokens.Valid())
	}
	if res1.ContextPeak != 2500 {
		t.Errorf("res1.ContextPeak = %d, want 2500", res1.ContextPeak)
	}

	// Turno 2: Aprovação -> 04-render -> 05-validate -> 06-review -> completed.
	res2, err := w.Resume(context.Background(), ResumeRequest{Action: ResumeActionApprove})
	if err != nil {
		t.Fatalf("Resume(approve): %v", err)
	}
	if res2.Status != RunStatusCompleted || res2.Checkpoint != "" {
		t.Fatalf("Resume status=%q checkpoint=%q, want completed/\"\"", res2.Status, res2.Checkpoint)
	}
	if strings.TrimSpace(res2.RenderedFiles["frr.conf"]) == "" {
		t.Errorf("RenderedFiles[frr.conf] vazio")
	}
	if !strings.Contains(res2.Review, "frr-reload.py --reload") {
		t.Errorf("Review sem comandos de operador: %s", res2.Review)
	}
	if res2.Usage.InputTokens != 5300 || res2.Usage.OutputTokens != 650 || !res2.Usage.JSON.TotalTokens.Valid() {
		t.Errorf("res2.Usage = %+v (TotalValid=%v)", res2.Usage, res2.Usage.JSON.TotalTokens.Valid())
	}
	if res2.ContextPeak != 3200 {
		t.Errorf("res2.ContextPeak = %d, want 3200", res2.ContextPeak)
	}

	wantStages := []string{StageIntent, StageEvidence, StagePlan, StageRender, StageValidate, StageReview}
	if !slices.Equal(stagesVisited, wantStages) {
		t.Errorf("OnStage order = %v, want %v", stagesVisited, wantStages)
	}
}

func TestWalkerIntentCheckpointAndResumePreservesOriginalRequest(t *testing.T) {
	ag, run := setupRealBuilderEnv(t)

	intentCalls := 0
	var secondIntentUserPrompt string

	llm := func(_ context.Context, msgs []StageMessage) (StageLLMResponse, error) {
		sys := msgs[0].Content
		usr := msgs[1].Content
		switch {
		case strings.Contains(sys, "# Intent"):
			intentCalls++
			if intentCalls == 1 {
				return StageLLMResponse{
					Text:  wrapArtifacts(map[string]string{"brief.json": testBriefIncomplete, "questions.md": testQuestionsMD}),
					Usage: makeUsage(900, 150),
				}, nil
			}
			secondIntentUserPrompt = usr
			return StageLLMResponse{
				Text:  wrapArtifacts(map[string]string{"brief.json": testBriefComplete, "questions.md": ""}),
				Usage: makeUsage(1100, 180),
			}, nil
		case strings.Contains(sys, "# Plan"):
			return StageLLMResponse{
				Text:  wrapArtifacts(map[string]string{"plan.md": testPlanClean, "example.md": testExampleValid}),
				Usage: makeUsage(1500, 200),
			}, nil
		default:
			return StageLLMResponse{}, fmt.Errorf("stage inesperado")
		}
	}

	w, err := NewWalker(WalkerConfig{
		Agent:     ag,
		Run:       run,
		LLM:       llm,
		Retriever: fakeRetrieverOK(),
	})
	if err != nil {
		t.Fatalf("NewWalker: %v", err)
	}

	origReq := "Quero configurar eBGP no R1-EDGE com Upstream-ISP anunciando 203.0.113.0/24"
	res1, err := w.Start(context.Background(), StartRequest{
		ConversationID: "conv-intent",
		Tech:           "bgp",
		Request:        origReq,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if res1.Status != RunStatusAwaitingAnswers || res1.Checkpoint != StageIntent {
		t.Fatalf("status=%q checkpoint=%q, want awaiting_answers/01-intent", res1.Status, res1.Checkpoint)
	}
	if !strings.Contains(res1.Message, "Upstream-ISP") {
		t.Errorf("questions.md não apresentado: %s", res1.Message)
	}

	// Retoma respondendo às perguntas.
	res2, err := w.Resume(context.Background(), ResumeRequest{
		Action:  ResumeActionAnswer,
		Message: "AS do Upstream-ISP é 65200, IP 198.51.100.2, router-id 10.255.0.1, interface eth0.",
	})
	if err != nil {
		t.Fatalf("Resume(answer): %v", err)
	}
	if res2.Status != RunStatusAwaitingApproval || res2.Checkpoint != StagePlan {
		t.Fatalf("após respostas: status=%q checkpoint=%q, want awaiting_approval/03-plan", res2.Status, res2.Checkpoint)
	}
	// Verifica preservação do pedido original + inputs Resume only (brief.json e questions.md) + respostas.
	for _, want := range []string{origReq, "Resume only: brief.json", "Resume only: questions.md", "198.51.100.2"} {
		if !strings.Contains(secondIntentUserPrompt, want) {
			t.Errorf("retomada de 01-intent não incluiu %q no UserPrompt", want)
		}
	}
	if res2.State.OriginalRequest != origReq {
		t.Errorf("OriginalRequest alterado: %q", res2.State.OriginalRequest)
	}
}

func TestWalkerPlanManualEditAndChatRevision(t *testing.T) {
	ag, run := setupRealBuilderEnv(t)

	planCalls := 0
	var reviseUserPrompt string
	var renderSystemPrompt string
	var renderUserPrompt string

	llm := func(_ context.Context, msgs []StageMessage) (StageLLMResponse, error) {
		sys := msgs[0].Content
		usr := msgs[1].Content
		switch {
		case strings.Contains(sys, "# Intent"):
			return StageLLMResponse{
				Text: wrapArtifacts(map[string]string{"brief.json": testBriefComplete, "questions.md": ""}),
			}, nil
		case strings.Contains(sys, "# Plan"):
			planCalls++
			if planCalls == 2 {
				reviseUserPrompt = usr
				revised := strings.ReplaceAll(testPlanClean, "configuração eBGP do roteador R1-EDGE.", "configuração eBGP do roteador R1-EDGE (revisado via chat).")
				return StageLLMResponse{
					Text: wrapArtifacts(map[string]string{"plan.md": revised, "example.md": testExampleValid}),
				}, nil
			}
			return StageLLMResponse{
				Text: wrapArtifacts(map[string]string{"plan.md": testPlanClean, "example.md": testExampleValid}),
			}, nil
		case strings.Contains(sys, "# Render"):
			renderSystemPrompt = sys
			renderUserPrompt = usr
			return StageLLMResponse{
				Text: wrapArtifacts(map[string]string{"frr.conf": testFRRClean}),
			}, nil
		case strings.Contains(sys, "# Review"):
			return StageLLMResponse{
				Text: wrapArtifacts(map[string]string{"review.md": testReviewValid, "README.md": testReadmeValid}),
			}, nil
		default:
			return StageLLMResponse{}, fmt.Errorf("stage inesperado")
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

	if _, err := w.Start(context.Background(), StartRequest{Tech: "bgp", Request: "eBGP R1-EDGE"}); err != nil {
		t.Fatalf("Start: %v", err)
	}

	// 1. Revisão via chat no Checkpoint 03-plan.
	revRes, err := w.Resume(context.Background(), ResumeRequest{
		Action:  ResumeActionRevise,
		Message: "Deixe explícito que foi revisado via chat.",
	})
	if err != nil {
		t.Fatalf("Resume(revise): %v", err)
	}
	if revRes.Status != RunStatusAwaitingApproval || revRes.Checkpoint != StagePlan {
		t.Fatalf("revise status=%q checkpoint=%q, want awaiting_approval/03-plan", revRes.Status, revRes.Checkpoint)
	}
	for _, want := range []string{"Resume only: plan.md", "Resume only: example.md", "revisado via chat"} {
		if !strings.Contains(reviseUserPrompt, want) {
			t.Errorf("03-plan revise UserPrompt não incluiu %q", want)
		}
	}

	// 2. Edição humana direta de plan.md e example.md no disco antes da aprovação.
	editedPlan := strings.ReplaceAll(testPlanClean, "Cabeçalho do roteador R1-EDGE", "Cabeçalho EDITADO-PELO-HUMANO do roteador R1-EDGE")
	if _, err := run.WriteArtifact(StagePlan, "plan.md", []byte(editedPlan)); err != nil {
		t.Fatalf("WriteArtifact(plan.md): %v", err)
	}
	// Muda example.md para outro exemplo válido do pack bgp (ou none).
	if _, err := run.WriteArtifact(StagePlan, "example.md", []byte("none\nwhy: humano optou por renderizar sem exemplo\n")); err != nil {
		t.Fatalf("WriteArtifact(example.md): %v", err)
	}

	// 3. Aprovação: 04-render deve consumir o plan.md editado no disco e continuar sem exemplo.
	finRes, err := w.Resume(context.Background(), ResumeRequest{Action: ResumeActionApprove})
	if err != nil {
		t.Fatalf("Resume(approve): %v", err)
	}
	if finRes.Status != RunStatusCompleted {
		t.Fatalf("status=%q, want completed", finRes.Status)
	}
	if !strings.Contains(renderUserPrompt, "EDITADO-PELO-HUMANO") {
		t.Errorf("04-render não leu a edição humana de plan.md no disco")
	}
	if strings.Contains(renderSystemPrompt, "ebgp-peer.md") {
		t.Errorf("04-render não deveria carregar ebgp-peer.md quando example.md foi editado para 'none'")
	}
}

func TestWalkerInvalidExampleStopsAndListsValidNames(t *testing.T) {
	ag, run := setupRealBuilderEnv(t)

	renderCalled := false
	llm := func(_ context.Context, msgs []StageMessage) (StageLLMResponse, error) {
		sys := msgs[0].Content
		switch {
		case strings.Contains(sys, "# Intent"):
			return StageLLMResponse{Text: wrapArtifacts(map[string]string{"brief.json": testBriefComplete, "questions.md": ""})}, nil
		case strings.Contains(sys, "# Plan"):
			return StageLLMResponse{Text: wrapArtifacts(map[string]string{"plan.md": testPlanClean, "example.md": testExampleValid})}, nil
		case strings.Contains(sys, "# Render"):
			renderCalled = true
			return StageLLMResponse{Text: wrapArtifacts(map[string]string{"frr.conf": testFRRClean})}, nil
		default:
			return StageLLMResponse{}, fmt.Errorf("inesperado")
		}
	}

	w, err := NewWalker(WalkerConfig{
		Agent:     ag,
		Run:       run,
		LLM:       llm,
		Retriever: fakeRetrieverOK(),
	})
	if err != nil {
		t.Fatalf("NewWalker: %v", err)
	}
	if _, err := w.Start(context.Background(), StartRequest{Tech: "bgp", Request: "eBGP"}); err != nil {
		t.Fatalf("Start: %v", err)
	}

	// Humano edita example.md no disco para um arquivo inexistente.
	if _, err := run.WriteArtifact(StagePlan, "example.md", []byte("inexistente.md\nwhy: erro manual\n")); err != nil {
		t.Fatalf("WriteArtifact: %v", err)
	}

	_, err = w.Resume(context.Background(), ResumeRequest{Action: ResumeActionApprove})
	if !errors.Is(err, ErrInvalidNamedSelection) {
		t.Fatalf("err = %v, want ErrInvalidNamedSelection", err)
	}
	if !strings.Contains(err.Error(), "ebgp-peer.md") {
		t.Errorf("erro deveria listar nomes válidos (ebgp-peer.md): %v", err)
	}
	if renderCalled {
		t.Errorf("04-render não deveria ser chamado com example.md inválido")
	}

	// Run deve continuar pausada em 03-plan para permitir correção.
	st, err := run.LoadState()
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	if st.Status != RunStatusAwaitingApproval || st.Checkpoint != StagePlan {
		t.Errorf("estado após erro em example.md = %q/%q, want awaiting_approval/03-plan", st.Status, st.Checkpoint)
	}
}

func TestWalkerSecurityWarningBannerOnDoctrineRegression(t *testing.T) {
	ag, run := setupRealBuilderEnv(t)

	llm := func(_ context.Context, msgs []StageMessage) (StageLLMResponse, error) {
		sys := msgs[0].Content
		if strings.Contains(sys, "# Intent") {
			return StageLLMResponse{Text: wrapArtifacts(map[string]string{"brief.json": testBriefComplete, "questions.md": ""})}, nil
		}
		return StageLLMResponse{Text: wrapArtifacts(map[string]string{"plan.md": testPlanRegression, "example.md": testExampleValid})}, nil
	}

	w, err := NewWalker(WalkerConfig{
		Agent:     ag,
		Run:       run,
		LLM:       llm,
		Retriever: fakeRetrieverOK(),
	})
	if err != nil {
		t.Fatalf("NewWalker: %v", err)
	}

	res, err := w.Start(context.Background(), StartRequest{Tech: "bgp", Request: "eBGP sem autenticação"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if !res.SecurityWarning {
		t.Errorf("esperava SecurityWarning=true")
	}
	if !strings.Contains(res.Message, "SECURITY WARNING") {
		t.Errorf("esperava banner SECURITY WARNING na apresentação do Checkpoint 03-plan: %s", res.Message)
	}
}

func TestWalkerFormatRetryRecoversAndExhausts(t *testing.T) {
	t.Run("recupera na 3ª tentativa após erro de envelope e auditoria", func(t *testing.T) {
		ag, run := setupRealBuilderEnv(t)
		intentAttempts := 0

		llm := func(_ context.Context, msgs []StageMessage) (StageLLMResponse, error) {
			sys := msgs[0].Content
			if strings.Contains(sys, "# Intent") {
				intentAttempts++
				switch intentAttempts {
				case 1:
					// Erro de envelope (sem tags).
					return StageLLMResponse{Text: "Aqui está o briefing sem tags.", Usage: makeUsage(500, 50)}, nil
				case 2:
					// Envelope válido, mas falha auditoria mecânica (objective vazio).
					return StageLLMResponse{
						Text:  wrapArtifacts(map[string]string{"brief.json": `{"objective":"","devices":[{"label":"R1"}],"sessions":[],"known_facts":[],"assumptions":[]}`, "questions.md": ""}),
						Usage: makeUsage(700, 80),
					}, nil
				default:
					// Verifica que o erro da tentativa anterior foi devolvido ao modelo.
					lastUser := msgs[len(msgs)-1].Content
					if !strings.Contains(lastUser, "objective") {
						t.Errorf("prompt corretivo não trouxe erro de auditoria: %s", lastUser)
					}
					return StageLLMResponse{
						Text:  wrapArtifacts(map[string]string{"brief.json": testBriefIncomplete, "questions.md": testQuestionsMD}),
						Usage: makeUsage(900, 120),
					}, nil
				}
			}
			return StageLLMResponse{}, fmt.Errorf("inesperado")
		}

		w, err := NewWalker(WalkerConfig{Agent: ag, Run: run, LLM: llm})
		if err != nil {
			t.Fatalf("NewWalker: %v", err)
		}

		res, err := w.Start(context.Background(), StartRequest{Tech: "bgp", Request: "eBGP"})
		if err != nil {
			t.Fatalf("Start deveria recuperar na 3ª tentativa: %v", err)
		}
		if intentAttempts != 3 {
			t.Errorf("intentAttempts = %d, want 3", intentAttempts)
		}
		if res.Status != RunStatusAwaitingAnswers {
			t.Errorf("status = %q, want awaiting_answers", res.Status)
		}
		if res.Usage.InputTokens != 2100 || res.ContextPeak != 900 {
			t.Errorf("Usage=%+v ContextPeak=%d, want Input=2100 Peak=900", res.Usage, res.ContextPeak)
		}
	})

	t.Run("falha explicitamente após esgotar 3 tentativas sem gravar artefatos", func(t *testing.T) {
		ag, run := setupRealBuilderEnv(t)
		attempts := 0

		llm := func(_ context.Context, _ []StageMessage) (StageLLMResponse, error) {
			attempts++
			return StageLLMResponse{Text: "resposta inválida sem envelope"}, nil
		}

		w, err := NewWalker(WalkerConfig{Agent: ag, Run: run, LLM: llm})
		if err != nil {
			t.Fatalf("NewWalker: %v", err)
		}

		_, err = w.Start(context.Background(), StartRequest{Tech: "bgp", Request: "eBGP"})
		if !errors.Is(err, ErrStageFailed) || !errors.Is(err, ErrEnvelopeParse) {
			t.Fatalf("err = %v, want ErrStageFailed wrapping ErrEnvelopeParse", err)
		}
		if attempts != DefaultMaxFormatAttempts {
			t.Errorf("attempts = %d, want %d", attempts, DefaultMaxFormatAttempts)
		}
		if run.HasArtifact(StageIntent, "brief.json") {
			t.Errorf("não deveria gravar brief.json após falha de envelope")
		}
	})
}

func TestWalkerRenderValidateRetryLoopFixesOnSecondPass(t *testing.T) {
	ag, run := setupRealBuilderEnv(t)

	renderCalls := 0
	var secondRenderUserPrompt string

	llm := func(_ context.Context, msgs []StageMessage) (StageLLMResponse, error) {
		sys := msgs[0].Content
		usr := msgs[1].Content
		switch {
		case strings.Contains(sys, "# Intent"):
			return StageLLMResponse{Text: wrapArtifacts(map[string]string{"brief.json": testBriefComplete, "questions.md": ""})}, nil
		case strings.Contains(sys, "# Plan"):
			return StageLLMResponse{Text: wrapArtifacts(map[string]string{"plan.md": testPlanClean, "example.md": testExampleValid})}, nil
		case strings.Contains(sys, "# Render"):
			renderCalls++
			if renderCalls == 1 {
				// Emite frr.conf com prefix-list inexistente -> falha no 05-validate!
				return StageLLMResponse{Text: wrapArtifacts(map[string]string{"frr.conf": testFRRDanglingRef})}, nil
			}
			secondRenderUserPrompt = usr
			return StageLLMResponse{Text: wrapArtifacts(map[string]string{"frr.conf": testFRRClean})}, nil
		case strings.Contains(sys, "# Review"):
			return StageLLMResponse{Text: wrapArtifacts(map[string]string{"review.md": testReviewValid, "README.md": testReadmeValid})}, nil
		default:
			return StageLLMResponse{}, fmt.Errorf("inesperado")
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

	if _, err := w.Start(context.Background(), StartRequest{Tech: "bgp", Request: "eBGP"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	res, err := w.Resume(context.Background(), ResumeRequest{Action: ResumeActionApprove})
	if err != nil {
		t.Fatalf("Resume(approve): %v", err)
	}
	if res.Status != RunStatusCompleted {
		t.Fatalf("status = %q, want completed", res.Status)
	}
	if renderCalls != 2 {
		t.Errorf("renderCalls = %d, want 2", renderCalls)
	}
	if res.State.RenderRetries != 1 {
		t.Errorf("RenderRetries = %d, want 1", res.State.RenderRetries)
	}
	// Verifica que Retry only injetou artefatos anteriores do dispositivo alvo e findings[] de report.json.
	for _, want := range []string{"Retry only: previous artifacts for this target device", "MISSING-OUT", "static.dangling_ref"} {
		if !strings.Contains(secondRenderUserPrompt, want) {
			t.Errorf("2ª passagem de 04-render não recebeu %q no UserPrompt", want)
		}
	}
}

func TestWalkerRenderValidateStopsAfterThirdFailureAndResetsAfterPlanRevise(t *testing.T) {
	ag, run := setupRealBuilderEnv(t)

	renderCalls := 0
	reviewCalled := false
	failRender := true

	llm := func(_ context.Context, msgs []StageMessage) (StageLLMResponse, error) {
		sys := msgs[0].Content
		switch {
		case strings.Contains(sys, "# Intent"):
			return StageLLMResponse{Text: wrapArtifacts(map[string]string{"brief.json": testBriefComplete, "questions.md": ""})}, nil
		case strings.Contains(sys, "# Plan"):
			return StageLLMResponse{Text: wrapArtifacts(map[string]string{"plan.md": testPlanClean, "example.md": testExampleValid})}, nil
		case strings.Contains(sys, "# Render"):
			renderCalls++
			if failRender {
				return StageLLMResponse{Text: wrapArtifacts(map[string]string{"frr.conf": testFRRDanglingRef})}, nil
			}
			return StageLLMResponse{Text: wrapArtifacts(map[string]string{"frr.conf": testFRRClean})}, nil
		case strings.Contains(sys, "# Review"):
			reviewCalled = true
			return StageLLMResponse{Text: wrapArtifacts(map[string]string{"review.md": testReviewValid, "README.md": testReadmeValid})}, nil
		default:
			return StageLLMResponse{}, fmt.Errorf("inesperado")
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

	if _, err := w.Start(context.Background(), StartRequest{Tech: "bgp", Request: "eBGP"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	res, err := w.Resume(context.Background(), ResumeRequest{Action: ResumeActionApprove})
	if err != nil {
		t.Fatalf("Resume(approve): %v", err)
	}
	if res.Status != RunStatusFailedValidation {
		t.Fatalf("status = %q, want failed_validation", res.Status)
	}
	if renderCalls != 3 {
		t.Errorf("renderCalls = %d, want 3 (inicial + 2 round-trips)", renderCalls)
	}
	if reviewCalled {
		t.Errorf("06-review não deve rodar quando 05-validate reprova 3 vezes")
	}
	if !strings.Contains(res.Message, "03-plan") || !strings.Contains(res.Message, "static.dangling_ref") {
		t.Errorf("mensagem de falha persistente deve apontar 03-plan e achados: %s", res.Message)
	}
	if res.State.RenderRetries != 2 {
		t.Errorf("RenderRetries = %d, want 2", res.State.RenderRetries)
	}

	// Revisar 03-plan reinicia o contador de retries e permite concluir.
	revRes, err := w.Resume(context.Background(), ResumeRequest{
		Action:  ResumeActionRevise,
		Message: "Incluir explicitamente a prefix-list OWN-OUT no plano.",
	})
	if err != nil {
		t.Fatalf("Resume(revise from failed_validation): %v", err)
	}
	if revRes.Status != RunStatusAwaitingApproval || revRes.State.RenderRetries != 0 {
		t.Fatalf("após revise: status=%q retries=%d, want awaiting_approval/0", revRes.Status, revRes.State.RenderRetries)
	}

	failRender = false
	okRes, err := w.Resume(context.Background(), ResumeRequest{Action: ResumeActionApprove})
	if err != nil {
		t.Fatalf("Resume(approve after revise): %v", err)
	}
	if okRes.Status != RunStatusCompleted || !reviewCalled {
		t.Fatalf("esperava conclusão após revisão de 03-plan; status=%q reviewCalled=%v", okRes.Status, reviewCalled)
	}
}

func TestWalkerPropagatesEvidenceAndValidateDegradationWarningsAndUsage(t *testing.T) {
	ag, run := setupRealBuilderEnv(t)

	var reviewUserPrompt string
	llm := func(_ context.Context, msgs []StageMessage) (StageLLMResponse, error) {
		sys := msgs[0].Content
		usr := msgs[1].Content
		switch {
		case strings.Contains(sys, "# Intent"):
			return StageLLMResponse{
				Text:  wrapArtifacts(map[string]string{"brief.json": testBriefComplete, "questions.md": ""}),
				Usage: makeUsage(800, 100),
			}, nil
		case strings.Contains(sys, "# Plan"):
			return StageLLMResponse{
				Text:  wrapArtifacts(map[string]string{"plan.md": testPlanClean, "example.md": testExampleValid}),
				Usage: makeUsage(1600, 200),
			}, nil
		case strings.Contains(sys, "# Render"):
			return StageLLMResponse{
				Text:  wrapArtifacts(map[string]string{"frr.conf": testFRRClean}),
				Usage: makeUsage(2400, 300),
			}, nil
		case strings.Contains(sys, "# Review"):
			reviewUserPrompt = usr
			return StageLLMResponse{
				Text:  wrapArtifacts(map[string]string{"review.md": testReviewValid, "README.md": testReadmeDegraded}),
				Usage: makeUsage(1900, 250),
			}, nil
		default:
			return StageLLMResponse{}, fmt.Errorf("inesperado")
		}
	}

	w, err := NewWalker(WalkerConfig{
		Agent: ag,
		Run:   run,
		LLM:   llm,
		Retriever: func(_ context.Context, _ []rag.QuerySuggestion, _ rag.Filters) ([]rag.Chunk, error) {
			return nil, errors.New("postgres offline")
		},
		DaemonValidator: func(_ context.Context, _ string, _ validate.Options) (*validate.Report, error) {
			return nil, container.ErrRuntimeUnavailable
		},
	})
	if err != nil {
		t.Fatalf("NewWalker: %v", err)
	}

	res1, err := w.Start(context.Background(), StartRequest{Tech: "bgp", Request: "eBGP"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if !containsSubstring(res1.Warnings, StageEvidence) {
		t.Errorf("esperava aviso de degradação de 02-evidence em res1.Warnings, obteve %v", res1.Warnings)
	}
	if !res1.Usage.JSON.InputTokens.Valid() || res1.Usage.TotalTokens != 2700 || res1.ContextPeak != 1600 {
		t.Errorf("res1 usage/peak incorreto: usage=%+v peak=%d", res1.Usage, res1.ContextPeak)
	}

	res2, err := w.Resume(context.Background(), ResumeRequest{Action: ResumeActionApprove})
	if err != nil {
		t.Fatalf("Resume(approve): %v", err)
	}
	if res2.Status != RunStatusCompleted {
		t.Fatalf("status=%q, want completed", res2.Status)
	}
	if !containsSubstring(res2.Warnings, StageValidate) {
		t.Errorf("esperava aviso de degradação de 05-validate em res2.Warnings, obteve %v", res2.Warnings)
	}
	if res2.ValidationReport == nil || !res2.ValidationReport.Degraded || res2.ValidationReport.Mode != ValidateModeStatic {
		t.Errorf("ValidationReport = %+v, want degraded static", res2.ValidationReport)
	}
	if !strings.Contains(reviewUserPrompt, `"degraded": true`) {
		t.Errorf("06-review deveria receber degraded=true em UserPrompt: %s", reviewUserPrompt)
	}
	if !res2.Usage.JSON.InputTokens.Valid() || !res2.Usage.JSON.OutputTokens.Valid() || !res2.Usage.JSON.TotalTokens.Valid() {
		t.Errorf("res2.Usage perdeu flags JSON.*.Valid")
	}
	if res2.Usage.InputTokens != 4300 || res2.Usage.OutputTokens != 550 || res2.Usage.TotalTokens != 4850 || res2.ContextPeak != 2400 {
		t.Errorf("res2 usage=%+v peak=%d", res2.Usage, res2.ContextPeak)
	}
}

func TestWalkerContextCancellationAndCancelAction(t *testing.T) {
	t.Run("cancelamento via context.Cancel no meio da travessia", func(t *testing.T) {
		ag, run := setupRealBuilderEnv(t)
		ctx, cancel := context.WithCancel(context.Background())

		llm := func(_ context.Context, msgs []StageMessage) (StageLLMResponse, error) {
			if strings.Contains(msgs[0].Content, "# Intent") {
				// Cancela o contexto logo após 01-intent antes de 03-plan rodar.
				cancel()
				return StageLLMResponse{
					Text:  wrapArtifacts(map[string]string{"brief.json": testBriefComplete, "questions.md": ""}),
					Usage: makeUsage(400, 50),
				}, nil
			}
			t.Errorf("03-plan não deveria ser chamado após cancel()")
			return StageLLMResponse{}, context.Canceled
		}

		w, err := NewWalker(WalkerConfig{
			Agent:     ag,
			Run:       run,
			LLM:       llm,
			Retriever: fakeRetrieverOK(),
		})
		if err != nil {
			t.Fatalf("NewWalker: %v", err)
		}

		res, err := w.Start(ctx, StartRequest{Tech: "bgp", Request: "eBGP"})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		// Telemetria acumulada até o cancelamento é preservada.
		if res == nil || res.Usage.InputTokens != 400 {
			t.Errorf("esperava uso parcial preservado (400), obteve %+v", res)
		}
	})

	t.Run("ResumeActionCancel e tech pack desconhecido", func(t *testing.T) {
		ag, run := setupRealBuilderEnv(t)
		llm := func(_ context.Context, _ []StageMessage) (StageLLMResponse, error) {
			return StageLLMResponse{Text: wrapArtifacts(map[string]string{"brief.json": testBriefIncomplete, "questions.md": testQuestionsMD})}, nil
		}
		w, err := NewWalker(WalkerConfig{Agent: ag, Run: run, LLM: llm})
		if err != nil {
			t.Fatalf("NewWalker: %v", err)
		}

		if _, err := w.Start(context.Background(), StartRequest{Tech: "babel", Request: "babel"}); !errors.Is(err, ErrUnknownTechPack) {
			t.Fatalf("err = %v, want ErrUnknownTechPack", err)
		}

		if _, err := w.Start(context.Background(), StartRequest{Tech: "bgp", Request: "eBGP"}); err != nil {
			t.Fatalf("Start: %v", err)
		}
		cRes, err := w.Resume(context.Background(), ResumeRequest{Action: ResumeActionCancel})
		if err != nil {
			t.Fatalf("Resume(cancel): %v", err)
		}
		if cRes.Status != RunStatusCancelled {
			t.Fatalf("status = %q, want cancelled", cRes.Status)
		}
	})
}

func TestWalkerPreservesConversationAndMultiRoundIntentHistory(t *testing.T) {
	ag, run := setupRealBuilderEnv(t)

	var intentTurns []string
	var planTurns []string
	intentCalls := 0
	planCalls := 0

	llm := func(_ context.Context, msgs []StageMessage) (StageLLMResponse, error) {
		sys := msgs[0].Content
		usr := msgs[1].Content
		switch {
		case strings.Contains(sys, "# Intent"):
			intentCalls++
			intentTurns = append(intentTurns, usr)
			switch intentCalls {
			case 1:
				return StageLLMResponse{
					Text: wrapArtifacts(map[string]string{
						"brief.json":   testBriefIncomplete,
						"questions.md": "Qual o AS e o IP do peer Upstream-ISP?\nwhy: necessário em 04-render.",
					}),
					Usage: makeUsage(300, 60),
				}, nil
			case 2:
				return StageLLMResponse{
					Text: wrapArtifacts(map[string]string{
						"brief.json":   testBriefIncomplete,
						"questions.md": "Qual o router-id do R1-EDGE?\nwhy: necessário em 04-render.",
					}),
					Usage: makeUsage(400, 60),
				}, nil
			default:
				return StageLLMResponse{
					Text: wrapArtifacts(map[string]string{
						"brief.json":   testBriefComplete,
						"questions.md": "",
					}),
					Usage: makeUsage(450, 60),
				}, nil
			}
		case strings.Contains(sys, "# Plan"):
			planCalls++
			planTurns = append(planTurns, usr)
			return StageLLMResponse{
				Text: wrapArtifacts(map[string]string{
					"plan.md":    testPlanClean,
					"example.md": testExampleValid,
				}),
				Usage: makeUsage(600, 100),
			}, nil
		default:
			return StageLLMResponse{}, fmt.Errorf("stage inesperado")
		}
	}

	w, err := NewWalker(WalkerConfig{
		Agent:     ag,
		Run:       run,
		LLM:       llm,
		Retriever: fakeRetrieverOK(),
	})
	if err != nil {
		t.Fatalf("NewWalker: %v", err)
	}

	convHistory := "User: Tenho o roteador R1-EDGE no AS 65100 anunciando 203.0.113.0/24.\n\nAssistant: Certo, posso gerar a configuração quando quiser."
	res1, err := w.Start(context.Background(), StartRequest{
		ConversationID:      "conv-hist",
		Tech:                "bgp",
		Request:             "Gere a configuração BGP para o R1-EDGE.",
		ConversationContext: convHistory,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if res1.Status != RunStatusAwaitingAnswers {
		t.Fatalf("status = %q, want awaiting_answers", res1.Status)
	}
	if !strings.Contains(intentTurns[0], "R1-EDGE no AS 65100") || !strings.Contains(intentTurns[0], "203.0.113.0/24") {
		t.Errorf("01-intent inicial não recebeu ConversationContext: %s", intentTurns[0])
	}

	// Rodada 1 de respostas (ainda falta router-id).
	res2, err := w.Resume(context.Background(), ResumeRequest{
		Action:  ResumeActionAnswer,
		Message: "O peer Upstream-ISP está no AS 65200 e IP 198.51.100.2.",
	})
	if err != nil {
		t.Fatalf("Resume 1: %v", err)
	}
	if res2.Status != RunStatusAwaitingAnswers {
		t.Fatalf("status = %q, want awaiting_answers", res2.Status)
	}

	// Rodada 2 de respostas: deve receber ConversationContext + OriginalRequest + Rodada 1 + Rodada 2.
	res3, err := w.Resume(context.Background(), ResumeRequest{
		Action:  ResumeActionAnswer,
		Message: "Router-id 10.255.0.1.",
	})
	if err != nil {
		t.Fatalf("Resume 2: %v", err)
	}
	if res3.Status != RunStatusAwaitingApproval {
		t.Fatalf("status = %q, want awaiting_approval", res3.Status)
	}
	for _, want := range []string{
		"R1-EDGE no AS 65100",
		"Gere a configuração BGP para o R1-EDGE.",
		"AS 65200 e IP 198.51.100.2",
		"Router-id 10.255.0.1.",
	} {
		if !strings.Contains(intentTurns[2], want) {
			t.Errorf("01-intent rodada 2 perdeu %q:\n%s", want, intentTurns[2])
		}
	}

	// Duas revisões seguidas no 03-plan: a 2ª revisão deve preservar a 1ª revisão e respostas do 01-intent.
	if _, err := w.Resume(context.Background(), ResumeRequest{
		Action:  ResumeActionRevise,
		Message: "Adicione comentário explicando o ASN.",
	}); err != nil {
		t.Fatalf("Revise 1: %v", err)
	}
	if _, err := w.Resume(context.Background(), ResumeRequest{
		Action:  ResumeActionRevise,
		Message: "Use soft-reconfiguration inbound.",
	}); err != nil {
		t.Fatalf("Revise 2: %v", err)
	}
	if len(planTurns) != 3 {
		t.Fatalf("planTurns = %d, want 3", len(planTurns))
	}
	for _, want := range []string{
		"R1-EDGE no AS 65100",
		"AS 65200 e IP 198.51.100.2",
		"Adicione comentário explicando o ASN.",
		"Use soft-reconfiguration inbound.",
	} {
		if !strings.Contains(planTurns[2], want) {
			t.Errorf("03-plan 2ª revisão perdeu %q:\n%s", want, planTurns[2])
		}
	}

	// Estado persistido em run.json guarda o histórico acumulado.
	st, err := run.LoadState()
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	if st.ConversationContext != convHistory || len(st.IntentHistory) != 2 || len(st.RevisionHistory) != 2 {
		t.Errorf("RunState histórico incompleto: convCtx=%q intent=%d rev=%d",
			st.ConversationContext, len(st.IntentHistory), len(st.RevisionHistory))
	}
}

const (
	testMulti6Brief = `{
  "objective": "Configure 6-router BGP datacenter topology in AS 65001 with 2 external transits",
  "devices": [
    {"label": "RR1", "role": "route reflector", "platform": "FRR", "managed": true, "daemons": ["zebra", "bgpd", "bfdd"]},
    {"label": "RR2", "role": "route reflector", "platform": "FRR", "managed": true, "daemons": ["zebra", "bgpd", "bfdd"]},
    {"label": "LEAF1", "role": "leaf", "platform": "FRR", "managed": true, "daemons": ["zebra", "bgpd"]},
    {"label": "LEAF2", "role": "leaf", "platform": "FRR", "managed": true, "daemons": ["zebra", "bgpd"]},
    {"label": "LEAF3", "role": "leaf", "platform": "FRR", "managed": true, "daemons": ["zebra", "bgpd"]},
    {"label": "LEAF4", "role": "leaf", "platform": "FRR", "managed": true, "daemons": ["zebra", "bgpd"]},
    {"label": "Transit-A", "role": "external transit", "platform": "unknown", "managed": false, "daemons": []},
    {"label": "Transit-B", "role": "external transit", "platform": "unknown", "managed": false, "daemons": []}
  ],
  "sessions": [
    {"from": "RR1", "to": "LEAF1", "type": "iBGP"},
    {"from": "RR1", "to": "Transit-A", "type": "eBGP"}
  ],
  "known_facts": ["AS 65001"],
  "assumptions": ["FRR version unknown"]
}`

	testMulti6Plan = `## Files touched
- ` + "`rr1/frr.conf`" + ` — configuração BGP/BFD do RR1.
- ` + "`rr1/daemons`" + ` — habilita bgpd e bfdd no RR1.
- ` + "`rr2/frr.conf`" + ` — configuração BGP/BFD do RR2.
- ` + "`rr2/daemons`" + ` — habilita bgpd e bfdd no RR2.
- ` + "`leaf1/frr.conf`" + ` — configuração iBGP do LEAF1.
- ` + "`leaf2/frr.conf`" + ` — configuração iBGP do LEAF2.
- ` + "`leaf3/frr.conf`" + ` — configuração iBGP do LEAF3.
- ` + "`leaf4/frr.conf`" + ` — configuração iBGP do LEAF4.

## Daemons
zebra, bgpd e bfdd (nos RRs).

## Blocks
### rr1/frr.conf
- Router-ID 10.0.0.1, AS 65001, RR.

### rr2/frr.conf
- Router-ID 10.0.0.2, AS 65001, RR.

### leaf1/frr.conf
- Router-ID 10.0.1.1, AS 65001.

### leaf2/frr.conf
- Router-ID 10.0.1.2, AS 65001.

### leaf3/frr.conf
- Router-ID 10.0.1.3, AS 65001.

### leaf4/frr.conf
- Router-ID 10.0.1.4, AS 65001.

## Security posture
Sem regressões.

## Performance posture
BFD nos RRs.

## Rollback
Restaurar backups.

## Version notes
ASSUMPTION: FRR version unknown.`

	testMulti6Readme = `# Datacenter AS 65001

## Arquivos
- ` + "`rr1/frr.conf`" + `
- ` + "`rr1/daemons`" + `
- ` + "`rr2/frr.conf`" + `
- ` + "`rr2/daemons`" + `
- ` + "`leaf1/frr.conf`" + `
- ` + "`leaf2/frr.conf`" + `
- ` + "`leaf3/frr.conf`" + `
- ` + "`leaf4/frr.conf`" + `

## Operação
` + "```bash" + `
frr-reload.py --test /etc/frr/frr.conf
frr-reload.py --reload /etc/frr/frr.conf
` + "```"

	testMultiDaemons = "bgpd=yes\nbfdd=yes\n"
)

func extractTargetSlugFromPrompt(usr string) string {
	const prefix = "- Target FRR router slug: `"
	idx := strings.Index(usr, prefix)
	if idx < 0 {
		return ""
	}
	rest := usr[idx+len(prefix):]
	end := strings.Index(rest, "`")
	if end < 0 {
		return ""
	}
	return rest[:end]
}

func makeMultiDeviceFRR(slug string) string {
	return fmt.Sprintf(`frr defaults traditional
hostname %s
log syslog informational
!
router bgp 65001
 bgp router-id 10.0.0.1
!
`, strings.ToUpper(slug))
}

func TestWalkerMechanismAMultiDeviceSixRoutersAndAuthoritativeCollection(t *testing.T) {
	ag, run := setupRealBuilderEnv(t)

	var stagesVisited []string
	var renderSystemPrompts []string
	var renderedSlugs []string

	llm := func(ctx context.Context, msgs []StageMessage) (StageLLMResponse, error) {
		sys := msgs[0].Content
		usr := msgs[1].Content
		switch {
		case strings.Contains(sys, "# Intent"):
			return StageLLMResponse{
				Text:     wrapArtifacts(map[string]string{"brief.json": testMulti6Brief, "questions.md": ""}),
				Usage:    makeUsage(1000, 100),
				Thinking: []history.ThinkingSession{{Label: stageLabelFromContext(ctx), Content: "intent"}},
			}, nil
		case strings.Contains(sys, "# Plan"):
			return StageLLMResponse{
				Text:     wrapArtifacts(map[string]string{"plan.md": testMulti6Plan, "example.md": testExampleValid}),
				Usage:    makeUsage(2000, 200),
				Thinking: []history.ThinkingSession{{Label: stageLabelFromContext(ctx), Content: "plan"}},
			}, nil
		case strings.Contains(sys, "# Render"):
			slug := extractTargetSlugFromPrompt(usr)
			renderedSlugs = append(renderedSlugs, slug)
			renderSystemPrompts = append(renderSystemPrompts, sys)
			files := map[string]string{"frr.conf": makeMultiDeviceFRR(slug)}
			if slug == "rr1" || slug == "rr2" {
				files["daemons"] = testMultiDaemons
			}
			// Simula tolerância <own-slug>/ no rr2 para cobrir o caminho no Walker.
			if slug == "rr2" {
				files = map[string]string{
					"rr2/frr.conf": makeMultiDeviceFRR(slug),
					"rr2/daemons":  testMultiDaemons,
				}
			}
			return StageLLMResponse{
				Text:     wrapArtifacts(files),
				Usage:    makeUsage(1500, 150),
				Thinking: []history.ThinkingSession{{Label: stageLabelFromContext(ctx), Content: "render " + slug}},
			}, nil
		case strings.Contains(sys, "# Review"):
			// Injeta arquivo órfão em 04-render/ para provar coleta autoritativa.
			renderDir, _ := run.StageDir(StageRender)
			_ = os.WriteFile(filepath.Join(renderDir, "stray.conf"), []byte("junk"), 0o644)
			return StageLLMResponse{
				Text:     wrapArtifacts(map[string]string{"review.md": testReviewValid, "README.md": testMulti6Readme}),
				Usage:    makeUsage(1800, 180),
				Thinking: []history.ThinkingSession{{Label: stageLabelFromContext(ctx), Content: "review"}},
			}, nil
		default:
			return StageLLMResponse{}, fmt.Errorf("prompt inesperado")
		}
	}

	w, err := NewWalker(WalkerConfig{
		Agent:           ag,
		Run:             run,
		LLM:             llm,
		Retriever:       fakeRetrieverOK(),
		DaemonValidator: fakeDaemonOK(),
		OnStage:         func(name string) { stagesVisited = append(stagesVisited, name) },
	})
	if err != nil {
		t.Fatalf("NewWalker: %v", err)
	}

	if _, err := w.Start(context.Background(), StartRequest{Tech: "bgp", Request: "DC 6 roteadores"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	res, err := w.Resume(context.Background(), ResumeRequest{Action: ResumeActionApprove})
	if err != nil {
		t.Fatalf("Resume(approve): %v", err)
	}
	if res.Status != RunStatusCompleted {
		t.Fatalf("status = %q, want completed", res.Status)
	}

	wantSlugs := []string{"rr1", "rr2", "leaf1", "leaf2", "leaf3", "leaf4"}
	if !slices.Equal(renderedSlugs, wantSlugs) {
		t.Errorf("renderedSlugs = %v, want %v", renderedSlugs, wantSlugs)
	}
	for i := 1; i < len(renderSystemPrompts); i++ {
		if renderSystemPrompts[i] != renderSystemPrompts[0] {
			t.Errorf("SystemPrompt divergiu entre dispositivo 0 e %d", i)
		}
	}

	wantOnStage := []string{
		StageIntent, StageEvidence, StagePlan,
		"04-render — rr1, 1/6",
		"04-render — rr2, 2/6",
		"04-render — leaf1, 3/6",
		"04-render — leaf2, 4/6",
		"04-render — leaf3, 5/6",
		"04-render — leaf4, 6/6",
		StageValidate, StageReview,
	}
	if !slices.Equal(stagesVisited, wantOnStage) {
		t.Errorf("OnStage = %v, want %v", stagesVisited, wantOnStage)
	}

	wantLabels := []string{
		"04-render (rr1)", "04-render (rr2)", "04-render (leaf1)",
		"04-render (leaf2)", "04-render (leaf3)", "04-render (leaf4)",
		StageReview,
	}
	var gotLabels []string
	for _, ts := range res.Thinking {
		gotLabels = append(gotLabels, ts.Label)
	}
	if !slices.Equal(gotLabels, wantLabels) {
		t.Errorf("Thinking labels = %v, want %v", gotLabels, wantLabels)
	}

	wantOrder := []string{
		"rr1/frr.conf", "rr1/daemons",
		"rr2/frr.conf", "rr2/daemons",
		"leaf1/frr.conf", "leaf2/frr.conf", "leaf3/frr.conf", "leaf4/frr.conf",
		"README.md",
	}
	if !slices.Equal(res.RenderedOrder, wantOrder) {
		t.Errorf("RenderedOrder = %v, want %v", res.RenderedOrder, wantOrder)
	}
	if _, hasStray := res.RenderedFiles["stray.conf"]; hasStray {
		t.Errorf("coleta autoritativa não deveria incluir stray.conf")
	}
	if len(res.RenderedFiles) != len(wantOrder) {
		t.Errorf("len(RenderedFiles) = %d, want %d", len(res.RenderedFiles), len(wantOrder))
	}
}

func TestWalkerSlidingWindowCapsMessagesAtFour(t *testing.T) {
	ag, run := setupRealBuilderEnv(t)

	var intentMsgCounts []int
	var renderMsgCounts []int

	llm := func(_ context.Context, msgs []StageMessage) (StageLLMResponse, error) {
		sys := msgs[0].Content
		switch {
		case strings.Contains(sys, "# Intent"):
			intentMsgCounts = append(intentMsgCounts, len(msgs))
			if len(intentMsgCounts) < 3 {
				return StageLLMResponse{Text: "sem envelope"}, nil
			}
			return StageLLMResponse{Text: wrapArtifacts(map[string]string{"brief.json": testBriefComplete, "questions.md": ""})}, nil
		case strings.Contains(sys, "# Plan"):
			return StageLLMResponse{Text: wrapArtifacts(map[string]string{"plan.md": testPlanClean, "example.md": testExampleValid})}, nil
		case strings.Contains(sys, "# Render"):
			renderMsgCounts = append(renderMsgCounts, len(msgs))
			if len(renderMsgCounts) < 3 {
				return StageLLMResponse{Text: "sem envelope no render"}, nil
			}
			return StageLLMResponse{Text: wrapArtifacts(map[string]string{"frr.conf": testFRRClean})}, nil
		case strings.Contains(sys, "# Review"):
			return StageLLMResponse{Text: wrapArtifacts(map[string]string{"review.md": testReviewValid, "README.md": testReadmeValid})}, nil
		default:
			return StageLLMResponse{}, fmt.Errorf("inesperado")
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

	if _, err := w.Start(context.Background(), StartRequest{Tech: "bgp", Request: "eBGP"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if _, err := w.Resume(context.Background(), ResumeRequest{Action: ResumeActionApprove}); err != nil {
		t.Fatalf("Resume: %v", err)
	}

	wantCounts := []int{2, 4, 4}
	if !slices.Equal(intentMsgCounts, wantCounts) {
		t.Errorf("executeLLMStage sliding window counts = %v, want %v", intentMsgCounts, wantCounts)
	}
	if !slices.Equal(renderMsgCounts, wantCounts) {
		t.Errorf("executeRenderDevice sliding window counts = %v, want %v", renderMsgCounts, wantCounts)
	}
}

func TestWalkerSurgicalRetryAndGlobalFallback(t *testing.T) {
	t.Run("re-renderiza apenas dispositivo com SeverityError e ignora warning-only", func(t *testing.T) {
		ag, run := setupRealBuilderEnv(t)

		renderCounts := map[string]int{}
		var leaf2RetryPrompt string
		var onStageEvents []string
		validatePassNum := 0

		llm := func(_ context.Context, msgs []StageMessage) (StageLLMResponse, error) {
			sys := msgs[0].Content
			usr := msgs[1].Content
			switch {
			case strings.Contains(sys, "# Intent"):
				return StageLLMResponse{Text: wrapArtifacts(map[string]string{"brief.json": testMulti6Brief, "questions.md": ""})}, nil
			case strings.Contains(sys, "# Plan"):
				return StageLLMResponse{Text: wrapArtifacts(map[string]string{"plan.md": testMulti6Plan, "example.md": testExampleValid})}, nil
			case strings.Contains(sys, "# Render"):
				slug := extractTargetSlugFromPrompt(usr)
				renderCounts[slug]++
				if slug == "leaf2" && renderCounts[slug] == 2 {
					leaf2RetryPrompt = usr
				}
				files := map[string]string{"frr.conf": makeMultiDeviceFRR(slug)}
				if slug == "rr1" || slug == "rr2" {
					files["daemons"] = testMultiDaemons
				}
				return StageLLMResponse{Text: wrapArtifacts(files)}, nil
			case strings.Contains(sys, "# Review"):
				return StageLLMResponse{Text: wrapArtifacts(map[string]string{"review.md": testReviewValid, "README.md": testMulti6Readme})}, nil
			default:
				return StageLLMResponse{}, fmt.Errorf("inesperado")
			}
		}

		valRunner := func(_ context.Context, r *RunStore, _ ValidateOptions) (*ValidateOutcome, error) {
			validatePassNum++
			if validatePassNum == 1 {
				rep := ValidationReport{
					Pass: false,
					Mode: ValidateModeStatic,
					Findings: []validate.Finding{
						{Severity: validate.SeverityWarning, File: "leaf1/frr.conf", Rule: "warn.only", Message: "aviso inofensivo"},
						{Severity: validate.SeverityError, File: "leaf2/frr.conf", Rule: "static.bad", Message: "erro no leaf2"},
					},
				}
				raw, _ := jsonMarshalHelper(rep)
				_, _ = r.WriteArtifact(StageValidate, "report.json", raw)
				return &ValidateOutcome{Report: rep}, nil
			}
			rep := ValidationReport{Pass: true, Mode: ValidateModeStatic}
			raw, _ := jsonMarshalHelper(rep)
			_, _ = r.WriteArtifact(StageValidate, "report.json", raw)
			return &ValidateOutcome{Report: rep}, nil
		}

		w, err := NewWalker(WalkerConfig{
			Agent:          ag,
			Run:            run,
			LLM:            llm,
			Retriever:      fakeRetrieverOK(),
			ValidateRunner: valRunner,
			OnStage:        func(name string) { onStageEvents = append(onStageEvents, name) },
		})
		if err != nil {
			t.Fatalf("NewWalker: %v", err)
		}
		if _, err := w.Start(context.Background(), StartRequest{Tech: "bgp", Request: "DC"}); err != nil {
			t.Fatalf("Start: %v", err)
		}
		res, err := w.Resume(context.Background(), ResumeRequest{Action: ResumeActionApprove})
		if err != nil {
			t.Fatalf("Resume: %v", err)
		}
		if res.Status != RunStatusCompleted {
			t.Fatalf("status = %q, want completed", res.Status)
		}
		for _, slug := range []string{"rr1", "rr2", "leaf1", "leaf3", "leaf4"} {
			if renderCounts[slug] != 1 {
				t.Errorf("dispositivo saudável %q foi renderizado %d vezes, want 1", slug, renderCounts[slug])
			}
		}
		if renderCounts["leaf2"] != 2 {
			t.Errorf("leaf2 renderCounts = %d, want 2", renderCounts["leaf2"])
		}
		if !strings.Contains(leaf2RetryPrompt, "static.bad") || strings.Contains(leaf2RetryPrompt, "warn.only") {
			t.Errorf("leaf2 retry prompt deveria conter apenas findings de leaf2:\n%s", leaf2RetryPrompt)
		}
		if !slices.Contains(onStageEvents, "04-render — leaf2, 1/1") {
			t.Errorf("OnStage não reportou progresso cirúrgico 1/1 para leaf2: %v", onStageEvents)
		}
	})

	t.Run("fallback para todos os dispositivos quando SeverityError tem File vazio", func(t *testing.T) {
		ag, run := setupRealBuilderEnv(t)
		renderCounts := map[string]int{}
		validatePassNum := 0

		llm := func(_ context.Context, msgs []StageMessage) (StageLLMResponse, error) {
			sys := msgs[0].Content
			usr := msgs[1].Content
			switch {
			case strings.Contains(sys, "# Intent"):
				return StageLLMResponse{Text: wrapArtifacts(map[string]string{"brief.json": testMulti6Brief, "questions.md": ""})}, nil
			case strings.Contains(sys, "# Plan"):
				return StageLLMResponse{Text: wrapArtifacts(map[string]string{"plan.md": testMulti6Plan, "example.md": testExampleValid})}, nil
			case strings.Contains(sys, "# Render"):
				slug := extractTargetSlugFromPrompt(usr)
				renderCounts[slug]++
				files := map[string]string{"frr.conf": makeMultiDeviceFRR(slug)}
				if slug == "rr1" || slug == "rr2" {
					files["daemons"] = testMultiDaemons
				}
				return StageLLMResponse{Text: wrapArtifacts(files)}, nil
			case strings.Contains(sys, "# Review"):
				return StageLLMResponse{Text: wrapArtifacts(map[string]string{"review.md": testReviewValid, "README.md": testMulti6Readme})}, nil
			default:
				return StageLLMResponse{}, fmt.Errorf("inesperado")
			}
		}

		valRunner := func(_ context.Context, r *RunStore, _ ValidateOptions) (*ValidateOutcome, error) {
			validatePassNum++
			if validatePassNum == 1 {
				rep := ValidationReport{
					Pass: false,
					Mode: ValidateModeStatic,
					Findings: []validate.Finding{
						{Severity: validate.SeverityError, File: "", Rule: "daemon.global", Message: "erro global sem arquivo"},
					},
				}
				raw, _ := jsonMarshalHelper(rep)
				_, _ = r.WriteArtifact(StageValidate, "report.json", raw)
				return &ValidateOutcome{Report: rep}, nil
			}
			rep := ValidationReport{Pass: true, Mode: ValidateModeStatic}
			raw, _ := jsonMarshalHelper(rep)
			_, _ = r.WriteArtifact(StageValidate, "report.json", raw)
			return &ValidateOutcome{Report: rep}, nil
		}

		w, err := NewWalker(WalkerConfig{
			Agent:          ag,
			Run:            run,
			LLM:            llm,
			Retriever:      fakeRetrieverOK(),
			ValidateRunner: valRunner,
		})
		if err != nil {
			t.Fatalf("NewWalker: %v", err)
		}
		if _, err := w.Start(context.Background(), StartRequest{Tech: "bgp", Request: "DC"}); err != nil {
			t.Fatalf("Start: %v", err)
		}
		res, err := w.Resume(context.Background(), ResumeRequest{Action: ResumeActionApprove})
		if err != nil {
			t.Fatalf("Resume: %v", err)
		}
		if res.Status != RunStatusCompleted {
			t.Fatalf("status = %q, want completed", res.Status)
		}
		for _, slug := range []string{"rr1", "rr2", "leaf1", "leaf2", "leaf3", "leaf4"} {
			if renderCounts[slug] != 2 {
				t.Errorf("fallback global deveria re-renderizar %q (2x), obteve %d", slug, renderCounts[slug])
			}
		}
	})
}

func jsonMarshalHelper(v any) ([]byte, error) {
	return json.MarshalIndent(v, "", "  ")
}

func TestWalkerFailedStageMetadataAndResumeActionRetryMatrix(t *testing.T) {
	// Testa falha + ResumeActionRetry em cada um dos 6 Stages (01..06) e recuperação de running órfão.
	stagesToFail := []struct {
		stage    string
		wantKind StageFailureKind
	}{
		{StageIntent, StageFailureLLM},
		{StageEvidence, StageFailureOperational},
		{StagePlan, StageFailureFormat},
		{StageRender, StageFailureAudit},
		{StageValidate, StageFailureOperational},
		{StageReview, StageFailureLLM},
	}

	for _, tc := range stagesToFail {
		t.Run("falha_e_retry_em_"+tc.stage, func(t *testing.T) {
			ag, run := setupRealBuilderEnv(t)
			failOnce := true
			intentCalls := 0
			evidenceCalls := 0
			planCalls := 0
			renderCalls := 0
			validateCalls := 0
			reviewCalls := 0

			llm := func(_ context.Context, msgs []StageMessage) (StageLLMResponse, error) {
				sys := msgs[0].Content
				switch {
				case strings.Contains(sys, "# Intent"):
					intentCalls++
					if tc.stage == StageIntent && failOnce {
						failOnce = false
						return StageLLMResponse{}, errors.New("provider timeout")
					}
					return StageLLMResponse{Text: wrapArtifacts(map[string]string{"brief.json": testBriefComplete, "questions.md": ""})}, nil
				case strings.Contains(sys, "# Plan"):
					planCalls++
					if tc.stage == StagePlan && failOnce {
						return StageLLMResponse{Text: "sem envelope"}, nil
					}
					return StageLLMResponse{Text: wrapArtifacts(map[string]string{"plan.md": testPlanClean, "example.md": testExampleValid})}, nil
				case strings.Contains(sys, "# Render"):
					renderCalls++
					if tc.stage == StageRender && failOnce {
						// Falha de auditoria (frr version proibido) em todas as tentativas.
						return StageLLMResponse{Text: wrapArtifacts(map[string]string{"frr.conf": "frr version 9.1\nhostname R1-EDGE\n"})}, nil
					}
					return StageLLMResponse{Text: wrapArtifacts(map[string]string{"frr.conf": testFRRClean})}, nil
				case strings.Contains(sys, "# Review"):
					reviewCalls++
					if tc.stage == StageReview && failOnce {
						failOnce = false
						return StageLLMResponse{}, errors.New("provider 503")
					}
					return StageLLMResponse{Text: wrapArtifacts(map[string]string{"review.md": testReviewValid, "README.md": testReadmeValid})}, nil
				default:
					return StageLLMResponse{}, fmt.Errorf("inesperado")
				}
			}

			evRunner := func(ctx context.Context, r *RunStore, opts EvidenceOptions) (*EvidenceOutcome, error) {
				evidenceCalls++
				if tc.stage == StageEvidence && failOnce {
					failOnce = false
					return nil, errors.New("disk full in evidence")
				}
				return RunEvidenceStage(ctx, r, opts)
			}

			valRunner := func(ctx context.Context, r *RunStore, opts ValidateOptions) (*ValidateOutcome, error) {
				validateCalls++
				if tc.stage == StageValidate && failOnce {
					failOnce = false
					return nil, errors.New("podman crashed")
				}
				return RunValidateStage(ctx, r, opts)
			}

			w, err := NewWalker(WalkerConfig{
				Agent:           ag,
				Run:             run,
				LLM:             llm,
				Retriever:       fakeRetrieverOK(),
				DaemonValidator: fakeDaemonOK(),
				EvidenceRunner:  evRunner,
				ValidateRunner:  valRunner,
			})
			if err != nil {
				t.Fatalf("NewWalker: %v", err)
			}

			// Start (pode falhar em 01, 02 ou 03)
			res1, err := w.Start(context.Background(), StartRequest{Tech: "bgp", Request: "eBGP"})
			if tc.stage == StageIntent || tc.stage == StageEvidence || tc.stage == StagePlan {
				var stErr *StageError
				if !errors.As(err, &stErr) {
					t.Fatalf("expected *StageError at %s, got %v", tc.stage, err)
				}
				if stErr.Stage != tc.stage || stErr.Kind != tc.wantKind || !stErr.Recoverable {
					t.Errorf("StageError = %+v, want stage=%s kind=%s recoverable=true", stErr, tc.stage, tc.wantKind)
				}
				st, _ := run.LoadState()
				if st.Status != RunStatusFailedStage || st.CurrentStage != tc.stage || st.FailedKind != tc.wantKind || st.LastError == "" {
					t.Fatalf("persisted state = %+v, want failed_stage at %s", st, tc.stage)
				}

				failOnce = false
				resRetry, err := w.Resume(context.Background(), ResumeRequest{Action: ResumeActionRetry})
				if err != nil {
					t.Fatalf("Resume(retry) at %s: %v", tc.stage, err)
				}
				if resRetry.Status != RunStatusAwaitingApproval || resRetry.Checkpoint != StagePlan {
					t.Fatalf("after retry at %s: status=%q checkpoint=%q, want awaiting_approval/03-plan", tc.stage, resRetry.Status, resRetry.Checkpoint)
				}
				if tc.stage == StageEvidence && intentCalls != 1 {
					t.Errorf("retry em 02-evidence não deveria reexecutar 01-intent (intentCalls=%d)", intentCalls)
				}
				if tc.stage == StagePlan && evidenceCalls != 1 {
					t.Errorf("retry em 03-plan não deveria reexecutar 02-evidence (evidenceCalls=%d)", evidenceCalls)
				}
				// Conclui com approve
				fin, err := w.Resume(context.Background(), ResumeRequest{Action: ResumeActionApprove})
				if err != nil || fin.Status != RunStatusCompleted {
					t.Fatalf("approve after retry failed: status=%v err=%v", fin, err)
				}
				return
			}
			if err != nil || res1.Status != RunStatusAwaitingApproval {
				t.Fatalf("Start inesperado: res=%+v err=%v", res1, err)
			}

			// Approve (falha em 04, 05 ou 06)
			_, err = w.Resume(context.Background(), ResumeRequest{Action: ResumeActionApprove})
			var stErr *StageError
			if !errors.As(err, &stErr) {
				t.Fatalf("expected *StageError at %s, got %v", tc.stage, err)
			}
			if stErr.Stage != tc.stage || stErr.Kind != tc.wantKind || !stErr.Recoverable || !stErr.HasPlan {
				t.Errorf("StageError = %+v, want stage=%s kind=%s recoverable=true hasPlan=true", stErr, tc.stage, tc.wantKind)
			}
			st, _ := run.LoadState()
			if st.Status != RunStatusFailedStage || st.CurrentStage != tc.stage {
				t.Fatalf("persisted state = %+v, want failed_stage/%s", st, tc.stage)
			}

			failOnce = false
			renderBeforeRetry := renderCalls
			validateBeforeRetry := validateCalls
			fin, err := w.Resume(context.Background(), ResumeRequest{Action: ResumeActionRetry})
			if err != nil || fin.Status != RunStatusCompleted {
				t.Fatalf("Resume(retry) at %s failed: res=%+v err=%v", tc.stage, fin, err)
			}
			if tc.stage == StageValidate && renderCalls != renderBeforeRetry {
				t.Errorf("retry em 05-validate não deveria re-renderizar 04-render (before=%d after=%d)", renderBeforeRetry, renderCalls)
			}
			if tc.stage == StageReview && (renderCalls != renderBeforeRetry || validateCalls != validateBeforeRetry) {
				t.Errorf("retry em 06-review não deveria re-executar 04-render nem 05-validate (render %d->%d, validate %d->%d)",
					renderBeforeRetry, renderCalls, validateBeforeRetry, validateCalls)
			}
			_ = planCalls
			_ = reviewCalls
		})
	}

	t.Run("recuperação defensiva de status running órfão", func(t *testing.T) {
		ag, run := setupRealBuilderEnv(t)
		llm := func(_ context.Context, msgs []StageMessage) (StageLLMResponse, error) {
			sys := msgs[0].Content
			switch {
			case strings.Contains(sys, "# Intent"):
				return StageLLMResponse{Text: wrapArtifacts(map[string]string{"brief.json": testBriefComplete, "questions.md": ""})}, nil
			case strings.Contains(sys, "# Plan"):
				return StageLLMResponse{Text: wrapArtifacts(map[string]string{"plan.md": testPlanClean, "example.md": testExampleValid})}, nil
			case strings.Contains(sys, "# Render"):
				return StageLLMResponse{Text: wrapArtifacts(map[string]string{"frr.conf": testFRRClean})}, nil
			case strings.Contains(sys, "# Review"):
				return StageLLMResponse{Text: wrapArtifacts(map[string]string{"review.md": testReviewValid, "README.md": testReadmeValid})}, nil
			default:
				return StageLLMResponse{}, fmt.Errorf("inesperado")
			}
		}
		w, err := NewWalker(WalkerConfig{Agent: ag, Run: run, LLM: llm, Retriever: fakeRetrieverOK(), DaemonValidator: fakeDaemonOK()})
		if err != nil {
			t.Fatalf("NewWalker: %v", err)
		}
		if _, err := w.Start(context.Background(), StartRequest{Tech: "bgp", Request: "eBGP"}); err != nil {
			t.Fatalf("Start: %v", err)
		}
		// Simula crash do processo deixando run.json preso em Status="running" em 04-render.
		st, _ := run.LoadState()
		st.Status = RunStatusRunning
		st.CurrentStage = StageRender
		st.Checkpoint = ""
		if err := run.SaveState(&st); err != nil {
			t.Fatalf("SaveState: %v", err)
		}

		res, err := w.Resume(context.Background(), ResumeRequest{Action: ResumeActionRetry})
		if err != nil || res.Status != RunStatusCompleted {
			t.Fatalf("retomada de running órfão falhou: res=%+v err=%v", res, err)
		}
	})
}

func TestWalkerPartialRenderReuseAndPlanHashReset(t *testing.T) {
	ag, run := setupRealBuilderEnv(t)

	failLeaf2 := true
	var callOrder []string
	var onStageEvents []string

	llm := func(_ context.Context, msgs []StageMessage) (StageLLMResponse, error) {
		sys := msgs[0].Content
		usr := msgs[1].Content
		switch {
		case strings.Contains(sys, "# Intent"):
			return StageLLMResponse{Text: wrapArtifacts(map[string]string{"brief.json": testMulti6Brief, "questions.md": ""})}, nil
		case strings.Contains(sys, "# Plan"):
			return StageLLMResponse{Text: wrapArtifacts(map[string]string{"plan.md": testMulti6Plan, "example.md": testExampleValid})}, nil
		case strings.Contains(sys, "# Render"):
			slug := extractTargetSlugFromPrompt(usr)
			callOrder = append(callOrder, slug)
			if slug == "leaf2" && failLeaf2 {
				return StageLLMResponse{}, errors.New("connection reset on leaf2")
			}
			files := map[string]string{"frr.conf": makeMultiDeviceFRR(slug)}
			if slug == "rr1" || slug == "rr2" {
				files["daemons"] = testMultiDaemons
			}
			return StageLLMResponse{Text: wrapArtifacts(files)}, nil
		case strings.Contains(sys, "# Review"):
			return StageLLMResponse{Text: wrapArtifacts(map[string]string{"review.md": testReviewValid, "README.md": testMulti6Readme})}, nil
		default:
			return StageLLMResponse{}, fmt.Errorf("inesperado")
		}
	}

	w, err := NewWalker(WalkerConfig{
		Agent:           ag,
		Run:             run,
		LLM:             llm,
		Retriever:       fakeRetrieverOK(),
		DaemonValidator: fakeDaemonOK(),
		OnStage:         func(name string) { onStageEvents = append(onStageEvents, name) },
	})
	if err != nil {
		t.Fatalf("NewWalker: %v", err)
	}

	if _, err := w.Start(context.Background(), StartRequest{Tech: "bgp", Request: "DC"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	// Falha no 4º dispositivo (leaf2): rr1, rr2 e leaf1 devem ficar preservados.
	_, err = w.Resume(context.Background(), ResumeRequest{Action: ResumeActionApprove})
	var stErr *StageError
	if !errors.As(err, &stErr) || stErr.Stage != StageRender || stErr.Device != "leaf2" || stErr.Kind != StageFailureLLM {
		t.Fatalf("esperava StageError(04-render/leaf2/llm), obteve %v", err)
	}
	st, err := run.LoadState()
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	wantCompleted := []string{"rr1", "rr2", "leaf1"}
	if st.Status != RunStatusFailedStage || !slices.Equal(st.RenderCompletedDevices, wantCompleted) {
		t.Fatalf("state após falha no 4º dispositivo: status=%q completed=%v, want %v", st.Status, st.RenderCompletedDevices, wantCompleted)
	}

	// Cenário A: ResumeActionRetry com plan.md inalterado -> pula rr1, rr2, leaf1 e começa em leaf2 (1/3..3/3).
	callOrder = nil
	onStageEvents = nil
	failLeaf2 = false
	res, err := w.Resume(context.Background(), ResumeRequest{Action: ResumeActionRetry})
	if err != nil || res.Status != RunStatusCompleted {
		t.Fatalf("Resume(retry) parcial falhou: res=%+v err=%v", res, err)
	}
	if !slices.Equal(callOrder, []string{"leaf2", "leaf3", "leaf4"}) {
		t.Errorf("retry parcial deveria chamar apenas leaf2..leaf4, chamou %v", callOrder)
	}
	for _, want := range []string{"04-render — leaf2, 1/3", "04-render — leaf3, 2/3", "04-render — leaf4, 3/3"} {
		if !slices.Contains(onStageEvents, want) {
			t.Errorf("OnStage faltou %q em %v", want, onStageEvents)
		}
	}

	// Cenário B: Re-simula falha em leaf2, altera plan.md -> hash muda e re-renderiza todos os 6 do zero.
	st, _ = run.LoadState()
	st.Status = RunStatusFailedStage
	st.CurrentStage = StageRender
	st.RenderCompletedDevices = []string{"rr1", "rr2", "leaf1"}
	if err := run.SaveState(&st); err != nil {
		t.Fatalf("SaveState: %v", err)
	}
	editedPlan := strings.ReplaceAll(testMulti6Plan, "BFD nos RRs.", "BFD agressivo nos RRs.")
	if _, err := run.WriteArtifact(StagePlan, "plan.md", []byte(editedPlan)); err != nil {
		t.Fatalf("WriteArtifact: %v", err)
	}
	callOrder = nil
	res2, err := w.Resume(context.Background(), ResumeRequest{Action: ResumeActionRetry})
	if err != nil || res2.Status != RunStatusCompleted {
		t.Fatalf("Resume(retry) com plan.md alterado falhou: res=%+v err=%v", res2, err)
	}
	if !slices.Equal(callOrder, []string{"rr1", "rr2", "leaf1", "leaf2", "leaf3", "leaf4"}) {
		t.Errorf("alteração em plan.md deveria re-renderizar todos os 6 dispositivos, chamou %v", callOrder)
	}
}

func TestWalkerRejectsInvalidHumanPlanEditWithoutMutatingCheckpoint(t *testing.T) {
	ag, run := setupRealBuilderEnv(t)
	renderCalled := false

	llm := func(_ context.Context, msgs []StageMessage) (StageLLMResponse, error) {
		sys := msgs[0].Content
		switch {
		case strings.Contains(sys, "# Intent"):
			return StageLLMResponse{Text: wrapArtifacts(map[string]string{"brief.json": testBriefComplete, "questions.md": ""})}, nil
		case strings.Contains(sys, "# Plan"):
			return StageLLMResponse{Text: wrapArtifacts(map[string]string{"plan.md": testPlanClean, "example.md": testExampleValid})}, nil
		case strings.Contains(sys, "# Render"):
			renderCalled = true
			return StageLLMResponse{Text: wrapArtifacts(map[string]string{"frr.conf": testFRRClean})}, nil
		default:
			return StageLLMResponse{}, fmt.Errorf("inesperado")
		}
	}

	w, err := NewWalker(WalkerConfig{Agent: ag, Run: run, LLM: llm, Retriever: fakeRetrieverOK()})
	if err != nil {
		t.Fatalf("NewWalker: %v", err)
	}
	if _, err := w.Start(context.Background(), StartRequest{Tech: "bgp", Request: "eBGP"}); err != nil {
		t.Fatalf("Start: %v", err)
	}

	// Humano corrompe ## Files touched misturando raiz e subdiretório.
	badPlan := strings.ReplaceAll(testPlanClean, "- `frr.conf` — configuração eBGP do roteador R1-EDGE.", "- `frr.conf` — raiz\n- `rr1/frr.conf` — subdiretório misturado")
	if _, err := run.WriteArtifact(StagePlan, "plan.md", []byte(badPlan)); err != nil {
		t.Fatalf("WriteArtifact: %v", err)
	}

	_, err = w.Resume(context.Background(), ResumeRequest{Action: ResumeActionApprove})
	if err == nil {
		t.Fatalf("esperava erro de pré-validação em plan.md inconsistente")
	}
	if renderCalled {
		t.Errorf("04-render não deveria ser chamado com plan.md inválido")
	}
	st, err := run.LoadState()
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	if st.Status != RunStatusAwaitingApproval || st.Checkpoint != StagePlan {
		t.Errorf("pré-validação não deve mutar status/checkpoint: got %q/%q, want awaiting_approval/03-plan", st.Status, st.Checkpoint)
	}
}
