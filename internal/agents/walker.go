package agents

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/Gabriel-Araujo/network_agent/internal/frr/container"
	"github.com/Gabriel-Araujo/network_agent/internal/frr/validate"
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

	renderRootDeviceKey = "_root"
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

// StageError encapsula uma falha de Stage com metadados estruturados para
// classificação de diagnóstico na UI e preservação de compatibilidade com
// errors.Is (ErrStageFailed, ErrEnvelopeParse, ErrStageAudit, context.*).
type StageError struct {
	Stage       string
	Device      string
	Kind        StageFailureKind
	Recoverable bool
	HasPlan     bool
	Cause       error
}

func (e *StageError) Error() string {
	if e == nil {
		return ""
	}
	scope := e.Stage
	if e.Device != "" {
		scope = fmt.Sprintf("%s (%s)", e.Stage, e.Device)
	}
	if e.Cause != nil {
		return fmt.Sprintf("%s (%s): %v", ErrStageFailed, scope, e.Cause)
	}
	return fmt.Sprintf("%s (%s)", ErrStageFailed, scope)
}

func (e *StageError) Unwrap() []error {
	if e == nil {
		return nil
	}
	if e.Cause == nil {
		return []error{ErrStageFailed}
	}
	return []error{ErrStageFailed, e.Cause}
}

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
	ConversationID      string
	Tech                string
	Request             string
	ConversationContext string
}

// ResumeAction identifica a decisão do usuário ao retomar uma Run pausada ou
// interrompida/falha.
type ResumeAction string

const (
	ResumeActionAnswer  ResumeAction = "answer"
	ResumeActionApprove ResumeAction = "approve"
	ResumeActionRevise  ResumeAction = "revise"
	ResumeActionRetry   ResumeAction = "retry"
	ResumeActionCancel  ResumeAction = "cancel"
)

// ResumeRequest retoma uma Run pausada em Checkpoint, em failed_validation ou
// em failed_stage / running órfão.
type ResumeRequest struct {
	Action  ResumeAction
	Message string
}

// WalkResult resume o resultado de uma travessia do Walker até uma pausa
// (Checkpoint), conclusão, falha de validação, falha recuperável ou cancelamento.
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
	RenderedOrder    []string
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
	convCtx := strings.TrimSpace(normalizeLF(req.ConversationContext))

	state := RunState{
		ConversationID:      strings.TrimSpace(req.ConversationID),
		Tech:                tech,
		Status:              RunStatusRunning,
		CurrentStage:        StageIntent,
		Checkpoint:          "",
		RenderRetries:       0,
		OriginalRequest:     userReq,
		ConversationContext: convCtx,
		WorkspaceFiles:      []string{},
	}
	if err := w.run.Reset(&state); err != nil {
		return nil, err
	}

	acc := &WalkResult{State: state, Status: state.Status}
	return w.runIntentStage(ctx, &state, false, acc)
}

// Resume retoma uma Run pausada em Checkpoint (01-intent ou 03-plan), em
// failed_validation, em failed_stage ou em running órfão.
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
		if !state.Status.IsResumable() {
			return acc, fmt.Errorf("%w: run já está em estado terminal %q", ErrInvalidResume, state.Status)
		}
		state.Status = RunStatusCancelled
		state.Checkpoint = ""
		state.LastError = ""
		state.FailedKind = ""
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

		prevQuestions, _ := w.run.ReadArtifactText(StageIntent, "questions.md")
		state.IntentHistory = append(state.IntentHistory, IntentTurn{
			Questions: strings.TrimSpace(normalizeLF(prevQuestions)),
			Answer:    answers,
		})
		state.Status = RunStatusRunning
		state.CurrentStage = StageIntent
		state.Checkpoint = ""
		state.LastError = ""
		state.FailedKind = ""
		if err := w.run.SaveState(&state); err != nil {
			return acc, err
		}
		return w.runIntentStage(ctx, &state, true, acc)

	case (state.Status == RunStatusAwaitingApproval && state.Checkpoint == StagePlan) || state.Status == RunStatusFailedValidation:
		switch req.Action {
		case ResumeActionRevise:
			return w.resumeWithRevise(ctx, &state, req.Message, acc)

		case ResumeActionApprove:
			spec, planMD, err := w.prevalidatePlanBeforeRender(state.Tech)
			if err != nil {
				// Mantém o checkpoint em 03-plan (ou failed_validation) intacto para correção.
				return acc, err
			}

			state.Status = RunStatusRunning
			state.CurrentStage = StageRender
			state.Checkpoint = ""
			state.LastError = ""
			state.FailedKind = ""
			state.RenderRetries = 0
			state.RenderPlanHash = ""
			state.RenderCompletedDevices = nil
			if err := w.run.SaveState(&state); err != nil {
				return acc, err
			}

			return w.runRenderValidateAndReview(ctx, &state, spec, planMD, acc, false)

		default:
			return acc, fmt.Errorf("%w: checkpoint %s espera %q, %q ou %q (recebeu %q)",
				ErrInvalidResume, StagePlan, ResumeActionApprove, ResumeActionRevise, ResumeActionCancel, req.Action)
		}

	case state.Status == RunStatusFailedStage || state.Status == RunStatusRunning:
		// Trata `running` órfão em disco como equivalente a `failed_stage` (interrupted).
		switch req.Action {
		case ResumeActionRevise:
			if !w.hasNonEmptyPlan() {
				return acc, fmt.Errorf("%w: revisão exige %s/plan.md já gerado no disco", ErrInvalidResume, StagePlan)
			}
			return w.resumeWithRevise(ctx, &state, req.Message, acc)

		case ResumeActionRetry:
			return w.resumeRetryFromStage(ctx, &state, acc)

		default:
			return acc, fmt.Errorf("%w: estado %q espera %q, %q ou %q (recebeu %q)",
				ErrInvalidResume, state.Status, ResumeActionRetry, ResumeActionRevise, ResumeActionCancel, req.Action)
		}

	default:
		return acc, fmt.Errorf("%w: run em estado %q (checkpoint %q) não aguarda retomada", ErrInvalidResume, state.Status, state.Checkpoint)
	}
}

