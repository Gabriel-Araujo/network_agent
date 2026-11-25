package agents

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Gabriel-Araujo/network_agent/internal/config"
	"github.com/google/uuid"
)

const (
	runStateFile   = "run.json"
	tmpSuffix      = ".tmp"
	dirPerm        = 0o700
	filePerm       = 0o600
	renameAttempts = 5
	renameDelay    = 20 * time.Millisecond
)

var (
	// ErrNoActiveRun indica que ainda não existe run.json na Run tree.
	ErrNoActiveRun = errors.New("agents: nenhuma run registrada")

	// ErrInvalidRun indica que run.json está corrompido ou tem campos inválidos.
	ErrInvalidRun = errors.New("agents: estado da run inválido")
)

// RunStatus representa o estado do ciclo de vida de uma Run na Run tree.
type RunStatus string

const (
	RunStatusRunning          RunStatus = "running"
	RunStatusAwaitingAnswers  RunStatus = "awaiting_answers"
	RunStatusAwaitingApproval RunStatus = "awaiting_approval"
	RunStatusCompleted        RunStatus = "completed"
	RunStatusFailedValidation RunStatus = "failed_validation"
	RunStatusFailedStage      RunStatus = "failed_stage"
	RunStatusCancelled        RunStatus = "cancelled"
)

// StageFailureKind classifica a causa de uma falha recuperável de Stage em
// run.json e em StageError.
type StageFailureKind string

const (
	StageFailureLLM         StageFailureKind = "llm"
	StageFailureFormat      StageFailureKind = "format"
	StageFailureAudit       StageFailureKind = "audit"
	StageFailureOperational StageFailureKind = "operational"
	StageFailureCanceled    StageFailureKind = "canceled"
	StageFailureInterrupted StageFailureKind = "interrupted"
)

// IsActive informa se a Run ainda está em andamento ou aguardando retomada em
// um Checkpoint.
func (s RunStatus) IsActive() bool {
	return s == RunStatusRunning || s == RunStatusAwaitingAnswers || s == RunStatusAwaitingApproval
}

// IsPaused informa se a Run está pausada em um Checkpoint esperando resposta
// ou aprovação humana.
func (s RunStatus) IsPaused() bool {
	return s == RunStatusAwaitingAnswers || s == RunStatusAwaitingApproval
}

// IsResumable informa se a Run pode ser retomada na Conversa (Checkpoints,
// falha de validação, falha recuperável de Stage ou estado running órfão).
func (s RunStatus) IsResumable() bool {
	return s == RunStatusAwaitingAnswers ||
		s == RunStatusAwaitingApproval ||
		s == RunStatusFailedValidation ||
		s == RunStatusFailedStage ||
		s == RunStatusRunning
}

// IntentTurn registra uma rodada de perguntas e respostas do Stage 01-intent
// para que múltiplas retomadas nunca percam respostas anteriores.
type IntentTurn struct {
	Questions string `json:"questions,omitempty"`
	Answer    string `json:"answer"`
}

// RunState é o estado persistido atomicamente em <run-tree>/run.json.
type RunState struct {
	RunID                  string           `json:"run_id"`
	ConversationID         string           `json:"conversation_id"`
	Tech                   string           `json:"tech"`
	Status                 RunStatus        `json:"status"`
	CurrentStage           string           `json:"current_stage"`
	Checkpoint             string           `json:"checkpoint"`
	RenderRetries          int              `json:"render_retries"`
	LastError              string           `json:"last_error,omitempty"`
	FailedKind             StageFailureKind `json:"failed_kind,omitempty"`
	RenderPlanHash         string           `json:"render_plan_hash,omitempty"`
	RenderCompletedDevices []string         `json:"render_completed_devices,omitempty"`
	OriginalRequest        string           `json:"original_request"`
	ConversationContext    string           `json:"conversation_context,omitempty"`
	IntentHistory          []IntentTurn     `json:"intent_history,omitempty"`
	RevisionHistory        []string         `json:"revision_history,omitempty"`
	WorkspaceFiles         []string         `json:"workspace_files"`
	CreatedAt              time.Time        `json:"created_at"`
	UpdatedAt              time.Time        `json:"updated_at"`
}

