package turn

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	agentapi "github.com/Gabriel-Araujo/network_agent/internal/agent"
	"github.com/Gabriel-Araujo/network_agent/internal/agent/rag"
	"github.com/Gabriel-Araujo/network_agent/internal/agents"
	"github.com/Gabriel-Araujo/network_agent/internal/history"
	"github.com/Gabriel-Araujo/network_agent/internal/skills/classifier"
	"github.com/Gabriel-Araujo/network_agent/internal/tools"
	filetools "github.com/Gabriel-Araujo/network_agent/internal/tools/file"
)

const builderSubagentName = "builder"

// ThinkingEvent re-exporta o evento de streaming de raciocínio do pacote agent
// para que chamadores (como cmd/ui) recebam deltas ao vivo sem depender
// diretamente do contrato interno de streaming.
type ThinkingEvent = agentapi.ThinkingEvent

// Option configura comportamento opcional de um turno em Run sem quebrar
// chamadores legados (como cmd/cli e testes existentes).
type Option func(*runOptions)

type runOptions struct {
	conversationID string
	statusFunc     func(string)
	thinkingFunc   agentapi.ThinkingFunc
}

// WithConversationID vincula o turno à Conversa dona (usado pela UI para
// isolar Runs pausadas do Builder entre Abas/Conversas). Vazio no CLI.
func WithConversationID(id string) Option {
	return func(o *runOptions) {
		o.conversationID = strings.TrimSpace(id)
	}
}

// WithStatusFunc registra um callback de progresso de Stage do Builder
// (conectado ao emitStatus da UI durante travessias multi-estágio).
func WithStatusFunc(fn func(string)) Option {
	return func(o *runOptions) {
		o.statusFunc = fn
	}
}

// WithThinkingFunc registra um callback para receber sessões de Thinking em
// tempo real durante chamadas de resposta (Subagente single-turn e Stages LLM
// do Pipeline do Builder).
func WithThinkingFunc(fn agentapi.ThinkingFunc) Option {
	return func(o *runOptions) {
		o.thinkingFunc = fn
	}
}

var (
	builderHooksMu         sync.RWMutex
	builderChunkRetriever  agents.ChunkRetrieverFunc
	builderDaemonValidator agents.DaemonValidatorFunc
)

// SetBuilderHooks substitui as dependências externas de 02-evidence (RAG) e
// 05-validate (Carga em daemon) usadas pelo Walker do Builder durante testes
// offline (evitando Postgres e Podman), devolvendo uma função para restaurar.
func SetBuilderHooks(retriever agents.ChunkRetrieverFunc, validator agents.DaemonValidatorFunc) (restore func()) {
	builderHooksMu.Lock()
	prevRet := builderChunkRetriever
	prevVal := builderDaemonValidator
	builderChunkRetriever = retriever
	builderDaemonValidator = validator
	builderHooksMu.Unlock()

	return func() {
		builderHooksMu.Lock()
		builderChunkRetriever = prevRet
		builderDaemonValidator = prevVal
		builderHooksMu.Unlock()
	}
}

func currentBuilderHooks() (agents.ChunkRetrieverFunc, agents.DaemonValidatorFunc) {
	builderHooksMu.RLock()
	defer builderHooksMu.RUnlock()
	return builderChunkRetriever, builderDaemonValidator
}

var intentResumeList = classifier.List{
	Name: "intent_action",
	Values: []classifier.Value{
		{
			Name:        "answer",
			Description: "Answers, clarifies, accepts defaults, or declines optional features in response to the pending questions (including short replies like 'não', 'padrão', 'default', 'sem VRF', IP addresses, ASNs, router IDs, interfaces, prefixes). Saying 'no' to a technical option is 'answer', NOT 'cancel'",
		},
		{
			Name:        "cancel",
			Description: "Explicitly asks to cancel, abort, or abandon the entire configuration build (e.g., 'cancelar', 'abortar', 'desisto', 'esquece a configuração')",
		},
		{
			Name:        "aside",
			Description: "Asks an unrelated conceptual or educational question while keeping the build paused",
		},
	},
}

var planResumeList = classifier.List{
	Name: "plan_action",
	Values: []classifier.Value{
		{
			Name:        "approve",
			Description: "Approves or confirms the proposed plan to proceed with generating and validating the FRR configuration",
		},
		{
			Name:        "revise",
			Description: "Requests changes, additions, removals, or corrections to the proposed plan before generating the configuration",
		},
		{
			Name:        "cancel",
			Description: "Explicitly asks to cancel, abort, or abandon the entire configuration build",
		},
		{
			Name:        "aside",
			Description: "Asks an unrelated conceptual or educational question unrelated to approving or changing the plan while keeping the build paused",
		},
	},
}

var failedStageWithPlanResumeList = classifier.List{
	Name: "failed_stage_action",
	Values: []classifier.Value{
		{
			Name:        "retry",
			Description: "Asks to retry, resume, continue, or re-run the interrupted/failed Builder stage (e.g., 'tente novamente', 'continuar', 'retomar', 'aprovar')",
		},
		{
			Name:        "revise",
			Description: "Requests changes, additions, removals, or adjustments to the existing configuration plan before retrying",
		},
		{
			Name:        "cancel",
			Description: "Explicitly asks to cancel, abort, or abandon the entire configuration build",
		},
		{
			Name:        "aside",
			Description: "Asks an unrelated conceptual or educational question while keeping the failed build state intact for later retry",
		},
	},
}