func (w *Walker) resumeWithRevise(ctx context.Context, state *RunState, rawFeedback string, acc *WalkResult) (*WalkResult, error) {
	feedback := strings.TrimSpace(normalizeLF(rawFeedback))
	if feedback == "" {
		return acc, fmt.Errorf("%w: feedback de revisão vazio para %s", ErrInvalidResume, StagePlan)
	}

	state.RevisionHistory = append(state.RevisionHistory, feedback)
	state.Status = RunStatusRunning
	state.CurrentStage = StagePlan
	state.Checkpoint = ""
	state.LastError = ""
	state.FailedKind = ""
	state.RenderRetries = 0
	state.RenderPlanHash = ""
	state.RenderCompletedDevices = nil
	if err := w.run.SaveState(state); err != nil {
		return acc, err
	}

	planTurn := formatPlanReviseTurn(state.ConversationContext, state.OriginalRequest, state.IntentHistory, state.RevisionHistory)
	return w.runPlanStage(ctx, state, true, planTurn, acc)
}

func (w *Walker) resumeRetryFromStage(ctx context.Context, state *RunState, acc *WalkResult) (*WalkResult, error) {
	targetStage := state.CurrentStage
	if targetStage == "" {
		targetStage = StageIntent
	}

	switch targetStage {
	case StageIntent:
		state.Status = RunStatusRunning
		state.CurrentStage = StageIntent
		state.Checkpoint = ""
		state.LastError = ""
		state.FailedKind = ""
		if err := w.run.SaveState(state); err != nil {
			return acc, err
		}
		isResume := len(state.IntentHistory) > 0
		return w.runIntentStage(ctx, state, isResume, acc)

	case StageEvidence:
		if !w.hasNonEmptyArtifact(StageIntent, "brief.json") {
			state.Status = RunStatusRunning
			state.CurrentStage = StageIntent
			state.Checkpoint = ""
			state.LastError = ""
			state.FailedKind = ""
			if err := w.run.SaveState(state); err != nil {
				return acc, err
			}
			return w.runIntentStage(ctx, state, len(state.IntentHistory) > 0, acc)
		}
		state.Status = RunStatusRunning
		state.CurrentStage = StageEvidence
		state.Checkpoint = ""
		state.LastError = ""
		state.FailedKind = ""
		if err := w.run.SaveState(state); err != nil {
			return acc, err
		}
		return w.runEvidenceAndPlan(ctx, state, acc)

	case StagePlan:
		if !w.hasNonEmptyArtifact(StageEvidence, "evidence.json") {
			if !w.hasNonEmptyArtifact(StageIntent, "brief.json") {
				state.Status = RunStatusRunning
				state.CurrentStage = StageIntent
				state.Checkpoint = ""
				state.LastError = ""
				state.FailedKind = ""
				if err := w.run.SaveState(state); err != nil {
					return acc, err
				}
				return w.runIntentStage(ctx, state, len(state.IntentHistory) > 0, acc)
			}
			state.Status = RunStatusRunning
			state.CurrentStage = StageEvidence
			state.Checkpoint = ""
			state.LastError = ""
			state.FailedKind = ""
			if err := w.run.SaveState(state); err != nil {
				return acc, err
			}
			return w.runEvidenceAndPlan(ctx, state, acc)
		}
		state.Status = RunStatusRunning
		state.CurrentStage = StagePlan
		state.Checkpoint = ""
		state.LastError = ""
		state.FailedKind = ""
		if err := w.run.SaveState(state); err != nil {
			return acc, err
		}
		if len(state.RevisionHistory) > 0 && w.hasNonEmptyPlan() && w.run.HasArtifact(StagePlan, "example.md") {
			planTurn := formatPlanReviseTurn(state.ConversationContext, state.OriginalRequest, state.IntentHistory, state.RevisionHistory)
			return w.runPlanStage(ctx, state, true, planTurn, acc)
		}
		return w.runPlanStage(ctx, state, false, "", acc)

	case StageRender:
		spec, planMD, err := w.prevalidatePlanBeforeRender(state.Tech)
		if err != nil {
			return acc, err
		}
		state.Status = RunStatusRunning
		state.CurrentStage = StageRender
		state.Checkpoint = ""
		state.LastError = ""
		state.FailedKind = ""
		if err := w.run.SaveState(state); err != nil {
			return acc, err
		}
		return w.runRenderValidateAndReview(ctx, state, spec, planMD, acc, true)

	case StageValidate:
		spec, planMD, err := w.prevalidatePlanBeforeRender(state.Tech)
		if err != nil {
			return acc, err
		}
		curHash := hashPlanMarkdown(planMD)
		if curHash == state.RenderPlanHash && w.allExpectedRenderFilesExist(spec) {
			state.Status = RunStatusRunning
			state.CurrentStage = StageValidate
			state.Checkpoint = ""
			state.LastError = ""
			state.FailedKind = ""
			if err := w.run.SaveState(state); err != nil {
				return acc, err
			}
			return w.runValidateThenContinue(ctx, state, spec, planMD, state.RenderRetries, acc)
		}
		state.Status = RunStatusRunning
		state.CurrentStage = StageRender
		state.Checkpoint = ""
		state.LastError = ""
		state.FailedKind = ""
		if err := w.run.SaveState(state); err != nil {
			return acc, err
		}
		return w.runRenderValidateAndReview(ctx, state, spec, planMD, acc, true)

	case StageReview:
		spec, planMD, err := w.prevalidatePlanBeforeRender(state.Tech)
		if err != nil {
			return acc, err
		}
		curHash := hashPlanMarkdown(planMD)
		renderIntact := curHash == state.RenderPlanHash && w.allExpectedRenderFilesExist(spec)
		if renderIntact {
			if rep, ok := w.loadValidationReport(); ok && rep.Pass {
				repCopy := rep
				acc.ValidationReport = &repCopy
				state.Status = RunStatusRunning
				state.CurrentStage = StageReview
				state.Checkpoint = ""
				state.LastError = ""
				state.FailedKind = ""
				if err := w.run.SaveState(state); err != nil {
					return acc, err
				}
				return w.runReviewAndFinish(ctx, state, spec, acc)
			}
			state.Status = RunStatusRunning
			state.CurrentStage = StageValidate
			state.Checkpoint = ""
			state.LastError = ""
			state.FailedKind = ""
			if err := w.run.SaveState(state); err != nil {
				return acc, err
			}
			return w.runValidateThenContinue(ctx, state, spec, planMD, state.RenderRetries, acc)
		}
		state.Status = RunStatusRunning
		state.CurrentStage = StageRender
		state.Checkpoint = ""
		state.LastError = ""
		state.FailedKind = ""
		if err := w.run.SaveState(state); err != nil {
			return acc, err
		}
		return w.runRenderValidateAndReview(ctx, state, spec, planMD, acc, true)

	default:
		return acc, fmt.Errorf("%w: stage %q não suporta retomada", ErrInvalidResume, targetStage)
	}
}