// DefaultRunRoot devolve o diretório padrão da Run tree de um Agent sob
// config.Dir(): ~/.network_agent/runs/<agent>.
func DefaultRunRoot(agentName string) string {
	return filepath.Join(config.Dir(), "runs", agentName)
}

// RunStore gerencia a Run tree de um Agent: run.json atômico e os Artifacts de
// cada Stage. Uma Run tree por Agent, uma Run ativa por vez.
type RunStore struct {
	root string
	mux  sync.RWMutex
}

// OpenRunStore abre a Run tree padrão de um Agent sob config.Dir().
func OpenRunStore(agentName string) (*RunStore, error) {
	if err := validateSlug(agentName); err != nil {
		return nil, fmt.Errorf("agents: nome de agente inválido %q: %w", agentName, err)
	}
	return NewRunStore(DefaultRunRoot(agentName)), nil
}

// NewRunStore devolve um RunStore sobre um diretório injetado (costura de teste
// via t.TempDir()). Nada é criado no disco antes da primeira escrita.
func NewRunStore(root string) *RunStore {
	return &RunStore{root: filepath.Clean(root)}
}

// Root devolve o caminho raiz da Run tree.
func (s *RunStore) Root() string {
	return s.root
}

// StageDir devolve o caminho da pasta de um Stage dentro da Run tree.
func (s *RunStore) StageDir(stage string) (string, error) {
	if err := validateBareFilename(stage); err != nil {
		return "", fmt.Errorf("%w: nome de stage inválido %q: %v", ErrPathEscape, stage, err)
	}
	return resolveContained(s.root, stage, s.root)
}

// LoadState lê <run-tree>/run.json. Devolve ErrNoActiveRun se ainda não houver
// run gravada e ErrInvalidRun se o arquivo estiver corrompido.
func (s *RunStore) LoadState() (RunState, error) {
	s.mux.RLock()
	defer s.mux.RUnlock()

	return s.readStateLocked()
}

func (s *RunStore) readStateLocked() (RunState, error) {
	path := filepath.Join(s.root, runStateFile)
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return RunState{}, ErrNoActiveRun
		}
		return RunState{}, fmt.Errorf("agents: falha ao ler %s: %w", path, err)
	}
	var st RunState
	if err := json.Unmarshal(raw, &st); err != nil {
		return RunState{}, fmt.Errorf("%w: %s: %v", ErrInvalidRun, path, err)
	}
	if st.WorkspaceFiles == nil {
		st.WorkspaceFiles = []string{}
	}
	return st, nil
}

// SaveState grava run.json atomicamente (arquivo temporário + rename com retry
// seguro para Windows), preenchendo RunID/CreatedAt/UpdatedAt quando ausentes.
func (s *RunStore) SaveState(state *RunState) error {
	if state == nil {
		return fmt.Errorf("%w: estado nulo", ErrInvalidRun)
	}

	s.mux.Lock()
	defer s.mux.Unlock()

	return s.writeStateLocked(state)
}

func (s *RunStore) writeStateLocked(state *RunState) error {
	now := time.Now().UTC()
	if strings.TrimSpace(state.RunID) == "" {
		state.RunID = uuid.NewString()
	}
	if state.CreatedAt.IsZero() {
		state.CreatedAt = now
	}
	state.UpdatedAt = now
	if state.WorkspaceFiles == nil {
		state.WorkspaceFiles = []string{}
	}

	raw, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return fmt.Errorf("agents: falha ao serializar run.json: %w", err)
	}
	raw = append(raw, '\n')

	dst := filepath.Join(s.root, runStateFile)
	return writeFileAtomic(dst, raw)
}

// Reset limpa artefatos de uma execução anterior e inicia uma nova Run na
// mesma Run tree, gravando o novo run.json atomicamente.
func (s *RunStore) Reset(state *RunState) error {
	if state == nil {
		return fmt.Errorf("%w: estado nulo", ErrInvalidRun)
	}

	s.mux.Lock()
	defer s.mux.Unlock()

	if err := os.RemoveAll(s.root); err != nil {
		return fmt.Errorf("agents: falha ao limpar Run tree %s: %w", s.root, err)
	}
	return s.writeStateLocked(state)
}

