package agents

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/Gabriel-Araujo/network_agent/internal/frr/container"
	"github.com/Gabriel-Araujo/network_agent/internal/history"
	"github.com/google/uuid"
	"github.com/openai/openai-go/v3/responses"
)

const (
	// Nomes canônicos dos Stages restantes do Pipeline do Builder.
	StagePlan   = "03-plan"
	StageReview = "06-review"

	// DefaultMaxFormatAttempts é o teto padrão de tentativas por Stage LLM
	// (1 chamada inicial + até 2 retries corretivos de formato/auditoria).
	DefaultMaxFormatAttempts = 3

	// MaxRenderRetries é o teto de round-trips 04-render <-> 05-validate
	// (total máximo de 3 execuções: round_trip 0, 1 e 2).
	MaxRenderRetries = 2
)

var (
	// ErrUnknownTechPack indica que o slug solicitado não corresponde a nenhum
	// Tech pack declarado no Contract do Agent (equivalente a UNROUTABLE).
	ErrUnknownTechPack = errors.New("agents: tech pack não suportado (UNROUTABLE)")

	// ErrInvalidResume indica tentativa de retomar uma Run com ação incompatível
	// com o estado ou Checkpoint atual.
	ErrInvalidResume = errors.New("agents: retomada incompatível com o estado atual da run")

	// ErrStageFailed indica falha definitiva na execução de um Stage após
	// esgotar as tentativas permitidas.
	ErrStageFailed = errors.New("agents: falha definitiva no stage")
)

// EvidenceRunnerFunc permite substituir o Stage 02-evidence em testes.
type EvidenceRunnerFunc func(ctx context.Context, run *RunStore, opts EvidenceOptions) (*EvidenceOutcome, error)

// ValidateRunnerFunc permite substituir o Stage 05-validate em testes.
type ValidateRunnerFunc func(ctx context.Context, run *RunStore, opts ValidateOptions) (*ValidateOutcome, error)

// WalkerConfig reúne as dependências e costuras de teste do Walker.
type WalkerConfig struct {
	Agent             *Agent
	Run               *RunStore
	LLM               StageLLMCaller
	Retriever         ChunkRetrieverFunc
	DaemonValidator   DaemonValidatorFunc
	EvidenceRunner    EvidenceRunnerFunc
	ValidateRunner    ValidateRunnerFunc
	Runtime           container.Options
	MaxFormatAttempts int
	MaxRenderRetries  int
	OnStage           func(stageName string)
}

// Walker conduz o Pipeline ICM de um Agent em ordem numérica, respeitando
// isolamento de contexto por Layer, auditorias mecânicas, Checkpoints e retries.
type Walker struct {
	agent             *Agent
	run               *RunStore
	llm               StageLLMCaller
	retriever         ChunkRetrieverFunc
	daemonValidator   DaemonValidatorFunc
	evidence          EvidenceRunnerFunc
	validate          ValidateRunnerFunc
	runtimeOpts       container.Options
	maxFormatAttempts int
	maxRenderRetries  int
	onStage           func(stageName string)
}

// NewWalker cria um Walker validado para conduzir o Pipeline do Agent.
func NewWalker(cfg WalkerConfig) (*Walker, error) {
	if cfg.Agent == nil {
		return nil, fmt.Errorf("agents: Agent obrigatório para criar Walker")
	}
	if cfg.Run == nil {
		return nil, fmt.Errorf("agents: RunStore obrigatório para criar Walker")
	}

	maxFmt := cfg.MaxFormatAttempts
	if maxFmt <= 0 {
		maxFmt = DefaultMaxFormatAttempts
	}
	maxRetries := cfg.MaxRenderRetries
	if maxRetries <= 0 {
		maxRetries = MaxRenderRetries
	}

	evFn := cfg.EvidenceRunner
	if evFn == nil {
		evFn = RunEvidenceStage
	}
	valFn := cfg.ValidateRunner
	if valFn == nil {
		valFn = RunValidateStage
	}

	return &Walker{
		agent:             cfg.Agent,
		run:               cfg.Run,
		llm:               cfg.LLM,
		retriever:         cfg.Retriever,
		daemonValidator:   cfg.DaemonValidator,
		evidence:          evFn,
		validate:          valFn,
		runtimeOpts:       cfg.Runtime,
		maxFormatAttempts: maxFmt,
		maxRenderRetries:  maxRetries,
		onStage:           cfg.OnStage,
	}, nil
}