var failedStageNoPlanResumeList = classifier.List{
	Name: "failed_stage_action",
	Values: []classifier.Value{
		{
			Name:        "retry",
			Description: "Asks to retry, resume, continue, or re-run the interrupted/failed Builder stage (e.g., 'tente novamente', 'continuar', 'retomar')",
		},
		{
			Name:        "cancel",
			Description: "Explicitly asks to cancel, abort, or abandon the entire configuration build",
		},
		{
			Name:        "aside",
			Description: "Asks an unrelated conceptual or educational question while keeping the failed build state intact for later retry",
		},
	},
}

// daemonToTechPack mapeia daemons FRR que têm relação 1:1 com Tech packs
// instalados para desempate quando Protocol vem vazio.
var daemonToTechPack = map[string]string{
	"bgpd":  "bgp",
	"ospfd": "ospf",
	"isisd": "isis",
	"bfdd":  "bfd",
}

func normalizeCommand(input string) string {
	s := strings.ToLower(strings.TrimSpace(input))
	s = strings.TrimRight(s, ".!?")
	return strings.TrimSpace(s)
}

func isStatusCommand(input string) bool {
	switch normalizeCommand(input) {
	case "status", "/status", "builder status":
		return true
	default:
		return false
	}
}

func isSetupCommand(input string) bool {
	switch normalizeCommand(input) {
	case "setup", "/setup", "builder setup":
		return true
	default:
		return false
	}
}

func isCancelCommand(input string) bool {
	switch normalizeCommand(input) {
	case "cancel", "cancelar", "/cancel", "/cancelar", "cancel run", "cancelar run", "abort", "abortar":
		return true
	default:
		return false
	}
}

func isApproveKeyword(input string) bool {
	switch normalizeCommand(input) {
	case "aprovar", "approve", "aprovado", "approved", "ok", "sim", "yes", "confirmar", "confirm",
		"pode gerar", "pode prosseguir", "seguir", "prosseguir", "go ahead", "lgtm":
		return true
	default:
		return false
	}
}

func isRetryKeyword(input string) bool {
	switch normalizeCommand(input) {
	case "tente novamente", "tentar novamente", "tenta de novo", "tente de novo",
		"tentar de novo", "retry", "continuar", "retomar", "refazer", "reexecutar":
		return true
	default:
		return false
	}
}

func ownsRun(st agents.RunState, convID string) bool {
	return strings.TrimSpace(st.ConversationID) == strings.TrimSpace(convID)
}

func stageStatusLabel(stageName string) string {
	if strings.HasPrefix(stageName, agents.StageRender+" — ") {
		return fmt.Sprintf("Builder: gerando configuração FRR (%s)", stageName)
	}
	switch stageName {
	case agents.StageIntent:
		return "Builder: analisando pedido (01-intent)"
	case agents.StageEvidence:
		return "Builder: buscando documentação FRR (02-evidence)"
	case agents.StagePlan:
		return "Builder: elaborando plano (03-plan)"
	case agents.StageRender:
		return "Builder: gerando configuração FRR (04-render)"
	case agents.StageValidate:
		return "Builder: validando configuração (05-validate)"
	case agents.StageReview:
		return "Builder: revisando entrega (06-review)"
	default:
		return "Builder: " + stageName
	}
}

func newBuilderWalker(builderAgent *agents.Agent, runStore *agents.RunStore, agent *agentapi.Agent, statusFn func(string), thinkingFn agentapi.ThinkingFunc) (*agents.Walker, error) {
	retHook, valHook := currentBuilderHooks()
	var onStage func(string)
	if statusFn != nil {
		onStage = func(stageName string) {
			statusFn(stageStatusLabel(stageName))
		}
	}
	return agents.NewWalker(agents.WalkerConfig{
		Agent:           builderAgent,
		Run:             runStore,
		LLM:             agents.NewAgentLLMCallerWithThinking(agent, thinkingFn),
		Retriever:       retHook,
		DaemonValidator: valHook,
		OnStage:         onStage,
	})
}