// Clear remove completamente o diretório da Run tree.
func (s *RunStore) Clear() error {
	s.mux.Lock()
	defer s.mux.Unlock()

	if err := os.RemoveAll(s.root); err != nil {
		return fmt.Errorf("agents: falha ao remover Run tree %s: %w", s.root, err)
	}
	return nil
}

// WriteArtifact grava atomicamente um Artifact na pasta do Stage dentro da Run
// tree, bloqueando qualquer tentativa de path traversal.
func (s *RunStore) WriteArtifact(stage, name string, data []byte) (string, error) {
	path, err := s.artifactPath(stage, name)
	if err != nil {
		return "", err
	}

	s.mux.Lock()
	defer s.mux.Unlock()

	if err := writeFileAtomic(path, data); err != nil {
		return "", err
	}
	return path, nil
}

// ReplaceStageArtifacts grava atomicamente o conjunto completo de Artifacts de
// um Stage e remove arquivos obsoletos que permaneceram de execuções anteriores
// do mesmo Stage (por exemplo, um `daemons` opcional que deixou de ser emitido
// após revisão do plano ou retry).
func (s *RunStore) ReplaceStageArtifacts(stage string, artifacts map[string][]byte) error {
	stageDir, err := s.StageDir(stage)
	if err != nil {
		return err
	}

	resolved := make(map[string]string, len(artifacts))
	for name := range artifacts {
		p, aErr := s.artifactPath(stage, name)
		if aErr != nil {
			return aErr
		}
		resolved[name] = p
	}

	s.mux.Lock()
	defer s.mux.Unlock()

	for name, path := range resolved {
		if err := writeFileAtomic(path, artifacts[name]); err != nil {
			return err
		}
	}

	entries, err := os.ReadDir(stageDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("agents: falha ao limpar artefatos antigos em %s: %w", stageDir, err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), tmpSuffix) {
			continue
		}
		entryPath := filepath.Join(stageDir, e.Name())
		if !e.IsDir() {
			if _, keep := resolved[e.Name()]; keep {
				continue
			}
			if err := os.Remove(entryPath); err != nil && !os.IsNotExist(err) {
				return fmt.Errorf("agents: falha ao remover artefato obsoleto %s/%s: %w", stage, e.Name(), err)
			}
			continue
		}

		subEntries, sErr := os.ReadDir(entryPath)
		if sErr != nil {
			if os.IsNotExist(sErr) {
				continue
			}
			return fmt.Errorf("agents: falha ao limpar subdiretório %s: %w", entryPath, sErr)
		}
		keptInSub := 0
		for _, se := range subEntries {
			if se.IsDir() || strings.HasSuffix(se.Name(), tmpSuffix) {
				continue
			}
			rel := e.Name() + "/" + se.Name()
			if _, keep := resolved[rel]; keep {
				keptInSub++
				continue
			}
			if err := os.Remove(filepath.Join(entryPath, se.Name())); err != nil && !os.IsNotExist(err) {
				return fmt.Errorf("agents: falha ao remover artefato obsoleto %s/%s: %w", stage, rel, err)
			}
		}
		if keptInSub == 0 {
			_ = os.Remove(entryPath)
		}
	}
	return nil
}

// ClearStage remove o diretório completo de um Stage dentro da Run tree (se
// existir), eliminando resíduos de execuções anteriores.
func (s *RunStore) ClearStage(stage string) error {
	stageDir, err := s.StageDir(stage)
	if err != nil {
		return err
	}

	s.mux.Lock()
	defer s.mux.Unlock()

	if err := os.RemoveAll(stageDir); err != nil {
		return fmt.Errorf("agents: falha ao limpar stage %s: %w", stage, err)
	}
	return nil
}