// StartRequest inicia uma nova Run na Run tree do Agent.
type StartRequest struct {
	ConversationID string
	Tech           string
	Request        string
}

// ResumeAction identifica a decisão do usuário ao retomar uma Run pausada.
type ResumeAction string

const (
	ResumeActionAnswer  ResumeAction = "answer"
	ResumeActionApprove ResumeAction = "approve"
	ResumeActionRevise  ResumeAction = "revise"
	ResumeActionCancel  ResumeAction = "cancel"
)

// ResumeRequest retoma uma Run pausada em Checkpoint (ou em failed_validation
// após revisão/edição de 03-plan).
type ResumeRequest struct {
	Action  ResumeAction
	Message string
}

// WalkResult resume o resultado de uma travessia do Walker até uma pausa
// (Checkpoint), conclusão, falha de validação ou cancelamento.
type WalkResult struct {
	State            RunState
	Status           RunStatus
	Checkpoint       string
	Message          string
	SecurityWarning  bool
	Usage            responses.ResponseUsage
	ContextPeak      int64
	Warnings         []string
	Thinking         []history.ThinkingSession
	RenderedFiles    map[string]string
	Review           string
	ValidationReport *ValidationReport
}

// Status devolve o resumo legível da Run atual na Run tree.
func (w *Walker) Status() (string, error) {
	return w.run.FormatStatus(w.agent)
}

// Start inicia uma nova Run a partir do pedido do usuário, vincula {{TECH}}
// para toda a execução e percorre o Pipeline até o primeiro Checkpoint
// (01-intent quando há perguntas, ou 03-plan sempre).
func (w *Walker) Start(ctx context.Context, req StartRequest) (*WalkResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	tech := strings.ToLower(strings.TrimSpace(req.Tech))
	if tech == "" || !w.agent.HasTechPack(tech) {
		return nil, fmt.Errorf("%w: %q (tech packs disponíveis: %s)", ErrUnknownTechPack, req.Tech, strings.Join(w.agent.TechPackSlugs(), ", "))
	}
	userReq := strings.TrimSpace(normalizeLF(req.Request))
	if userReq == "" {
		return nil, fmt.Errorf("agents: pedido inicial vazio")
	}

	state := RunState{
		ConversationID:  strings.TrimSpace(req.ConversationID),
		Tech:            tech,
		Status:          RunStatusRunning,
		CurrentStage:    StageIntent,
		Checkpoint:      "",
		RenderRetries:   0,
		OriginalRequest: userReq,
		WorkspaceFiles:  []string{},
	}
	if err := w.run.Reset(&state); err != nil {
		return nil, err
	}

	acc := &WalkResult{State: state, Status: state.Status}

	intentStage, err := w.requireStage(StageIntent)
	if err != nil {
		return acc, err
	}

	artifacts, err := w.executeLLMStage(ctx, intentStage, state.Tech, AssembleOptions{
		Tech:     state.Tech,
		Run:      w.run,
		UserTurn: userReq,
		Resume:   false,
	}, "", acc)
	if err != nil {
		return acc, err
	}

	if q := strings.TrimSpace(artifacts["questions.md"]); q != "" {
		state.Status = RunStatusAwaitingAnswers
		state.CurrentStage = StageIntent
		state.Checkpoint = StageIntent
		if err := w.run.SaveState(&state); err != nil {
			return acc, err
		}
		acc.State = state
		acc.Status = state.Status
		acc.Checkpoint = StageIntent
		acc.Message = FormatIntentCheckpoint(q)
		return acc, nil
	}

	return w.runEvidenceAndPlan(ctx, &state, acc)
}