func (w *Walker) runIntentStage(ctx context.Context, state *RunState, isResume bool, acc *WalkResult) (*WalkResult, error) {
	if err := ctx.Err(); err != nil {
		return w.failStage(state, acc, StageIntent, "", StageFailureCanceled, err)
	}

	intentStage, err := w.requireStage(StageIntent)
	if err != nil {
		return w.failStage(state, acc, StageIntent, "", StageFailureOperational, err)
	}

	var userTurn, extra string
	assembleResume := false
	if isResume && len(state.IntentHistory) > 0 {
		userTurn = formatIntentResumeTurn(state.ConversationContext, state.OriginalRequest, state.IntentHistory)
		extra = "- This is a RESUME pass: preserve every single fact from the conversation history, original request, previous `brief.json`, and ALL prior user answers without dropping anything. Never re-ask anything already answered or declined. Put standard operational defaults in `assumptions` and emit `<artifact path=\"questions.md\"></artifact>` once no blocking `Always Ask` facts remain."
		assembleResume = w.run.HasArtifact(StageIntent, "brief.json") && w.run.HasArtifact(StageIntent, "questions.md")
	} else {
		userTurn = formatIntentStartTurn(state.ConversationContext, state.OriginalRequest)
		extra = "- Extract EVERY fact already stated in the conversation history and current request into `known_facts` before deciding if any question is needed. Never ask for information already provided, never ask `Warn, Never Ask` or `Never Ask` items (authentication/passwords, maximum-prefix, FRR version), and put standard operational defaults in `assumptions` instead of asking."
	}

	artifacts, failKind, err := w.executeLLMStage(ctx, intentStage, state.Tech, AssembleOptions{
		Tech:     state.Tech,
		Run:      w.run,
		UserTurn: userTurn,
		Resume:   assembleResume,
	}, extra, acc)
	if err != nil {
		return w.failStage(state, acc, StageIntent, "", failKind, err)
	}

	if q := strings.TrimSpace(artifacts["questions.md"]); q != "" {
		state.Status = RunStatusAwaitingAnswers
		state.CurrentStage = StageIntent
		state.Checkpoint = StageIntent
		state.LastError = ""
		state.FailedKind = ""
		if err := w.run.SaveState(state); err != nil {
			return w.failStage(state, acc, StageIntent, "", StageFailureOperational, err)
		}
		acc.State = *state
		acc.Status = state.Status
		acc.Checkpoint = StageIntent
		acc.Message = FormatIntentCheckpoint(q)
		return acc, nil
	}

	return w.runEvidenceAndPlan(ctx, state, acc)
}

func (w *Walker) runEvidenceAndPlan(ctx context.Context, state *RunState, acc *WalkResult) (*WalkResult, error) {
	if err := ctx.Err(); err != nil {
		return w.failStage(state, acc, StageEvidence, "", StageFailureCanceled, err)
	}

	state.CurrentStage = StageEvidence
	if err := w.run.SaveState(state); err != nil {
		return w.failStage(state, acc, StageEvidence, "", StageFailureOperational, err)
	}

	w.notifyStage(StageEvidence)
	evOut, err := w.evidence(ctx, w.run, EvidenceOptions{
		Tech:      state.Tech,
		Retriever: w.retriever,
	})
	if err != nil {
		kind := StageFailureOperational
		if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			kind = StageFailureCanceled
		}
		return w.failStage(state, acc, StageEvidence, "", kind, err)
	}
	if evOut != nil && evOut.Warning != "" {
		acc.Warnings = appendUniqueString(acc.Warnings, evOut.Warning)
	}

	return w.runPlanStage(ctx, state, false, "", acc)
}

func (w *Walker) runPlanStage(ctx context.Context, state *RunState, isResume bool, feedback string, acc *WalkResult) (*WalkResult, error) {
	if err := ctx.Err(); err != nil {
		return w.failStage(state, acc, StagePlan, "", StageFailureCanceled, err)
	}

	planStage, err := w.requireStage(StagePlan)
	if err != nil {
		return w.failStage(state, acc, StagePlan, "", StageFailureOperational, err)
	}

	state.CurrentStage = StagePlan
	if err := w.run.SaveState(state); err != nil {
		return w.failStage(state, acc, StagePlan, "", StageFailureOperational, err)
	}

	extra := ""
	if isResume {
		extra = "- This is a REVISE pass: update the previous `plan.md` and `example.md` to apply the user's feedback while keeping all unchanged decisions and all 7 exact English `##` headings in order."
	}

	artifacts, failKind, err := w.executeLLMStage(ctx, planStage, state.Tech, AssembleOptions{
		Tech:     state.Tech,
		Run:      w.run,
		UserTurn: feedback,
		Resume:   isResume,
	}, extra, acc)
	if err != nil {
		return w.failStage(state, acc, StagePlan, "", failKind, err)
	}

	planMD := artifacts["plan.md"]
	exampleMD := artifacts["example.md"]
	secWarn := HasSecurityRegression(planMD)

	state.Status = RunStatusAwaitingApproval
	state.CurrentStage = StagePlan
	state.Checkpoint = StagePlan
	state.LastError = ""
	state.FailedKind = ""
	if err := w.run.SaveState(state); err != nil {
		return w.failStage(state, acc, StagePlan, "", StageFailureOperational, err)
	}

	stageDir, _ := w.run.StageDir(StagePlan)
	acc.State = *state
	acc.Status = state.Status
	acc.Checkpoint = StagePlan
	acc.SecurityWarning = secWarn
	acc.Message = FormatPlanCheckpoint(planMD, exampleMD, stageDir, secWarn)
	return acc, nil
}