// WriteStageFiles valida todos os caminhos antes de gravar e escreve
// atomicamente apenas o subconjunto `files` na pasta do Stage, sem apagar os
// demais arquivos do Stage. Em caso de erro de I/O no meio da chamada, remove
// apenas os arquivos recém-gravados nesta chamada (limpeza best-effort do
// dispositivo atual, preservando dispositivos já gravados).
func (s *RunStore) WriteStageFiles(stage string, files map[string][]byte) error {
	stageDir, err := s.StageDir(stage)
	if err != nil {
		return err
	}

	names := make([]string, 0, len(files))
	resolved := make(map[string]string, len(files))
	for name := range files {
		p, aErr := s.artifactPath(stage, name)
		if aErr != nil {
			return aErr
		}
		names = append(names, name)
		resolved[name] = p
	}
	slices.Sort(names)

	s.mux.Lock()
	defer s.mux.Unlock()

	written := make([]string, 0, len(names))
	for _, name := range names {
		dst := resolved[name]
		if err := writeFileAtomic(dst, files[name]); err != nil {
			for i := len(written) - 1; i >= 0; i-- {
				p := written[i]
				_ = os.Remove(p)
				dir := filepath.Dir(p)
				if dir != stageDir {
					_ = os.Remove(dir)
				}
			}
			return err
		}
		written = append(written, dst)
	}
	return nil
}

// RemoveStageFiles remove um subconjunto específico de arquivos de um Stage e
// tenta remover o subdiretório `<slug>/` se ficar vazio.
func (s *RunStore) RemoveStageFiles(stage string, names []string) error {
	stageDir, err := s.StageDir(stage)
	if err != nil {
		return err
	}

	resolved := make([]string, 0, len(names))
	for _, name := range names {
		p, aErr := s.artifactPath(stage, name)
		if aErr != nil {
			return aErr
		}
		resolved = append(resolved, p)
	}

	s.mux.Lock()
	defer s.mux.Unlock()

	for _, p := range resolved {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("agents: falha ao remover %s: %w", p, err)
		}
		dir := filepath.Dir(p)
		if dir != stageDir {
			_ = os.Remove(dir)
		}
	}
	return nil
}

// ReadArtifact lê os bytes crus de um Artifact da Run tree.
func (s *RunStore) ReadArtifact(stage, name string) ([]byte, error) {
	path, err := s.artifactPath(stage, name)
	if err != nil {
		return nil, err
	}

	s.mux.RLock()
	defer s.mux.RUnlock()

	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return raw, nil
}

// ReadArtifactText lê um Artifact da Run tree com finais de linha normalizados
// para LF.
func (s *RunStore) ReadArtifactText(stage, name string) (string, error) {
	raw, err := s.ReadArtifact(stage, name)
	if err != nil {
		return "", err
	}
	return normalizeLF(string(raw)), nil
}

// HasArtifact informa se um Artifact existe na pasta do Stage.
func (s *RunStore) HasArtifact(stage, name string) bool {
	path, err := s.artifactPath(stage, name)
	if err != nil {
		return false
	}

	s.mux.RLock()
	defer s.mux.RUnlock()

	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// ListArtifacts devolve os caminhos relativos ordenados (com separador `/`)
// dos arquivos gravados na pasta do Stage, incluindo artefatos em subdiretórios
// de dispositivo de 1 nível (`<device>/frr.conf`) e ignorando arquivos `.tmp`.
// Se a pasta ainda não existir, devolve lista vazia sem erro.
func (s *RunStore) ListArtifacts(stage string) ([]string, error) {
	dir, err := s.StageDir(stage)
	if err != nil {
		return nil, err
	}

	s.mux.RLock()
	defer s.mux.RUnlock()

	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return []string{}, nil
		}
		return nil, fmt.Errorf("agents: falha ao listar %s: %w", dir, err)
	}

	out := make([]string, 0, len(entries))
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), tmpSuffix) {
			continue
		}
		if !e.IsDir() {
			out = append(out, e.Name())
			continue
		}
		subEntries, sErr := os.ReadDir(filepath.Join(dir, e.Name()))
		if sErr != nil {
			return nil, fmt.Errorf("agents: falha ao listar %s/%s: %w", dir, e.Name(), sErr)
		}
		for _, se := range subEntries {
			if se.IsDir() || strings.HasSuffix(se.Name(), tmpSuffix) {
				continue
			}
			out = append(out, e.Name()+"/"+se.Name())
		}
	}
	slices.Sort(out)
	return out, nil
}