// interceptBuilderTurn verifica comandos explícitos do Builder (`status`,
// `setup`) e retomadas de uma Run retomável (Checkpoint, failed_validation,
// failed_stage ou running órfão) pertencente a esta Conversa antes do
// roteamento normal.
func interceptBuilderTurn(
	ctx context.Context,
	agent *agentapi.Agent,
	transcript []history.Message,
	input string,
	state State,
	cfg runOptions,
) (Outcome, State, bool, error) {
	if isStatusCommand(input) {
		out, err := handleBuilderStatus(input, cfg.conversationID)
		return out, state, true, err
	}
	if isSetupCommand(input) {
		out := handleBuilderSetup(input)
		return out, state, true, nil
	}

	runStore, err := agents.OpenRunStore(builderSubagentName)
	if err != nil {
		log.Warn("falha ao abrir Run tree do Builder", "err", err)
		return Outcome{}, state, false, nil
	}

	runState, err := runStore.LoadState()
	if err != nil {
		if !errors.Is(err, agents.ErrNoActiveRun) {
			log.Debug("estado da Run tree indisponível no pré-roteamento", "err", err)
		}
		return Outcome{}, state, false, nil
	}

	if !ownsRun(runState, cfg.conversationID) {
		return Outcome{}, state, false, nil
	}

	resumable := runState.Status.IsResumable()
	if !resumable {
		return Outcome{}, state, false, nil
	}

	out := Outcome{
		Prompt:   input,
		Subagent: builderSubagentName,
		Filters:  rag.Filters{Protocol: runState.Tech},
	}

	builderAgent, err := agents.Load(builderSubagentName)
	if err != nil {
		return out, state, true, fmt.Errorf("carregando pipeline do Builder para retomada: %w", err)
	}

	walker, err := newBuilderWalker(builderAgent, runStore, agent, cfg.statusFunc, cfg.thinkingFunc)
	if err != nil {
		return out, state, true, err
	}

	// Cancelamento explícito funciona em qualquer estado retomável.
	if isCancelCommand(input) {
		res, rErr := walker.Resume(ctx, agents.ResumeRequest{Action: agents.ResumeActionCancel})
		out, fErr := finalizeWalkResult(agent, runStore, res, out, rErr)
		return out, state, true, fErr
	}

	// Falha recuperável em Stage (ou running órfão após queda do processo):
	// fast-path determinístico + classificador fechado (nunca vaza ao Teacher).
	if runState.Status == agents.RunStatusFailedStage || runState.Status == agents.RunStatusRunning {
		hasPlan := runStore.HasArtifact(agents.StagePlan, "plan.md")
		action := ""
		switch {
		case isRetryKeyword(input):
			action = "retry"
		case hasPlan && isApproveKeyword(input):
			action = "retry"
		default:
			list := failedStageNoPlanResumeList
			if hasPlan {
				list = failedStageWithPlanResumeList
			}
			clsInput := formatFailedStageClassifierInput(runState, input)
			cls, cErr := classifier.Do(ctx, clsInput, []classifier.List{list}, false, agent)
			if cErr != nil {
				out.Warnings = appendUniqueWarning(out.Warnings,
					fmt.Sprintf("classificação de retomada após falha em %s falhou — tentando retomar o estágio: %v", runState.CurrentStage, cErr))
				action = "retry"
			} else if picked := cls[list.Name]; picked != "" {
				action = picked
			} else {
				out.Warnings = appendUniqueWarning(out.Warnings,
					fmt.Sprintf("classificação de retomada após falha em %s retornou vazio — tentando retomar o estágio", runState.CurrentStage))
				action = "retry"
			}
		}

		switch action {
		case "cancel":
			res, rErr := walker.Resume(ctx, agents.ResumeRequest{Action: agents.ResumeActionCancel})
			out, fErr := finalizeWalkResult(agent, runStore, res, out, rErr)
			return out, state, true, fErr
		case "aside":
			asideOut, asideState, asideErr := runTeacherAside(ctx, agent, transcript, input, state, cfg.thinkingFunc)
			return asideOut, asideState, true, asideErr
		case "revise":
			if hasPlan {
				res, rErr := walker.Resume(ctx, agents.ResumeRequest{
					Action:  agents.ResumeActionRevise,
					Message: input,
				})
				out, fErr := finalizeWalkResult(agent, runStore, res, out, rErr)
				return out, state, true, fErr
			}
			fallthrough
		default: // "retry"
			res, rErr := walker.Resume(ctx, agents.ResumeRequest{
				Action:  agents.ResumeActionRetry,
				Message: input,
			})
			if errors.Is(rErr, agents.ErrInvalidNamedSelection) {
				out.Text = fmt.Sprintf(
					"Não foi possível retomar o plano porque `03-plan/example.md` aponta para um exemplo inválido: %v\n\nCorrija `03-plan/example.md` (ou use `none`) e tente novamente.",
					rErr,
				)
				if res != nil {
					out.Usage = res.Usage
					out.ContextPeak = res.ContextPeak
					out.Thinking = append(out.Thinking, res.Thinking...)
					for _, w := range res.Warnings {
						out.Warnings = appendUniqueWarning(out.Warnings, w)
					}
				}
				return out, state, true, nil
			}
			out, fErr := finalizeWalkResult(agent, runStore, res, out, rErr)
			return out, state, true, fErr
		}
	}

	// Checkpoint 01-intent: classificação fechada (answer | cancel | aside)
	// com o contexto das perguntas pendentes para que respostas curtas
	// ("não", "padrão", "eth0") nunca sejam confundidas com cancel/aside.
	if runState.Status == agents.RunStatusAwaitingAnswers && runState.Checkpoint == agents.StageIntent {
		action := "answer"
		pendingQuestions, _ := runStore.ReadArtifactText(agents.StageIntent, "questions.md")
		clsInput := formatIntentClassifierInput(pendingQuestions, input)
		cls, cErr := classifier.Do(ctx, clsInput, []classifier.List{intentResumeList}, false, agent)
		if cErr != nil {
			out.Warnings = appendUniqueWarning(out.Warnings,
				fmt.Sprintf("classificação de retomada em 01-intent falhou — tratando entrada como resposta às perguntas: %v", cErr))
		} else if picked := cls[intentResumeList.Name]; picked != "" {
			action = picked
		}

		switch action {
		case "cancel":
			res, rErr := walker.Resume(ctx, agents.ResumeRequest{Action: agents.ResumeActionCancel})
			out, fErr := finalizeWalkResult(agent, runStore, res, out, rErr)
			return out, state, true, fErr
		case "aside":
			asideOut, asideState, asideErr := runTeacherAside(ctx, agent, transcript, input, state, cfg.thinkingFunc)
			return asideOut, asideState, true, asideErr
		default:
			res, rErr := walker.Resume(ctx, agents.ResumeRequest{
				Action:  agents.ResumeActionAnswer,
				Message: input,
			})
			out, fErr := finalizeWalkResult(agent, runStore, res, out, rErr)
			return out, state, true, fErr
		}
	}

	// Checkpoint 03-plan (ou recuperação de failed_validation): palavra-chave
	// inequívoca de aprovação ou classificação fechada (approve | revise | cancel | aside).
	action := ""
	if isApproveKeyword(input) {
		action = "approve"
	} else {
		clsInput := formatPlanClassifierInput(runState.Tech, input)
		cls, cErr := classifier.Do(ctx, clsInput, []classifier.List{planResumeList}, false, agent)
		if cErr != nil {
			out.Warnings = appendUniqueWarning(out.Warnings,
				fmt.Sprintf("classificação de retomada em 03-plan falhou — tratando entrada como revisão do plano: %v", cErr))
			action = "revise"
		} else {
			action = cls[planResumeList.Name]
			if action == "" {
				action = "revise"
			}
		}
	}

	switch action {
	case "cancel":
		res, rErr := walker.Resume(ctx, agents.ResumeRequest{Action: agents.ResumeActionCancel})
		out, fErr := finalizeWalkResult(agent, runStore, res, out, rErr)
		return out, state, true, fErr
	case "aside":
		asideOut, asideState, asideErr := runTeacherAside(ctx, agent, transcript, input, state, cfg.thinkingFunc)
		return asideOut, asideState, true, asideErr
	case "revise":
		res, rErr := walker.Resume(ctx, agents.ResumeRequest{
			Action:  agents.ResumeActionRevise,
			Message: input,
		})
		out, fErr := finalizeWalkResult(agent, runStore, res, out, rErr)
		return out, state, true, fErr
	default: // "approve"
		res, rErr := walker.Resume(ctx, agents.ResumeRequest{
			Action:  agents.ResumeActionApprove,
			Message: input,
		})
		if errors.Is(rErr, agents.ErrInvalidNamedSelection) {
			out.Text = fmt.Sprintf(
				"Não foi possível aprovar o plano porque `03-plan/example.md` aponta para um exemplo inválido: %v\n\nCorrija `03-plan/example.md` (ou use `none`) e aprove novamente.",
				rErr,
			)
			if res != nil {
				out.Usage = res.Usage
				out.ContextPeak = res.ContextPeak
				out.Thinking = append(out.Thinking, res.Thinking...)
				for _, w := range res.Warnings {
					out.Warnings = appendUniqueWarning(out.Warnings, w)
				}
			}
			return out, state, true, nil
		}
		out, fErr := finalizeWalkResult(agent, runStore, res, out, rErr)
		return out, state, true, fErr
	}
}