func (w *Walker) runRenderValidateAndReview(
	ctx context.Context,
	state *RunState,
	spec PlanRenderSpec,
	planMD string,
	acc *WalkResult,
	allowPartialReuse bool,
) (*WalkResult, error) {
	renderStage, err := w.requireStage(StageRender)
	if err != nil {
		return w.failStage(state, acc, StageRender, "", StageFailureOperational, err)
	}

	curHash := hashPlanMarkdown(planMD)
	startRoundTrip := 0
	var prevReport *ValidationReport

	if allowPartialReuse && curHash == state.RenderPlanHash {
		verified := w.verifyCompletedDevicesOnDisk(spec, state.RenderCompletedDevices)
		if state.RenderRetries > 0 {
			if rep, ok := w.loadValidationReport(); ok && len(verified) > 0 {
				startRoundTrip = state.RenderRetries
				repCopy := rep
				prevReport = &repCopy
				state.RenderCompletedDevices = verified
				if err := w.run.SaveState(state); err != nil {
					return w.failStage(state, acc, StageRender, "", StageFailureOperational, err)
				}
			} else {
				// Sem report.json consistente ou sem progresso válido: recomeça do zero.
				if err := w.resetRenderProgress(state, curHash); err != nil {
					return w.failStage(state, acc, StageRender, "", StageFailureOperational, err)
				}
			}
		} else if len(verified) > 0 {
			state.RenderCompletedDevices = verified
			if err := w.run.SaveState(state); err != nil {
				return w.failStage(state, acc, StageRender, "", StageFailureOperational, err)
			}
		} else {
			if err := w.resetRenderProgress(state, curHash); err != nil {
				return w.failStage(state, acc, StageRender, "", StageFailureOperational, err)
			}
		}
	} else {
		if err := w.resetRenderProgress(state, curHash); err != nil {
			return w.failStage(state, acc, StageRender, "", StageFailureOperational, err)
		}
	}

	for roundTrip := startRoundTrip; roundTrip <= w.maxRenderRetries; roundTrip++ {
		if err := ctx.Err(); err != nil {
			return w.failStage(state, acc, StageRender, "", StageFailureCanceled, err)
		}

		state.CurrentStage = StageRender
		state.RenderRetries = roundTrip
		state.RenderPlanHash = curHash
		if err := w.run.SaveState(state); err != nil {
			return w.failStage(state, acc, StageRender, "", StageFailureOperational, err)
		}

		if err := w.runRenderPass(ctx, renderStage, state, spec, roundTrip, prevReport, acc); err != nil {
			var se *StageError
			if errors.As(err, &se) {
				return acc, se
			}
			return w.failStage(state, acc, StageRender, "", StageFailureOperational, err)
		}

		valOut, done, res, vErr := w.runValidateStep(ctx, state, roundTrip, acc)
		if vErr != nil {
			return res, vErr
		}
		if done {
			return res, nil
		}
		if valOut.Report.Pass {
			return w.runReviewAndFinish(ctx, state, spec, acc)
		}

		// Prepara o próximo round-trip cirúrgico (roundTrip + 1): marca dispositivos
		// saudáveis como já concluídos e re-renderiza apenas os afetados por SeverityError.
		repCopy := valOut.Report
		prevReport = &repCopy
		affected := selectAffectedDevices(spec, repCopy.Findings)
		state.RenderCompletedDevices = healthyDeviceKeys(spec, affected)
		state.RenderRetries = roundTrip + 1
		if err := w.run.SaveState(state); err != nil {
			return w.failStage(state, acc, StageRender, "", StageFailureOperational, err)
		}
	}

	return w.runReviewAndFinish(ctx, state, spec, acc)
}

func (w *Walker) runValidateThenContinue(
	ctx context.Context,
	state *RunState,
	spec PlanRenderSpec,
	planMD string,
	roundTrip int,
	acc *WalkResult,
) (*WalkResult, error) {
	valOut, done, res, vErr := w.runValidateStep(ctx, state, roundTrip, acc)
	if vErr != nil {
		return res, vErr
	}
	if done {
		return res, nil
	}
	if valOut.Report.Pass {
		return w.runReviewAndFinish(ctx, state, spec, acc)
	}

	// Continua para o próximo round-trip cirúrgico no 04-render.
	repCopy := valOut.Report
	affected := selectAffectedDevices(spec, repCopy.Findings)
	state.RenderCompletedDevices = healthyDeviceKeys(spec, affected)
	state.RenderRetries = roundTrip + 1
	state.CurrentStage = StageRender
	if err := w.run.SaveState(state); err != nil {
		return w.failStage(state, acc, StageRender, "", StageFailureOperational, err)
	}
	return w.runRenderValidateAndReview(ctx, state, spec, planMD, acc, true)
}