// FormatStatus gera o resumo legível do comando `status` mostrando o estado da
// Run atual e a conclusão de cada Stage do Pipeline.
func (s *RunStore) FormatStatus(agent *Agent) (string, error) {
	state, err := s.LoadState()
	if err != nil {
		if errors.Is(err, ErrNoActiveRun) {
			return "Nenhuma run ativa encontrada.", nil
		}
		return "", err
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Run: %s\n", state.RunID)
	if state.Tech != "" {
		fmt.Fprintf(&b, "Tech pack: %s\n", state.Tech)
	}
	fmt.Fprintf(&b, "Status: %s\n", state.Status)
	if state.CurrentStage != "" {
		fmt.Fprintf(&b, "Stage atual: %s\n", state.CurrentStage)
	}
	if state.Checkpoint != "" {
		fmt.Fprintf(&b, "Checkpoint pendente: %s\n", state.Checkpoint)
	}
	if state.RenderRetries > 0 {
		fmt.Fprintf(&b, "Round-trips render/validate: %d\n", state.RenderRetries)
	}
	if len(state.RenderCompletedDevices) > 0 && state.Status != RunStatusCompleted {
		fmt.Fprintf(&b, "Dispositivos já renderizados: %s\n", strings.Join(state.RenderCompletedDevices, ", "))
	}
	if strings.TrimSpace(state.LastError) != "" {
		fmt.Fprintf(&b, "Último erro: %s\n", strings.TrimSpace(state.LastError))
	}
	if len(state.WorkspaceFiles) > 0 {
		fmt.Fprintf(&b, "Workspace: %s\n", strings.Join(state.WorkspaceFiles, ", "))
	}

	if agent != nil && len(agent.Stages) > 0 {
		b.WriteString("\nStages:\n")
		curIdx := agent.StageIndex(state.CurrentStage)
		for i, st := range agent.Stages {
			artifacts, lErr := s.ListArtifacts(st.Name)
			if lErr != nil {
				return "", lErr
			}
			label := stageProgressLabel(state, st.Name, i, curIdx, len(artifacts) > 0)
			if len(artifacts) > 0 {
				fmt.Fprintf(&b, "- %s: %s (%s)\n", st.Name, label, strings.Join(artifacts, ", "))
			} else {
				fmt.Fprintf(&b, "- %s: %s\n", st.Name, label)
			}
		}
	}

	return strings.TrimRight(b.String(), "\n"), nil
}

func stageProgressLabel(state RunState, stageName string, idx, curIdx int, hasArtifacts bool) string {
	switch {
	case state.Status == RunStatusCompleted:
		if hasArtifacts {
			return "concluído"
		}
		return "sem artefatos"
	case state.Checkpoint == stageName && state.Status.IsPaused():
		return "checkpoint (" + string(state.Status) + ")"
	case state.CurrentStage == stageName:
		switch state.Status {
		case RunStatusFailedValidation:
			return "falhou validação"
		case RunStatusFailedStage:
			return "falhou"
		case RunStatusCancelled:
			return "cancelado"
		default:
			return "em andamento"
		}
	case curIdx >= 0 && idx < curIdx && hasArtifacts:
		return "concluído"
	case hasArtifacts:
		return "concluído"
	default:
		return "pendente"
	}
}

func (s *RunStore) artifactPath(stage, name string) (string, error) {
	stageDir, err := s.StageDir(stage)
	if err != nil {
		return "", err
	}
	if err := validateArtifactPath(name); err != nil {
		return "", fmt.Errorf("%w: nome de artefato inválido %q: %v", ErrPathEscape, name, err)
	}
	return resolveContained(stageDir, name, s.root)
}

func writeFileAtomic(dst string, data []byte) error {
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, dirPerm); err != nil {
		return fmt.Errorf("agents: falha ao criar diretório %s: %w", dir, err)
	}

	tmp := dst + "." + uuid.NewString()[:8] + tmpSuffix
	if err := os.WriteFile(tmp, data, filePerm); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("agents: falha ao escrever %s: %w", tmp, err)
	}
	if err := renameWithRetry(tmp, dst); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("agents: falha ao gravar %s: %w", dst, err)
	}
	return nil
}

func renameWithRetry(tmp, dst string) error {
	var err error
	for i := 0; i < renameAttempts; i++ {
		if err = os.Rename(tmp, dst); err == nil {
			return nil
		}
		if i < renameAttempts-1 {
			time.Sleep(renameDelay)
		}
	}
	return err
}