// Resume retoma uma Run pausada em Checkpoint (01-intent ou 03-plan) ou em
// failed_validation (via revise/approve após ajuste no 03-plan).
func (w *Walker) Resume(ctx context.Context, req ResumeRequest) (*WalkResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	state, err := w.run.LoadState()
	if err != nil {
		return nil, err
	}
	acc := &WalkResult{State: state, Status: state.Status, Checkpoint: state.Checkpoint}

	if req.Action == ResumeActionCancel {
		if !state.Status.IsActive() && state.Status != RunStatusFailedValidation {
			return acc, fmt.Errorf("%w: run já está em estado terminal %q", ErrInvalidResume, state.Status)
		}
		state.Status = RunStatusCancelled
		state.Checkpoint = ""
		if err := w.run.SaveState(&state); err != nil {
			return acc, err
		}
		acc.State = state
		acc.Status = state.Status
		acc.Checkpoint = ""
		acc.Message = "Run do Builder cancelada."
		return acc, nil
	}

	switch {
	case state.Status == RunStatusAwaitingAnswers && state.Checkpoint == StageIntent:
		if req.Action != ResumeActionAnswer {
			return acc, fmt.Errorf("%w: checkpoint %s espera ação %q (recebeu %q)", ErrInvalidResume, StageIntent, ResumeActionAnswer, req.Action)
		}
		answers := strings.TrimSpace(normalizeLF(req.Message))
		if answers == "" {
			return acc, fmt.Errorf("%w: respostas vazias para %s", ErrInvalidResume, StageIntent)
		}

		state.Status = RunStatusRunning
		state.CurrentStage = StageIntent
		state.Checkpoint = ""
		if err := w.run.SaveState(&state); err != nil {
			return acc, err
		}

		intentStage, err := w.requireStage(StageIntent)
		if err != nil {
			return acc, err
		}

		resumeTurn := formatIntentResumeTurn(state.OriginalRequest, answers)
		extra := "- This is a RESUME pass: preserve every single fact from the original request and previous `brief.json`, integrating the user's answers. Emit `<artifact path=\"questions.md\"></artifact>` if all required facts are now known."
		artifacts, err := w.executeLLMStage(ctx, intentStage, state.Tech, AssembleOptions{
			Tech:     state.Tech,
			Run:      w.run,
			UserTurn: resumeTurn,
			Resume:   true,
		}, extra, acc)
		if err != nil {
			return acc, err
		}

		if q := strings.TrimSpace(artifacts["questions.md"]); q != "" {
			state.Status = RunStatusAwaitingAnswers
			state.CurrentStage = StageIntent
			state.Checkpoint = StageIntent
			if err := w.run.SaveState(&state); err != nil {
				return acc, err
			}
			acc.State = state
			acc.Status = state.Status
			acc.Checkpoint = StageIntent
			acc.Message = FormatIntentCheckpoint(q)
			return acc, nil
		}

		return w.runEvidenceAndPlan(ctx, &state, acc)

	case (state.Status == RunStatusAwaitingApproval && state.Checkpoint == StagePlan) || state.Status == RunStatusFailedValidation:
		switch req.Action {
		case ResumeActionRevise:
			feedback := strings.TrimSpace(normalizeLF(req.Message))
			if feedback == "" {
				return acc, fmt.Errorf("%w: feedback de revisão vazio para %s", ErrInvalidResume, StagePlan)
			}

			state.Status = RunStatusRunning
			state.CurrentStage = StagePlan
			state.Checkpoint = ""
			state.RenderRetries = 0
			if err := w.run.SaveState(&state); err != nil {
				return acc, err
			}

			return w.runPlanStage(ctx, &state, true, feedback, acc)

		case ResumeActionApprove:
			planMD, err := w.run.ReadArtifactText(StagePlan, "plan.md")
			if err != nil || strings.TrimSpace(planMD) == "" {
				return acc, fmt.Errorf("%w: %s/plan.md ausente ou vazio no disco", ErrInvalidResume, StagePlan)
			}

			renderStage, err := w.requireStage(StageRender)
			if err != nil {
				return acc, err
			}
			if err := w.validatePlanExampleBeforeRender(renderStage, state.Tech); err != nil {
				// Mantém o checkpoint em 03-plan intacto para o usuário corrigir example.md.
				return acc, err
			}

			state.Status = RunStatusRunning
			state.CurrentStage = StageRender
			state.Checkpoint = ""
			state.RenderRetries = 0
			if err := w.run.SaveState(&state); err != nil {
				return acc, err
			}

			return w.runRenderValidateAndReview(ctx, &state, acc)

		default:
			return acc, fmt.Errorf("%w: checkpoint %s espera %q, %q ou %q (recebeu %q)",
				ErrInvalidResume, StagePlan, ResumeActionApprove, ResumeActionRevise, ResumeActionCancel, req.Action)
		}

	default:
		return acc, fmt.Errorf("%w: run em estado %q (checkpoint %q) não aguarda retomada", ErrInvalidResume, state.Status, state.Checkpoint)
	}
}