func handleBuilderStatus(input, convID string) (Outcome, error) {
	out := Outcome{
		Prompt:   input,
		Subagent: builderSubagentName,
	}
	runStore, err := agents.OpenRunStore(builderSubagentName)
	if err != nil {
		return out, err
	}

	st, loadErr := runStore.LoadState()
	if loadErr != nil {
		if errors.Is(loadErr, agents.ErrNoActiveRun) {
			out.Text = "Nenhuma run ativa do Builder encontrada."
			return out, nil
		}
		return out, loadErr
	}
	if !ownsRun(st, convID) {
		out.Text = fmt.Sprintf("Nenhuma run do Builder nesta conversa (há uma run %q de %q em outra conversa).", st.Status, st.Tech)
		return out, nil
	}

	builderAgent, _ := agents.Load(builderSubagentName)
	statusText, err := runStore.FormatStatus(builderAgent)
	if err != nil {
		return out, err
	}
	out.Filters = rag.Filters{Protocol: st.Tech}
	out.Text = statusText
	return out, nil
}

func handleBuilderSetup(input string) Outcome {
	out := Outcome{
		Prompt:   input,
		Subagent: builderSubagentName,
	}

	var b strings.Builder
	b.WriteString("A persistência do perfil de onboarding (`setup/questionnaire.md`) não está ativa nesta versão — o Pipeline do Builder aplica os defaults abaixo diretamente em cada Run:\n")

	if builderAgent, err := agents.Load(builderSubagentName); err == nil {
		qPath := filepath.Join(builderAgent.Root, "setup", "questionnaire.md")
		if raw, rErr := os.ReadFile(qPath); rErr == nil && strings.TrimSpace(string(raw)) != "" {
			b.WriteString("\n")
			b.WriteString(strings.TrimSpace(strings.ReplaceAll(string(raw), "\r\n", "\n")))
			out.Text = b.String()
			return out
		}
	}

	b.WriteString("\n- Versão FRR: `unknown` (sintaxe estável)\n")
	b.WriteString("- ASN e blocos de endereço: perguntados por Run no Stage `01-intent`\n")
	b.WriteString("- Convenção de nomes: maiúsculas com hífens e sufixo de direção (`PEER-NAME-IN`/`OUT`)\n")
	b.WriteString("- RPKI: desabilitado por padrão\n")
	b.WriteString("- Autenticação de sessão: TCP-AO quando suportado, caso contrário MD5 com `SECURITY NOTE`\n")
	b.WriteString("- Checkpoint `03-plan`: sempre pausa para aprovação humana")
	out.Text = b.String()
	return out
}

