package agents

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/Gabriel-Araujo/network_agent/internal/agent/rag"
	"github.com/Gabriel-Araujo/network_agent/internal/config"
	"github.com/Gabriel-Araujo/network_agent/internal/frr/container"
	"github.com/Gabriel-Araujo/network_agent/internal/frr/validate"
	"github.com/openai/openai-go/v3/packages/respjson"
	"github.com/openai/openai-go/v3/responses"
)

const (
	testBriefComplete = `{
  "objective": "Configure eBGP on R1-EDGE with Upstream-ISP to advertise 203.0.113.0/24",
  "devices": [
    {"label": "R1-EDGE", "role": "edge router", "platform": "FRR", "daemons": ["zebra", "bgpd"]},
    {"label": "Upstream-ISP", "role": "upstream peer", "platform": "unknown", "daemons": []}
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
    {"label": "R1-EDGE", "role": "edge router", "platform": "FRR", "daemons": ["zebra", "bgpd"]},
    {"label": "Upstream-ISP", "role": "upstream peer", "platform": "unknown", "daemons": []}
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
Apenas frr.conf.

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
Apenas frr.conf.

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
				Text:  wrapArtifacts(map[string]string{"review.md": testReviewValid}),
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
				revised := strings.ReplaceAll(testPlanClean, "Apenas frr.conf.", "frr.conf (revisado via chat).")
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
				Text: wrapArtifacts(map[string]string{"review.md": testReviewValid}),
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
	editedPlan := strings.ReplaceAll(testPlanClean, "Apenas frr.conf.", "frr.conf EDITADO-PELO-HUMANO.")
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
						Text:  wrapArtifacts(map[string]string{"brief.json": testBriefComplete, "questions.md": testQuestionsMD}),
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
			return StageLLMResponse{Text: wrapArtifacts(map[string]string{"review.md": testReviewValid})}, nil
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
	// Verifica que Retry only injetou ../04-render/ anterior e findings[] de report.json.
	for _, want := range []string{"Retry only: ../04-render/", "MISSING-OUT", "static.dangling_ref"} {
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
			return StageLLMResponse{Text: wrapArtifacts(map[string]string{"review.md": testReviewValid})}, nil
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
				Text:  wrapArtifacts(map[string]string{"review.md": testReviewValid}),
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

		if _, err := w.Start(context.Background(), StartRequest{Tech: "evpn", Request: "evpn"}); !errors.Is(err, ErrUnknownTechPack) {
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