func (w *Walker) runEvidenceAndPlan(ctx context.Context, state *RunState, acc *WalkResult) (*WalkResult, error) {
	if err := ctx.Err(); err != nil {
		return acc, err
	}

	state.CurrentStage = StageEvidence
	if err := w.run.SaveState(state); err != nil {
		return acc, err
	}

	w.notifyStage(StageEvidence)
	evOut, err := w.evidence(ctx, w.run, EvidenceOptions{
		Tech:      state.Tech,
		Retriever: w.retriever,
	})
	if err != nil {
		return acc, err
	}
	if evOut != nil && evOut.Warning != "" {
		acc.Warnings = appendUniqueString(acc.Warnings, evOut.Warning)
	}

	return w.runPlanStage(ctx, state, false, "", acc)
}

func (w *Walker) runPlanStage(ctx context.Context, state *RunState, isResume bool, feedback string, acc *WalkResult) (*WalkResult, error) {
	if err := ctx.Err(); err != nil {
		return acc, err
	}

	planStage, err := w.requireStage(StagePlan)
	if err != nil {
		return acc, err
	}

	state.CurrentStage = StagePlan
	if err := w.run.SaveState(state); err != nil {
		return acc, err
	}

	extra := ""
	if isResume {
		extra = "- This is a REVISE pass: update the previous `plan.md` and `example.md` to apply the user's feedback while keeping all unchanged decisions and all 7 exact English `##` headings in order."
	}

	artifacts, err := w.executeLLMStage(ctx, planStage, state.Tech, AssembleOptions{
		Tech:     state.Tech,
		Run:      w.run,
		UserTurn: feedback,
		Resume:   isResume,
	}, extra, acc)
	if err != nil {
		return acc, err
	}

	planMD := artifacts["plan.md"]
	exampleMD := artifacts["example.md"]
	secWarn := HasSecurityRegression(planMD)

	state.Status = RunStatusAwaitingApproval
	state.CurrentStage = StagePlan
	state.Checkpoint = StagePlan
	if err := w.run.SaveState(state); err != nil {
		return acc, err
	}

	stageDir, _ := w.run.StageDir(StagePlan)
	acc.State = *state
	acc.Status = state.Status
	acc.Checkpoint = StagePlan
	acc.SecurityWarning = secWarn
	acc.Message = FormatPlanCheckpoint(planMD, exampleMD, stageDir, secWarn)
	return acc, nil
}

func (w *Walker) runRenderValidateAndReview(ctx context.Context, state *RunState, acc *WalkResult) (*WalkResult, error) {
	renderStage, err := w.requireStage(StageRender)
	if err != nil {
		return acc, err
	}
	reviewStage, err := w.requireStage(StageReview)
	if err != nil {
		return acc, err
	}

	for roundTrip := 0; roundTrip <= w.maxRenderRetries; roundTrip++ {
		if err := ctx.Err(); err != nil {
			return acc, err
		}

		isRetry := roundTrip > 0
		state.CurrentStage = StageRender
		state.RenderRetries = roundTrip
		if err := w.run.SaveState(state); err != nil {
			return acc, err
		}

		extra := ""
		if isRetry {
			extra = "- This is a RETRY pass: start from the previous artifacts in `../04-render/` and fix ONLY the findings reported in `report.json` without rewriting unaffected sections."
		}

		if _, err := w.executeLLMStage(ctx, renderStage, state.Tech, AssembleOptions{
			Tech:  state.Tech,
			Run:   w.run,
			Retry: isRetry,
		}, extra, acc); err != nil {
			return acc, err
		}

		if err := ctx.Err(); err != nil {
			return acc, err
		}

		state.CurrentStage = StageValidate
		if err := w.run.SaveState(state); err != nil {
			return acc, err
		}

		w.notifyStage(StageValidate)
		valOut, err := w.validate(ctx, w.run, ValidateOptions{
			RoundTrip:       roundTrip,
			DaemonValidator: w.daemonValidator,
			Runtime:         w.runtimeOpts,
		})
		if err != nil {
			return acc, err
		}
		if valOut == nil {
			return acc, fmt.Errorf("%w (%s): resultado de validação nulo", ErrStageFailed, StageValidate)
		}
		if valOut.Warning != "" {
			acc.Warnings = appendUniqueString(acc.Warnings, valOut.Warning)
		}

		repCopy := valOut.Report
		acc.ValidationReport = &repCopy

		if valOut.Report.Pass {
			break
		}

		if roundTrip == w.maxRenderRetries {
			state.Status = RunStatusFailedValidation
			state.CurrentStage = StageValidate
			state.Checkpoint = ""
			state.RenderRetries = roundTrip
			if err := w.run.SaveState(state); err != nil {
				return acc, err
			}
			acc.State = *state
			acc.Status = state.Status
			acc.Checkpoint = ""
			acc.Message = FormatValidationFailure(valOut.Report)
			return acc, nil
		}
	}

	if err := ctx.Err(); err != nil {
		return acc, err
	}

	state.CurrentStage = StageReview
	if err := w.run.SaveState(state); err != nil {
		return acc, err
	}

	reviewArtifacts, err := w.executeLLMStage(ctx, reviewStage, state.Tech, AssembleOptions{
		Tech: state.Tech,
		Run:  w.run,
	}, "", acc)
	if err != nil {
		return acc, err
	}

	renderedNames, err := w.run.ListArtifacts(StageRender)
	if err != nil {
		return acc, err
	}
	rendered := make(map[string]string, len(renderedNames))
	for _, name := range renderedNames {
		text, rErr := w.run.ReadArtifactText(StageRender, name)
		if rErr != nil {
			return acc, rErr
		}
		rendered[name] = text
	}

	state.Status = RunStatusCompleted
	state.CurrentStage = StageReview
	state.Checkpoint = ""
	if err := w.run.SaveState(state); err != nil {
		return acc, err
	}

	acc.State = *state
	acc.Status = state.Status
	acc.Checkpoint = ""
	acc.RenderedFiles = rendered
	acc.Review = reviewArtifacts["review.md"]
	acc.Message = acc.Review
	return acc, nil
}