// runTeacherAside despacha uma pergunta ortogonal ao Teacher enquanto mantém
// a Run do Builder pausada na Run tree sem alteração.
func runTeacherAside(
	ctx context.Context,
	agent *agentapi.Agent,
	transcript []history.Message,
	input string,
	state State,
	thinkingFn agentapi.ThinkingFunc,
) (Outcome, State, error) {
	var out Outcome

	classification, classificationErr := classifier.Do(ctx, input, rag.FilterLists(), true, agent)
	if classificationErr != nil {
		out.Warnings = append(out.Warnings, fmt.Sprintf("RAG classification failed — continuing with empty filters: %v", classificationErr))
		classification = nil
	} else {
		out.Filters = rag.FiltersFrom(classification)
	}

	teacherAgent, err := agent.ForSubagent(rag.DefaultSubagent)
	if err != nil {
		return out, state, fmt.Errorf("configuration of the default Subagente %q did not load, so no one can answer the turn: %w", rag.DefaultSubagent, err)
	}
	out.Subagent = rag.DefaultSubagent

	return completeSingleTurn(ctx, agent, teacherAgent, classification, transcript, input, state, out, thinkingFn)
}

type techResolutionKind int

const (
	techModePipeline techResolutionKind = iota
	techModeFallback
	techModeUnroutable
)

type techResolution struct {
	kind    techResolutionKind
	slug    string
	warning string
	message string
}

func installedTechPacks(builderAgent *agents.Agent) []agents.TechPackEntry {
	out := make([]agents.TechPackEntry, 0, len(builderAgent.TechPacks))
	for _, tp := range builderAgent.TechPacks {
		dir := filepath.Join(builderAgent.AgentsRoot, "skills", "frr-file-builder", "references", tp.Slug)
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			out = append(out, tp)
		}
	}
	return out
}

func installedSlugs(packs []agents.TechPackEntry) []string {
	out := make([]string, 0, len(packs))
	for _, tp := range packs {
		out = append(out, tp.Slug)
	}
	return out
}

func resolveBuilderTech(
	ctx context.Context,
	agent *agentapi.Agent,
	builderAgent *agents.Agent,
	convCtx string,
	input string,
	filters rag.Filters,
) techResolution {
	packs := installedTechPacks(builderAgent)
	slugs := installedSlugs(packs)
	hasInstalled := func(s string) (string, bool) {
		low := strings.ToLower(strings.TrimSpace(s))
		for _, tp := range packs {
			if tp.Slug == low {
				return tp.Slug, true
			}
		}
		return "", false
	}

	proto := strings.ToLower(strings.TrimSpace(filters.Protocol))
	if proto != "" {
		if slug, ok := hasInstalled(proto); ok {
			return techResolution{kind: techModePipeline, slug: slug}
		}
		return techResolution{
			kind: techModeFallback,
			warning: fmt.Sprintf("tecnologia %q não possui Tech pack instalado (disponíveis: %s) — respondendo via Builder single-turn",
				proto, strings.Join(slugs, ", ")),
		}
	}

	// Protocol vazio: tenta desempate via Classificador restrito aos slugs instalados.
	if len(packs) > 0 {
		values := make([]classifier.Value, 0, len(packs))
		for _, tp := range packs {
			values = append(values, classifier.Value{Name: tp.Slug, Description: tp.Covers})
		}
		lists := []classifier.List{{Name: "tech", Values: values}}
		if cls, err := classifier.Do(ctx, input, lists, false, agent); err == nil {
			if slug, ok := hasInstalled(cls["tech"]); ok {
				return techResolution{kind: techModePipeline, slug: slug}
			}
		}
		if strings.TrimSpace(convCtx) != "" {
			withHistory := fmt.Sprintf("Conversation history:\n%s\n\nCurrent user request:\n%s", convCtx, strings.TrimSpace(input))
			if cls, err := classifier.Do(ctx, withHistory, lists, false, agent); err == nil {
				if slug, ok := hasInstalled(cls["tech"]); ok {
					return techResolution{kind: techModePipeline, slug: slug}
				}
			}
		}
	}

	daemon := strings.ToLower(strings.TrimSpace(filters.Daemon))
	if daemon != "" {
		if mapped, ok := daemonToTechPack[daemon]; ok {
			if slug, ok := hasInstalled(mapped); ok {
				return techResolution{kind: techModePipeline, slug: slug}
			}
		}
		return techResolution{
			kind: techModeFallback,
			warning: fmt.Sprintf("daemon FRR %q não possui Tech pack instalado (disponíveis: %s) — respondendo via Builder single-turn",
				daemon, strings.Join(slugs, ", ")),
		}
	}

	return techResolution{
		kind: techModeUnroutable,
		message: fmt.Sprintf("UNROUTABLE: não foi possível identificar a tecnologia de roteamento no pedido. Informe qual protocolo FRR deseja configurar (Tech packs instalados: %s).",
			strings.Join(slugs, ", ")),
	}
}