func (w *Walker) runValidateStep(
	ctx context.Context,
	state *RunState,
	roundTrip int,
	acc *WalkResult,
) (*ValidateOutcome, bool, *WalkResult, error) {
	if err := ctx.Err(); err != nil {
		res, fErr := w.failStage(state, acc, StageValidate, "", StageFailureCanceled, err)
		return nil, false, res, fErr
	}

	state.CurrentStage = StageValidate
	state.RenderRetries = roundTrip
	if err := w.run.SaveState(state); err != nil {
		res, fErr := w.failStage(state, acc, StageValidate, "", StageFailureOperational, err)
		return nil, false, res, fErr
	}

	w.notifyStage(StageValidate)
	valOut, err := w.validate(ctx, w.run, ValidateOptions{
		RoundTrip:       roundTrip,
		DaemonValidator: w.daemonValidator,
		Runtime:         w.runtimeOpts,
	})
	if err != nil {
		kind := StageFailureOperational
		if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			kind = StageFailureCanceled
		}
		res, fErr := w.failStage(state, acc, StageValidate, "", kind, err)
		return nil, false, res, fErr
	}
	if valOut == nil {
		res, fErr := w.failStage(state, acc, StageValidate, "", StageFailureOperational, errors.New("resultado de validação nulo"))
		return nil, false, res, fErr
	}
	if valOut.Warning != "" {
		acc.Warnings = appendUniqueString(acc.Warnings, valOut.Warning)
	}

	repCopy := valOut.Report
	acc.ValidationReport = &repCopy

	if !valOut.Report.Pass && roundTrip >= w.maxRenderRetries {
		state.Status = RunStatusFailedValidation
		state.CurrentStage = StageValidate
		state.Checkpoint = ""
		state.RenderRetries = roundTrip
		state.LastError = ""
		state.FailedKind = ""
		if err := w.run.SaveState(state); err != nil {
			res, fErr := w.failStage(state, acc, StageValidate, "", StageFailureOperational, err)
			return nil, false, res, fErr
		}
		acc.State = *state
		acc.Status = state.Status
		acc.Checkpoint = ""
		acc.Message = FormatValidationFailure(valOut.Report)
		return valOut, true, acc, nil
	}

	return valOut, false, acc, nil
}

func (w *Walker) runReviewAndFinish(ctx context.Context, state *RunState, spec PlanRenderSpec, acc *WalkResult) (*WalkResult, error) {
	if err := ctx.Err(); err != nil {
		return w.failStage(state, acc, StageReview, "", StageFailureCanceled, err)
	}

	reviewStage, err := w.requireStage(StageReview)
	if err != nil {
		return w.failStage(state, acc, StageReview, "", StageFailureOperational, err)
	}

	state.CurrentStage = StageReview
	if err := w.run.SaveState(state); err != nil {
		return w.failStage(state, acc, StageReview, "", StageFailureOperational, err)
	}

	reviewArtifacts, failKind, err := w.executeLLMStage(ctx, reviewStage, state.Tech, AssembleOptions{
		Tech: state.Tech,
		Run:  w.run,
	}, "", acc)
	if err != nil {
		return w.failStage(state, acc, StageReview, "", failKind, err)
	}

	// Coleta autoritativa: exclusivamente os caminhos declarados em PlanRenderSpec + README.md.
	expectedPaths := spec.ExpectedPaths()
	rendered := make(map[string]string, len(expectedPaths)+1)
	renderedOrder := make([]string, 0, len(expectedPaths)+1)
	for _, relPath := range expectedPaths {
		text, rErr := w.run.ReadArtifactText(StageRender, relPath)
		if rErr != nil {
			return w.failStage(state, acc, StageReview, "", StageFailureOperational, fmt.Errorf("artefato planejado %s ausente em %s: %w", relPath, StageRender, rErr))
		}
		rendered[relPath] = text
		renderedOrder = append(renderedOrder, relPath)
	}
	if readme, ok := reviewArtifacts["README.md"]; ok && strings.TrimSpace(readme) != "" {
		norm := normalizeLF(readme)
		if !strings.HasSuffix(norm, "\n") {
			norm += "\n"
		}
		rendered["README.md"] = norm
		renderedOrder = append(renderedOrder, "README.md")
	}

	state.Status = RunStatusCompleted
	state.CurrentStage = StageReview
	state.Checkpoint = ""
	state.LastError = ""
	state.FailedKind = ""
	if err := w.run.SaveState(state); err != nil {
		return w.failStage(state, acc, StageReview, "", StageFailureOperational, err)
	}

	acc.State = *state
	acc.Status = state.Status
	acc.Checkpoint = ""
	acc.RenderedFiles = rendered
	acc.RenderedOrder = renderedOrder
	acc.Review = reviewArtifacts["review.md"]
	acc.Message = acc.Review
	return acc, nil
}

func (w *Walker) runRenderPass(
	ctx context.Context,
	renderStage Stage,
	state *RunState,
	spec PlanRenderSpec,
	roundTrip int,
	prevReport *ValidationReport,
	acc *WalkResult,
) error {
	if w.llm == nil {
		_, err := w.failStage(state, acc, StageRender, "", StageFailureOperational, errors.New("cliente LLM não configurado no Walker"))
		return err
	}

	completedSet := make(map[string]bool, len(state.RenderCompletedDevices))
	for _, k := range state.RenderCompletedDevices {
		completedSet[k] = true
	}

	var pending []DeviceRenderTarget
	for _, tgt := range spec.Targets {
		if !completedSet[renderDeviceKey(tgt)] {
			pending = append(pending, tgt)
		}
	}

	retryExtraNotes := ""
	if roundTrip > 0 {
		retryExtraNotes = "- This is a RETRY pass: fix ONLY the validation findings reported for this target device in `report.json` without rewriting unaffected sections. NEVER include line numbers in your emitted `<artifact>` content."
	}

	for i, tgt := range pending {
		if err := ctx.Err(); err != nil {
			_, fErr := w.failStage(state, acc, StageRender, tgt.Slug, StageFailureCanceled, err)
			return fErr
		}

		stageLabel := StageRender
		if spec.IsMulti {
			w.notifyStage(fmt.Sprintf("%s — %s, %d/%d", StageRender, tgt.Slug, i+1, len(pending)))
			stageLabel = fmt.Sprintf("%s (%s)", StageRender, tgt.Slug)
		} else {
			w.notifyStage(StageRender)
		}

		var prevBare map[string]string
		var devFindings []validate.Finding
		if roundTrip > 0 {
			prevBare = w.readDevicePreviousArtifacts(tgt, spec.IsMulti)
			if prevReport != nil {
				devFindings = filterFindingsForDevice(prevReport.Findings, tgt, spec.IsMulti)
			}
		}

		stageCtx, err := AssembleRenderDeviceContext(
			w.agent,
			renderStage,
			state.Tech,
			w.run,
			tgt,
			spec.IsMulti,
			prevBare,
			devFindings,
			retryExtraNotes,
		)
		if err != nil {
			_, fErr := w.failStage(state, acc, StageRender, tgt.Slug, StageFailureOperational, fmt.Errorf("montando contexto: %w", err))
			return fErr
		}

		bareFiles, failKind, err := w.executeRenderDevice(ctx, stageLabel, stageCtx, tgt, acc)
		if err != nil {
			_, fErr := w.failStage(state, acc, StageRender, tgt.Slug, failKind, err)
			return fErr
		}

		payloads := make(map[string][]byte, len(bareFiles))
		for base, content := range bareFiles {
			relPath := base
			if spec.IsMulti && tgt.Slug != "" {
				relPath = tgt.Slug + "/" + base
			}
			norm := normalizeLF(content)
			if strings.TrimSpace(norm) == "" {
				payloads[relPath] = []byte{}
			} else {
				if !strings.HasSuffix(norm, "\n") {
					norm += "\n"
				}
				payloads[relPath] = []byte(norm)
			}
		}

		if err := w.run.WriteStageFiles(StageRender, payloads); err != nil {
			_, fErr := w.failStage(state, acc, StageRender, tgt.Slug, StageFailureOperational, fmt.Errorf("gravando artefatos: %w", err))
			return fErr
		}

		state.RenderCompletedDevices = appendUniqueString(state.RenderCompletedDevices, renderDeviceKey(tgt))
		if err := w.run.SaveState(state); err != nil {
			_, fErr := w.failStage(state, acc, StageRender, tgt.Slug, StageFailureOperational, err)
			return fErr
		}
	}

	return nil
}