func (w *Walker) executeLLMStage(ctx context.Context, st Stage, tech string, opts AssembleOptions, extraNotes string, acc *WalkResult) (map[string]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if w.llm == nil {
		return nil, fmt.Errorf("%w (%s): cliente LLM não configurado no Walker", ErrStageFailed, st.Name)
	}

	w.notifyStage(st.Name)

	stageCtx, err := AssembleStageContext(w.agent, st, opts)
	if err != nil {
		return nil, fmt.Errorf("%w (%s): montando contexto: %w", ErrStageFailed, st.Name, err)
	}

	policy := ClassifyStageOutputs(st)
	sysPrompt := stageCtx.SystemPrompt + "\n\n---\n\n" + FormatOutputContractBlock(policy, extraNotes)

	messages := []StageMessage{
		{Role: "system", Content: sysPrompt},
		{Role: "user", Content: stageCtx.UserPrompt},
	}

	stageCallCtx := withStageLabel(ctx, st.Name)
	for attempt := 1; attempt <= w.maxFormatAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		resp, err := w.llm(stageCallCtx, messages)
		for _, sess := range resp.Thinking {
			if strings.TrimSpace(sess.Content) == "" {
				continue
			}
			if sess.ID == "" {
				sess.ID = uuid.NewString()
			}
			if sess.Label == "" {
				sess.Label = st.Name
			}
			acc.Thinking = append(acc.Thinking, sess)
		}
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, fmt.Errorf("%w (%s tentativa %d): chamada LLM falhou: %w", ErrStageFailed, st.Name, attempt, err)
		}

		acc.Usage = SumUsage(acc.Usage, resp.Usage)
		acc.ContextPeak = MaxContextPeak(acc.ContextPeak, resp.Usage)

		artifacts, parseErr := ParseArtifactEnvelope(resp.Text, policy)
		if parseErr != nil {
			if attempt == w.maxFormatAttempts {
				return nil, fmt.Errorf("%w (%s após %d tentativa(s)): %w", ErrStageFailed, st.Name, attempt, parseErr)
			}
			messages = append(messages,
				StageMessage{Role: "assistant", Content: resp.Text},
				StageMessage{Role: "user", Content: FormatCorrectionPrompt(parseErr, nil, policy)},
			)
			continue
		}

		auditErrs := AuditStageArtifacts(w.agent, st, tech, w.run, artifacts)
		if len(auditErrs) > 0 {
			if attempt == w.maxFormatAttempts {
				return nil, fmt.Errorf("%w (%s após %d tentativa(s)): %w: %s", ErrStageFailed, st.Name, attempt, ErrStageAudit, strings.Join(auditErrs, "; "))
			}
			messages = append(messages,
				StageMessage{Role: "assistant", Content: resp.Text},
				StageMessage{Role: "user", Content: FormatCorrectionPrompt(nil, auditErrs, policy)},
			)
			continue
		}

		payloads := make(map[string][]byte, len(artifacts))
		for name, content := range artifacts {
			norm := normalizeLF(content)
			if strings.TrimSpace(norm) == "" {
				payloads[name] = []byte{}
			} else {
				if !strings.HasSuffix(norm, "\n") {
					norm += "\n"
				}
				payloads[name] = []byte(norm)
			}
		}

		if err := w.run.ReplaceStageArtifacts(st.Name, payloads); err != nil {
			return nil, fmt.Errorf("%w (%s): gravando artefatos: %w", ErrStageFailed, st.Name, err)
		}
		return artifacts, nil
	}

	return nil, fmt.Errorf("%w (%s): tentativas esgotadas", ErrStageFailed, st.Name)
}