// runBuilderPipeline inicia uma nova Run do Pipeline ICM do Builder quando o
// turno foi roteado para `builder`. Devolve fallbackSingleTurn=true quando o
// pedido trata de uma tecnologia FRR sem Tech pack (ou quando a definição do
// pipeline não pôde ser carregada), permitindo que turn.Run execute
// builder/AGENT.md em turno único com Aviso.
func runBuilderPipeline(
	ctx context.Context,
	agent *agentapi.Agent,
	transcript []history.Message,
	input string,
	state State,
	out Outcome,
	cfg runOptions,
) (Outcome, State, bool, error) {
	out.Prompt = input
	out.Subagent = builderSubagentName

	builderAgent, err := agents.Load(builderSubagentName)
	if err != nil {
		out.Warnings = appendUniqueWarning(out.Warnings,
			fmt.Sprintf("pipeline do Builder indisponível (%v) — respondendo via Builder single-turn", err))
		return out, state, true, nil
	}

	convCtx := formatBuilderConversationContext(transcript)
	resTech := resolveBuilderTech(ctx, agent, builderAgent, convCtx, input, out.Filters)
	switch resTech.kind {
	case techModeFallback:
		out.Warnings = appendUniqueWarning(out.Warnings, resTech.warning)
		return out, state, true, nil
	case techModeUnroutable:
		out.Text = resTech.message
		return out, state, false, nil
	}

	runStore, err := agents.OpenRunStore(builderSubagentName)
	if err != nil {
		return out, state, false, err
	}

	if prev, loadErr := runStore.LoadState(); loadErr == nil && prev.Status.IsResumable() {
		where := prev.Checkpoint
		if where == "" {
			where = prev.CurrentStage
		}
		if where == "" {
			where = string(prev.Status)
		}
		if !ownsRun(prev, cfg.conversationID) {
			out.Warnings = appendUniqueWarning(out.Warnings,
				fmt.Sprintf("Run anterior do Builder (%s, %s em %s em outra conversa) foi substituída por uma nova Run (%s).",
					prev.Tech, prev.Status, where, resTech.slug))
		} else {
			out.Warnings = appendUniqueWarning(out.Warnings,
				fmt.Sprintf("Run anterior do Builder (%s, %s em %s) foi substituída por uma nova Run (%s).",
					prev.Tech, prev.Status, where, resTech.slug))
		}
	}

	walker, err := newBuilderWalker(builderAgent, runStore, agent, cfg.statusFunc, cfg.thinkingFunc)
	if err != nil {
		return out, state, false, err
	}

	res, wErr := walker.Start(ctx, agents.StartRequest{
		ConversationID:      cfg.conversationID,
		Tech:                resTech.slug,
		Request:             input,
		ConversationContext: convCtx,
	})
	finalOut, fErr := finalizeWalkResult(agent, runStore, res, out, wErr)
	return finalOut, state, false, fErr
}

func finalizeWalkResult(
	agent *agentapi.Agent,
	runStore *agents.RunStore,
	res *agents.WalkResult,
	out Outcome,
	walkErr error,
) (Outcome, error) {
	out.Subagent = builderSubagentName
	if res != nil {
		out.Usage = res.Usage
		out.ContextPeak = res.ContextPeak
		out.Thinking = append(out.Thinking, res.Thinking...)
		for _, w := range res.Warnings {
			out.Warnings = appendUniqueWarning(out.Warnings, w)
		}
		if out.Filters.Protocol == "" && res.State.Tech != "" {
			out.Filters.Protocol = res.State.Tech
		}
	}

	if walkErr != nil {
		return out, walkErr
	}
	if res == nil {
		return out, errors.New("turn: resultado nulo do Walker do Builder")
	}

	if res.Status != agents.RunStatusCompleted {
		out.Text = res.Message
		return out, nil
	}

	order := deliveryOrder(res.RenderedOrder, res.RenderedFiles)
	notices, writtenPaths, reports := deliverToWorkspace(agent.Workspace(), res.RenderedFiles, order)
	if len(reports) == 1 && isConsolidatedRootRefusal(reports[0]) {
		out.Warnings = appendUniqueWarning(out.Warnings,
			"não gravou os arquivos no Workspace: "+filetools.Reason(reports[0].Err))
	} else {
		warnReports(&out, reports)
	}

	if runStore != nil {
		st := res.State
		if writtenPaths == nil {
			st.WorkspaceFiles = []string{}
		} else {
			st.WorkspaceFiles = writtenPaths
		}
		if err := runStore.SaveState(&st); err != nil {
			log.Warn("falha ao registrar arquivos entregues em run.json", "err", err)
		}
	}

	// Nota informativa de sobra de topologia oposta (NUNCA Aviso em out.Warnings).
	var leftovers []string
	if len(reports) == 0 && len(writtenPaths) > 0 {
		leftovers = detectOppositeTopologyLeftovers(agent.Workspace(), order)
	}

	out.Text = composeFinalBuilderReply(notices, leftovers, len(reports) > 0, res.RenderedFiles, order, res.Review)
	return out, nil
}