func (w *Walker) executeRenderDevice(
	ctx context.Context,
	stageLabel string,
	stageCtx *StageContext,
	target DeviceRenderTarget,
	acc *WalkResult,
) (map[string]string, StageFailureKind, error) {
	baseMessages := []StageMessage{
		{Role: "system", Content: stageCtx.SystemPrompt},
		{Role: "user", Content: stageCtx.UserPrompt},
	}
	messages := slices.Clone(baseMessages)

	stageCallCtx := withStageLabel(ctx, stageLabel)
	for attempt := 1; attempt <= w.maxFormatAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, StageFailureCanceled, err
		}

		resp, err := w.llm(stageCallCtx, messages)
		appendThinkingSessions(acc, resp.Thinking, stageLabel)
		acc.Usage = SumUsage(acc.Usage, resp.Usage)
		acc.ContextPeak = MaxContextPeak(acc.ContextPeak, resp.Usage)

		if err != nil {
			if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				if ctx.Err() != nil {
					return nil, StageFailureCanceled, ctx.Err()
				}
				return nil, StageFailureCanceled, err
			}
			return nil, StageFailureLLM, fmt.Errorf("tentativa %d: chamada LLM falhou: %w", attempt, err)
		}

		bareFiles, _, parseErr := ParseDeviceArtifactEnvelope(resp.Text, target)
		if parseErr != nil {
			if attempt == w.maxFormatAttempts {
				return nil, StageFailureFormat, fmt.Errorf("após %d tentativa(s): %w", attempt, parseErr)
			}
			// Janela deslizante de 1 tentativa falha.
			messages = []StageMessage{
				baseMessages[0],
				baseMessages[1],
				{Role: "assistant", Content: resp.Text},
				{Role: "user", Content: FormatRenderDeviceCorrectionPrompt(parseErr, nil, target)},
			}
			continue
		}

		auditErrs := auditRenderDevice(target, bareFiles)
		if len(auditErrs) > 0 {
			if attempt == w.maxFormatAttempts {
				return nil, StageFailureAudit, fmt.Errorf("após %d tentativa(s): %w: %s", attempt, ErrStageAudit, strings.Join(auditErrs, "; "))
			}
			// Janela deslizante de 1 tentativa falha.
			messages = []StageMessage{
				baseMessages[0],
				baseMessages[1],
				{Role: "assistant", Content: resp.Text},
				{Role: "user", Content: FormatRenderDeviceCorrectionPrompt(nil, auditErrs, target)},
			}
			continue
		}

		return bareFiles, "", nil
	}

	return nil, StageFailureOperational, errors.New("tentativas esgotadas")
}