func (w *Walker) validatePlanExampleBeforeRender(renderStage Stage, tech string) error {
	examplesDir, err := resolveStageExamplesDir(w.agent, renderStage, tech)
	if err != nil || examplesDir == "" {
		return err
	}

	raw, err := w.run.ReadArtifactText(StagePlan, "example.md")
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("lendo %s/example.md: %w", StagePlan, err)
	}

	_, _, err = ValidateNamedSelection(examplesDir, raw)
	return err
}

func (w *Walker) requireStage(name string) (Stage, error) {
	st, ok := w.agent.StageByName(name)
	if !ok {
		return Stage{}, fmt.Errorf("%w: stage %q não encontrado no agente %q", ErrInvalidContract, name, w.agent.Name)
	}
	return *st, nil
}

func (w *Walker) notifyStage(stageName string) {
	if w.onStage != nil {
		w.onStage(stageName)
	}
}

func formatIntentResumeTurn(originalRequest, answers string) string {
	return fmt.Sprintf("Original request:\n%s\n\nUser answers to questions.md:\n%s",
		strings.TrimSpace(originalRequest),
		strings.TrimSpace(answers))
}

// FormatIntentCheckpoint formata a pausa do Stage 01-intent com questions.md.
func FormatIntentCheckpoint(questionsMD string) string {
	return strings.TrimSpace(normalizeLF(questionsMD))
}

// FormatPlanCheckpoint formata a pausa obrigatória do Stage 03-plan com
// plan.md completo, banner SECURITY WARNING quando houver regressão de doutrina
// e a seleção em example.md.
func FormatPlanCheckpoint(planMD, exampleMD, stageDir string, securityWarning bool) string {
	var b strings.Builder
	if securityWarning {
		b.WriteString("> **SECURITY WARNING**: o plano declara regressão em relação à doutrina de segurança. Revise `## Security posture` antes de aprovar.\n\n")
	}
	b.WriteString(strings.TrimSpace(normalizeLF(planMD)))
	if ex := strings.TrimSpace(normalizeLF(exampleMD)); ex != "" {
		b.WriteString("\n\n---\n\n**Canonical shape (`example.md`)**\n\n")
		b.WriteString(ex)
	}
	if strings.TrimSpace(stageDir) != "" {
		b.WriteString("\n\n---\n\n")
		fmt.Fprintf(&b, "Plano salvo em `%s` (`plan.md` / `example.md`). Aprove para gerar a configuração, peça uma revisão aqui ou edite os arquivos diretamente antes de aprovar.", stageDir)
	}
	return b.String()
}

// FormatValidationFailure formata report.json após a 3ª reprovação consecutiva
// no laço 04-render <-> 05-validate, orientando revisão no Stage 03-plan.
func FormatValidationFailure(rep ValidationReport) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Validação falhou após %d tentativas consecutivas (`mode=%s`, `degraded=%t`). ",
		rep.RoundTrip+1, rep.Mode, rep.Degraded)
	b.WriteString("A falha persistente exige revisão no estágio `03-plan` (edite `plan.md` ou peça uma revisão do plano).\n")
	if rep.Reason != "" {
		fmt.Fprintf(&b, "\nMotivo de degradação: %s\n", rep.Reason)
	}
	if len(rep.Findings) > 0 {
		b.WriteString("\nAchados de `05-validate/report.json`:\n")
		for _, f := range rep.Findings {
			loc := f.File
			if f.Line > 0 {
				loc = fmt.Sprintf("%s:%d", f.File, f.Line)
			}
			daemon := ""
			if f.Daemon != "" {
				daemon = " [" + f.Daemon + "]"
			}
			fmt.Fprintf(&b, "- [%s] %s%s (%s): %s\n", f.Severity, loc, daemon, f.Rule, f.Message)
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

func appendUniqueString(list []string, v string) []string {
	if slices.Contains(list, v) {
		return list
	}
	return append(list, v)
}
