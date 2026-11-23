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
			Description: "Provides answers, parameters, IP addresses, ASNs, router IDs, interfaces, prefixes, or clarifications to the pending configuration questions",
		},
		{
			Name:        "cancel",
			Description: "Cancels, aborts, or abandons the current configuration build",
		},
		{
			Name:        "aside",
			Description: "Asks a side or conceptual question unrelated to answering the pending questions while keeping the build paused",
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
			Description: "Cancels, aborts, or abandons the current configuration build",
		},
		{
			Name:        "aside",
			Description: "Asks a side or conceptual question unrelated to approving or changing the plan while keeping the build paused",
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

func ownsRun(st agents.RunState, convID string) bool {
	return strings.TrimSpace(st.ConversationID) == strings.TrimSpace(convID)
}

func stageStatusLabel(stageName string) string {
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
// `setup`) e retomadas de uma Run ativa em Checkpoint pertencente a esta
// Conversa antes do roteamento normal.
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

	resumable := runState.Status.IsPaused() || runState.Status == agents.RunStatusFailedValidation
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

	// Cancelamento explícito funciona em qualquer Checkpoint ou após falha de validação.
	if isCancelCommand(input) {
		res, rErr := walker.Resume(ctx, agents.ResumeRequest{Action: agents.ResumeActionCancel})
		out, fErr := finalizeWalkResult(agent, runStore, res, out, rErr)
		return out, state, true, fErr
	}

	// Checkpoint 01-intent: classificação fechada (answer | cancel | aside).
	if runState.Status == agents.RunStatusAwaitingAnswers && runState.Checkpoint == agents.StageIntent {
		action := "answer"
		cls, cErr := classifier.Do(ctx, input, []classifier.List{intentResumeList}, false, agent)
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
		cls, cErr := classifier.Do(ctx, input, []classifier.List{planResumeList}, false, agent)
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
		cls, err := classifier.Do(ctx, input, []classifier.List{{Name: "tech", Values: values}}, false, agent)
		if err == nil {
			if slug, ok := hasInstalled(cls["tech"]); ok {
				return techResolution{kind: techModePipeline, slug: slug}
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

	resTech := resolveBuilderTech(ctx, agent, builderAgent, input, out.Filters)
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

	if prev, loadErr := runStore.LoadState(); loadErr == nil && prev.Status.IsPaused() {
		if !ownsRun(prev, cfg.conversationID) {
			out.Warnings = appendUniqueWarning(out.Warnings,
				fmt.Sprintf("Run anterior do Builder (%s, pausada em %s em outra conversa) foi substituída por uma nova Run (%s).",
					prev.Tech, prev.Checkpoint, resTech.slug))
		} else {
			out.Warnings = appendUniqueWarning(out.Warnings,
				fmt.Sprintf("Run anterior do Builder (%s, pausada em %s) foi substituída por uma nova Run (%s).",
					prev.Tech, prev.Checkpoint, resTech.slug))
		}
	}

	walker, err := newBuilderWalker(builderAgent, runStore, agent, cfg.statusFunc, cfg.thinkingFunc)
	if err != nil {
		return out, state, false, err
	}

	res, wErr := walker.Start(ctx, agents.StartRequest{
		ConversationID: cfg.conversationID,
		Tech:           resTech.slug,
		Request:        input,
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

	notices, writtenPaths, reports := deliverToWorkspace(agent.Workspace(), res.RenderedFiles)
	warnReports(&out, reports)

	if len(writtenPaths) > 0 && runStore != nil {
		st := res.State
		st.WorkspaceFiles = writtenPaths
		if err := runStore.SaveState(&st); err != nil {
			log.Warn("falha ao registrar arquivos entregues em run.json", "err", err)
		}
	}

	out.Text = composeFinalBuilderReply(notices, len(reports) > 0, res.RenderedFiles, res.Review)
	return out, nil
}

func orderedRenderedNames(files map[string]string) []string {
	priority := []string{"frr.conf", "daemons", "vtysh.conf"}
	var out []string
	seen := make(map[string]bool, len(files))
	for _, name := range priority {
		if _, ok := files[name]; ok {
			out = append(out, name)
			seen[name] = true
		}
	}
	var rest []string
	for name := range files {
		if !seen[name] {
			rest = append(rest, name)
		}
	}
	slices.Sort(rest)
	return append(out, rest...)
}

func deliverToWorkspace(workspace string, rendered map[string]string) (notices []string, writtenPaths []string, reports []tools.Report) {
	names := orderedRenderedNames(rendered)
	for _, name := range names {
		wr, rep := tools.WriteWorkspaceFile(workspace, name, rendered[name])
		if rep != nil {
			reports = append(reports, *rep)
			if errors.Is(rep.Err, filetools.ErrNoWorkspace) || errors.Is(rep.Err, filetools.ErrWorkspaceGone) {
				break
			}
			continue
		}
		notices = append(notices, wr.Notice)
		writtenPaths = append(writtenPaths, wr.Path)
	}
	return notices, writtenPaths, reports
}

func composeFinalBuilderReply(notices []string, hadWriteFailure bool, rendered map[string]string, review string) string {
	var b strings.Builder

	if len(notices) > 0 {
		for _, n := range notices {
			b.WriteString(n)
			b.WriteString("\n")
		}
	} else if hadWriteFailure {
		b.WriteString("Nenhum arquivo foi gravado no Workspace (os artefatos concluídos permanecem salvos na Run tree).\n")
	}

	for _, name := range orderedRenderedNames(rendered) {
		content := strings.TrimRight(rendered[name], "\n")
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		lang := ""
		switch name {
		case "frr.conf", "vtysh.conf":
			lang = "frr"
		case "daemons":
			lang = "ini"
		}
		fmt.Fprintf(&b, "**`%s`**\n\n```%s\n%s\n```\n", name, lang, content)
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