func (w *Walker) executeLLMStage(ctx context.Context, st Stage, tech string, opts AssembleOptions, extraNotes string, acc *WalkResult) (map[string]string, StageFailureKind, error) {
	if err := ctx.Err(); err != nil {
		return nil, StageFailureCanceled, err
	}
	if w.llm == nil {
		return nil, StageFailureOperational, errors.New("cliente LLM não configurado no Walker")
	}

	w.notifyStage(st.Name)

	stageCtx, err := AssembleStageContext(w.agent, st, opts)
	if err != nil {
		return nil, StageFailureOperational, fmt.Errorf("montando contexto: %w", err)
	}

	policy := ClassifyStageOutputs(st)
	sysPrompt := stageCtx.SystemPrompt + "\n\n---\n\n" + FormatOutputContractBlock(policy, extraNotes)

	baseMessages := []StageMessage{
		{Role: "system", Content: sysPrompt},
		{Role: "user", Content: stageCtx.UserPrompt},
	}
	messages := slices.Clone(baseMessages)

	stageCallCtx := withStageLabel(ctx, st.Name)
	for attempt := 1; attempt <= w.maxFormatAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, StageFailureCanceled, err
		}

		resp, err := w.llm(stageCallCtx, messages)
		appendThinkingSessions(acc, resp.Thinking, st.Name)
		acc.Usage = SumUsage(acc.Usage, resp.Usage)
		acc.ContextPeak = MaxContextPeak(acc.ContextPeak, resp.Usage)

		if err != nil {
			if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				if ctx.Err() != nil {
					return nil, StageFailureCanceled, ctx.Err()
				}
				return nil, StageFailureCanceled, err
			}
			return nil, StageFailureLLM, fmt.Errorf("tentativa %d: chamada LLM falhou: %w", attempt, err)
		}

		artifacts, parseErr := ParseArtifactEnvelope(resp.Text, policy)
		if parseErr != nil {
			if attempt == w.maxFormatAttempts {
				return nil, StageFailureFormat, fmt.Errorf("após %d tentativa(s): %w", attempt, parseErr)
			}
			// Janela deslizante de 1 tentativa falha (sem empilhar histórico).
			messages = []StageMessage{
				baseMessages[0],
				baseMessages[1],
				{Role: "assistant", Content: resp.Text},
				{Role: "user", Content: FormatCorrectionPrompt(parseErr, nil, policy)},
			}
			continue
		}

		auditErrs := AuditStageArtifacts(w.agent, st, tech, w.run, artifacts)
		if len(auditErrs) > 0 {
			if attempt == w.maxFormatAttempts {
				return nil, StageFailureAudit, fmt.Errorf("após %d tentativa(s): %w: %s", attempt, ErrStageAudit, strings.Join(auditErrs, "; "))
			}
			// Janela deslizante de 1 tentativa falha (sem empilhar histórico).
			messages = []StageMessage{
				baseMessages[0],
				baseMessages[1],
				{Role: "assistant", Content: resp.Text},
				{Role: "user", Content: FormatCorrectionPrompt(nil, auditErrs, policy)},
			}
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
			return nil, StageFailureOperational, fmt.Errorf("gravando artefatos: %w", err)
		}
		return artifacts, "", nil
	}

	return nil, StageFailureOperational, errors.New("tentativas esgotadas")
}

func appendThinkingSessions(acc *WalkResult, sessions []history.ThinkingSession, defaultLabel string) {
	for _, sess := range sessions {
		if strings.TrimSpace(sess.Content) == "" {
			continue
		}
		if sess.ID == "" {
			sess.ID = uuid.NewString()
		}
		if sess.Label == "" {
			sess.Label = defaultLabel
		}
		acc.Thinking = append(acc.Thinking, sess)
	}
}

func (w *Walker) failStage(state *RunState, acc *WalkResult, stage, device string, kind StageFailureKind, cause error) (*WalkResult, error) {
	if kind == "" {
		kind = StageFailureOperational
	}
	state.Status = RunStatusFailedStage
	state.CurrentStage = stage
	state.Checkpoint = ""
	state.LastError = cause.Error()
	state.FailedKind = kind

	saveErr := w.run.SaveState(state)
	acc.State = *state
	acc.Status = state.Status
	acc.Checkpoint = ""

	return acc, &StageError{
		Stage:       stage,
		Device:      device,
		Kind:        kind,
		Recoverable: saveErr == nil,
		HasPlan:     w.hasNonEmptyPlan(),
		Cause:       cause,
	}
}

func (w *Walker) prevalidatePlanBeforeRender(tech string) (PlanRenderSpec, string, error) {
	planMD, err := w.run.ReadArtifactText(StagePlan, "plan.md")
	if err != nil || strings.TrimSpace(planMD) == "" {
		return PlanRenderSpec{}, "", fmt.Errorf("%w: %s/plan.md ausente ou vazio no disco", ErrInvalidResume, StagePlan)
	}
	spec, err := ValidatePlanStructureForRender(planMD)
	if err != nil {
		return PlanRenderSpec{}, "", fmt.Errorf("%w: edição em %s/plan.md inválida: %v", ErrInvalidResume, StagePlan, err)
	}
	renderStage, err := w.requireStage(StageRender)
	if err != nil {
		return PlanRenderSpec{}, "", err
	}
	if err := w.validatePlanExampleBeforeRender(renderStage, tech); err != nil {
		return PlanRenderSpec{}, "", err
	}
	return spec, planMD, nil
}

func (w *Walker) resetRenderProgress(state *RunState, planHash string) error {
	if err := w.run.ClearStage(StageRender); err != nil {
		return err
	}
	state.RenderRetries = 0
	state.RenderPlanHash = planHash
	state.RenderCompletedDevices = nil
	return w.run.SaveState(state)
}

func (w *Walker) verifyCompletedDevicesOnDisk(spec PlanRenderSpec, completed []string) []string {
	if len(completed) == 0 {
		return nil
	}
	doneSet := make(map[string]bool, len(completed))
	for _, k := range completed {
		doneSet[k] = true
	}
	var verified []string
	for _, tgt := range spec.Targets {
		key := renderDeviceKey(tgt)
		if !doneSet[key] {
			continue
		}
		allOK := true
		for _, base := range tgt.Files {
			relPath := base
			if spec.IsMulti && tgt.Slug != "" {
				relPath = tgt.Slug + "/" + base
			}
			if !w.hasNonEmptyArtifact(StageRender, relPath) {
				allOK = false
				break
			}
		}
		if allOK {
			verified = append(verified, key)
		}
	}
	return verified
}

func (w *Walker) allExpectedRenderFilesExist(spec PlanRenderSpec) bool {
	for _, relPath := range spec.ExpectedPaths() {
		if !w.hasNonEmptyArtifact(StageRender, relPath) {
			return false
		}
	}
	return len(spec.ExpectedPaths()) > 0
}

func (w *Walker) readDevicePreviousArtifacts(tgt DeviceRenderTarget, isMulti bool) map[string]string {
	prev := make(map[string]string, len(tgt.Files))
	for _, base := range tgt.Files {
		relPath := base
		if isMulti && tgt.Slug != "" {
			relPath = tgt.Slug + "/" + base
		}
		if txt, err := w.run.ReadArtifactText(StageRender, relPath); err == nil {
			prev[base] = txt
		}
	}
	return prev
}

func (w *Walker) loadValidationReport() (ValidationReport, bool) {
	raw, err := w.run.ReadArtifact(StageValidate, "report.json")
	if err != nil {
		return ValidationReport{}, false
	}
	var rep ValidationReport
	if err := json.Unmarshal(raw, &rep); err != nil {
		return ValidationReport{}, false
	}
	return rep, true
}