func isConsolidatedRootRefusal(rep tools.Report) bool {
	if rep.Path != "" || rep.Err == nil {
		return false
	}
	return errors.Is(rep.Err, filetools.ErrNoWorkspace) ||
		errors.Is(rep.Err, filetools.ErrWorkspaceGone) ||
		errors.Is(rep.Err, filetools.ErrReadOnlyRoot)
}

func deliveryOrder(preferred []string, files map[string]string) []string {
	if len(preferred) == 0 {
		return orderedRenderedNames(files)
	}
	seen := make(map[string]bool, len(files))
	out := make([]string, 0, len(files))
	for _, name := range preferred {
		if _, ok := files[name]; ok && !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	if len(out) < len(files) {
		for _, name := range orderedRenderedNames(files) {
			if !seen[name] {
				seen[name] = true
				out = append(out, name)
			}
		}
	}
	return out
}

func orderedRenderedNames(files map[string]string) []string {
	fileRank := func(base string) int {
		switch base {
		case "frr.conf":
			return 0
		case "daemons":
			return 1
		case "vtysh.conf":
			return 2
		default:
			return 3
		}
	}

	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	slices.SortFunc(names, func(a, b string) int {
		aIsReadme := a == "README.md"
		bIsReadme := b == "README.md"
		if aIsReadme != bIsReadme {
			if aIsReadme {
				return 1
			}
			return -1
		}
		aDir, aBase := splitSlashPath(a)
		bDir, bBase := splitSlashPath(b)
		if aDir != bDir {
			return strings.Compare(aDir, bDir)
		}
		ra, rb := fileRank(aBase), fileRank(bBase)
		if ra != rb {
			return ra - rb
		}
		return strings.Compare(aBase, bBase)
	})
	return names
}

func splitSlashPath(p string) (dir, base string) {
	p = strings.ReplaceAll(p, `\`, "/")
	if idx := strings.LastIndex(p, "/"); idx >= 0 {
		return p[:idx], p[idx+1:]
	}
	return "", p
}

func deliverToWorkspace(workspace string, rendered map[string]string, order []string) (notices []string, writtenPaths []string, reports []tools.Report) {
	if len(order) == 0 {
		order = orderedRenderedNames(rendered)
	}
	batch := make([]tools.WorkspaceBatchFile, 0, len(order))
	for _, name := range order {
		content, ok := rendered[name]
		if !ok {
			continue
		}
		batch = append(batch, tools.WorkspaceBatchFile{
			Path:    name,
			Content: content,
		})
	}
	results, reports := tools.WriteWorkspaceBatch(workspace, batch)
	for _, wr := range results {
		notices = append(notices, wr.Notice)
		writtenPaths = append(writtenPaths, wr.Path)
	}
	return notices, writtenPaths, reports
}

// detectOppositeTopologyLeftovers inspeciona apenas a raiz do Workspace após
// gravação bem-sucedida para sinalizar arquivos pré-existentes de uma topologia
// oposta (multi encontrando frr.conf/daemons/vtysh.conf na raiz; single
// encontrando <dir>/frr.conf em subpastas imediatas não ocultas). O resultado
// vira nota informativa no texto final — NUNCA Aviso em Outcome.Warnings.
func detectOppositeTopologyLeftovers(workspace string, deliveredOrder []string) []string {
	if strings.TrimSpace(workspace) == "" {
		return nil
	}
	isMulti := false
	isSingle := false
	for _, rel := range deliveredOrder {
		dir, base := splitSlashPath(rel)
		if dir != "" && base == "frr.conf" {
			isMulti = true
		} else if dir == "" && base == "frr.conf" {
			isSingle = true
		}
	}

	var leftovers []string
	switch {
	case isMulti:
		for _, candidate := range []string{"frr.conf", "daemons", "vtysh.conf"} {
			info, err := os.Stat(filepath.Join(workspace, candidate))
			if err == nil && !info.IsDir() {
				leftovers = append(leftovers, candidate)
			}
		}
	case isSingle:
		entries, err := os.ReadDir(workspace)
		if err != nil {
			return nil
		}
		for _, entry := range entries {
			name := entry.Name()
			if !entry.IsDir() || strings.HasPrefix(name, ".") {
				continue
			}
			info, sErr := os.Stat(filepath.Join(workspace, name, "frr.conf"))
			if sErr == nil && !info.IsDir() {
				leftovers = append(leftovers, name+"/frr.conf")
			}
		}
		slices.Sort(leftovers)
	}
	return leftovers
}

func safeCodeFence(content string) string {
	fence := "```"
	for strings.Contains(content, fence) {
		fence += "`"
	}
	return fence
}

func composeFinalBuilderReply(notices, leftovers []string, hadWriteFailure bool, rendered map[string]string, order []string, review string) string {
	var b strings.Builder

	if len(notices) > 0 {
		for _, n := range notices {
			b.WriteString(n)
			b.WriteString("\n")
		}
		if len(leftovers) > 0 {
			quoted := make([]string, len(leftovers))
			for i, p := range leftovers {
				quoted[i] = "`" + p + "`"
			}
			fmt.Fprintf(&b, "\nNota: foram encontrados arquivos pré-existentes de outra topologia no Workspace que não foram removidos automaticamente: %s.\n",
				strings.Join(quoted, ", "))
		}
	} else if hadWriteFailure {
		b.WriteString("Nenhum arquivo foi gravado no Workspace (os artefatos concluídos permanecem salvos na Run tree).\n")
	}

	if len(order) == 0 {
		order = orderedRenderedNames(rendered)
	}
	for _, name := range order {
		raw, ok := rendered[name]
		if !ok {
			continue
		}
		content := strings.TrimRight(raw, "\n")
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		_, base := splitSlashPath(name)
		lang := ""
		switch {
		case base == "frr.conf" || base == "vtysh.conf":
			lang = "frr"
		case base == "daemons":
			lang = "ini"
		case strings.HasSuffix(strings.ToLower(base), ".md"):
			lang = "markdown"
		}
		fence := safeCodeFence(content)
		fmt.Fprintf(&b, "**`%s`**\n\n%s%s\n%s\n%s\n", name, fence, lang, content, fence)
	}

	if rev := strings.TrimSpace(review); rev != "" {
		if b.Len() > 0 {
			b.WriteString("\n---\n\n")
		}
		b.WriteString(rev)
	}

	return strings.TrimRight(b.String(), "\n")
}

func appendUniqueWarning(list []string, w string) []string {
	w = strings.TrimSpace(w)
	if w == "" || slices.Contains(list, w) {
		return list
	}
	return append(list, w)
}

const (
	maxBuilderHistoryMessages = 12
	maxBuilderHistoryChars    = 8000
	maxBuilderUserMsgChars    = 3000
	maxBuilderAgentMsgChars   = 1800
)

func formatBuilderConversationContext(transcript []history.Message) string {
	if len(transcript) == 0 {
		return ""
	}

	var entries []string
	totalChars := 0
	for i := len(transcript) - 1; i >= 0 && len(entries) < maxBuilderHistoryMessages; i-- {
		m := transcript[i]
		if m.Status == history.StatusError || m.Role == history.RoleRepair {
			continue
		}
		text := strings.TrimSpace(stripRecoveredContext(m.Content))
		if text == "" {
			continue
		}

		role := "User"
		limit := maxBuilderUserMsgChars
		if m.Role == history.RoleAgent {
			role = "Assistant"
			limit = maxBuilderAgentMsgChars
		}
		entry := role + ": " + truncateRunes(text, limit)
		entryLen := len([]rune(entry))
		if totalChars > 0 && totalChars+entryLen+2 > maxBuilderHistoryChars {
			break
		}
		entries = append(entries, entry)
		totalChars += entryLen + 2
	}

	if len(entries) == 0 {
		return ""
	}
	slices.Reverse(entries)
	return strings.Join(entries, "\n\n")
}

func stripRecoveredContext(s string) string {
	const openTag = "<recovered_context>"
	const closeTag = "</recovered_context>"
	for {
		start := strings.Index(s, openTag)
		if start < 0 {
			break
		}
		endRel := strings.Index(s[start:], closeTag)
		if endRel < 0 {
			s = s[:start]
			break
		}
		s = s[:start] + s[start+endRel+len(closeTag):]
	}
	return strings.TrimSpace(s)
}

func truncateRunes(s string, max int) string {
	runes := []rune(s)
	if max <= 0 || len(runes) <= max {
		return s
	}
	return strings.TrimSpace(string(runes[:max])) + "\n...(truncated)"
}

func formatIntentClassifierInput(pendingQuestions, input string) string {
	q := strings.TrimSpace(pendingQuestions)
	in := strings.TrimSpace(input)
	if q == "" {
		return in
	}
	return fmt.Sprintf("Pending questions from the FRR Builder:\n%s\n\nUser reply:\n%s", q, in)
}

func formatPlanClassifierInput(tech, input string) string {
	in := strings.TrimSpace(input)
	if strings.TrimSpace(tech) == "" {
		return in
	}
	return fmt.Sprintf("The FRR Builder just presented a %s configuration plan awaiting approval or revision.\n\nUser reply:\n%s", tech, in)
}

func formatFailedStageClassifierInput(st agents.RunState, input string) string {
	in := strings.TrimSpace(input)
	stage := st.CurrentStage
	if stage == "" {
		stage = string(st.Status)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "The FRR Builder %s run was interrupted or failed during stage %s and is preserved for recovery.", st.Tech, stage)
	if errMsg := strings.TrimSpace(st.LastError); errMsg != "" {
		fmt.Fprintf(&b, "\nLast error: %s", truncateRunes(errMsg, 300))
	}
	fmt.Fprintf(&b, "\n\nUser reply:\n%s", in)
	return b.String()
}