func (w *Walker) hasNonEmptyPlan() bool {
	return w.hasNonEmptyArtifact(StagePlan, "plan.md")
}

func (w *Walker) hasNonEmptyArtifact(stage, name string) bool {
	txt, err := w.run.ReadArtifactText(stage, name)
	return err == nil && strings.TrimSpace(txt) != ""
}

func hashPlanMarkdown(planMD string) string {
	sum := sha256.Sum256([]byte(normalizeLF(planMD)))
	return hex.EncodeToString(sum[:])
}

func renderDeviceKey(tgt DeviceRenderTarget) string {
	if tgt.Slug != "" {
		return tgt.Slug
	}
	return renderRootDeviceKey
}

func selectAffectedDevices(spec PlanRenderSpec, findings []validate.Finding) map[string]bool {
	known := make(map[string]bool, len(spec.Targets))
	for _, t := range spec.Targets {
		known[renderDeviceKey(t)] = true
	}
	allDevices := func() map[string]bool {
		out := make(map[string]bool, len(spec.Targets))
		for _, t := range spec.Targets {
			out[renderDeviceKey(t)] = true
		}
		return out
	}

	affected := make(map[string]bool)
	errorCount := 0
	for _, f := range findings {
		if f.Severity != validate.SeverityError {
			continue
		}
		errorCount++
		normFile := strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(f.File), `\`, "/"), "./")
		if normFile == "" {
			return allDevices()
		}
		if !spec.IsMulti {
			affected[renderRootDeviceKey] = true
			continue
		}
		slash := strings.IndexByte(normFile, '/')
		if slash <= 0 {
			return allDevices()
		}
		slug := normFile[:slash]
		if !known[slug] {
			return allDevices()
		}
		affected[slug] = true
	}
	if errorCount == 0 || len(affected) == 0 {
		return allDevices()
	}
	return affected
}

func healthyDeviceKeys(spec PlanRenderSpec, affected map[string]bool) []string {
	var out []string
	for _, t := range spec.Targets {
		key := renderDeviceKey(t)
		if !affected[key] {
			out = append(out, key)
		}
	}
	return out
}

func filterFindingsForDevice(findings []validate.Finding, target DeviceRenderTarget, isMulti bool) []validate.Finding {
	if !isMulti {
		return slices.Clone(findings)
	}
	prefix := target.Slug + "/"
	var out []validate.Finding
	for _, f := range findings {
		normFile := strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(f.File), `\`, "/"), "./")
		if normFile == "" || strings.HasPrefix(normFile, prefix) {
			out = append(out, f)
		}
	}
	return out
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

func formatIntentStartTurn(convCtx, userReq string) string {
	userReq = strings.TrimSpace(userReq)
	convCtx = strings.TrimSpace(convCtx)
	if convCtx == "" {
		return userReq
	}
	return fmt.Sprintf(
		"Conversation history (previous messages already exchanged in this conversation — treat all facts stated here as already known and do NOT ask again for anything already provided):\n%s\n\nCurrent user request:\n%s",
		convCtx,
		userReq,
	)
}

func formatIntentResumeTurn(convCtx, originalRequest string, history []IntentTurn) string {
	var b strings.Builder
	if c := strings.TrimSpace(convCtx); c != "" {
		b.WriteString("Conversation history (prior to this run — treat all facts stated here as already known):\n")
		b.WriteString(c)
		b.WriteString("\n\n")
	}
	b.WriteString("Original request:\n")
	b.WriteString(strings.TrimSpace(originalRequest))

	if len(history) == 1 {
		b.WriteString("\n\nUser answers to questions.md:\n")
		b.WriteString(strings.TrimSpace(history[0].Answer))
		return b.String()
	}

	if len(history) > 1 {
		b.WriteString("\n\nPrevious Q&A rounds in this run (preserve ALL facts answered here):\n")
		for i, turn := range history[:len(history)-1] {
			fmt.Fprintf(&b, "--- Round %d ---\n", i+1)
			if turn.Questions != "" {
				b.WriteString("Questions asked:\n")
				b.WriteString(turn.Questions)
				b.WriteString("\n")
			}
			b.WriteString("User answer:\n")
			b.WriteString(strings.TrimSpace(turn.Answer))
			b.WriteString("\n\n")
		}
		b.WriteString("Latest user answers to questions.md:\n")
		b.WriteString(strings.TrimSpace(history[len(history)-1].Answer))
	}
	return b.String()
}

func formatPlanReviseTurn(convCtx, originalRequest string, intentHistory []IntentTurn, revisions []string) string {
	if len(revisions) == 0 {
		return ""
	}
	latest := strings.TrimSpace(revisions[len(revisions)-1])
	if strings.TrimSpace(convCtx) == "" && len(intentHistory) == 0 && len(revisions) == 1 {
		return latest
	}
	var b strings.Builder
	if c := strings.TrimSpace(convCtx); c != "" {
		b.WriteString("Conversation history (prior to this run):\n")
		b.WriteString(c)
		b.WriteString("\n\n")
	}
	if req := strings.TrimSpace(originalRequest); req != "" {
		b.WriteString("Original request:\n")
		b.WriteString(req)
		b.WriteString("\n\n")
	}
	if len(intentHistory) > 0 {
		b.WriteString("User answers during 01-intent:\n")
		for i, t := range intentHistory {
			fmt.Fprintf(&b, "- Round %d: %s\n", i+1, strings.TrimSpace(t.Answer))
		}
		b.WriteString("\n")
	}
	if len(revisions) > 1 {
		b.WriteString("Previous plan revision requests (keep all still-applicable changes):\n")
		for i, rev := range revisions[:len(revisions)-1] {
			fmt.Fprintf(&b, "- Revision %d: %s\n", i+1, strings.TrimSpace(rev))
		}
		b.WriteString("\n")
	}
	b.WriteString("Current plan revision request:\n")
	b.WriteString(latest)
	return b.String()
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
