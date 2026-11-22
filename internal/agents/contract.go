package agents

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

var (
	// ErrInvalidContract indica que um arquivo CONTEXT.md viola a estrutura
	// esperada pelo Walker (frontmatter, tabelas ou vocabulário fechado).
	ErrInvalidContract = errors.New("agents: contrato inválido")
)

// StageMeta é o frontmatter YAML de um stages/NN-<name>/CONTEXT.md.
type StageMeta struct {
	Name           string   `yaml:"name"`
	Executor       Executor `yaml:"executor"`
	Checkpoint     string   `yaml:"checkpoint,omitempty"`
	CheckpointWhen string   `yaml:"checkpoint_when,omitempty"`
	Description    string   `yaml:"description"`
}

// InputSpec é uma linha da tabela ## Inputs de um Contract.
type InputSpec struct {
	Source   Source
	Location string
	Scope    Scope
	Why      string
}

// CheckpointSpec é uma linha da tabela ## Checkpoints de um Contract.
type CheckpointSpec struct {
	AfterStep     string
	AgentPresents string
	HumanDecides  string
}

// AuditSpec é uma linha da tabela ## Audit de um Contract.
type AuditSpec struct {
	Check         string
	PassCondition string
}

// OutputSpec é uma linha da tabela ## Outputs de um Contract.
type OutputSpec struct {
	Artifact string
	Location string
	Format   string
}

// Stage representa um estágio numerado do Pipeline de um Agent.
type Stage struct {
	Number      int
	Name        string
	Dir         string
	Meta        StageMeta
	Body        string
	Inputs      []InputSpec
	Checkpoints []CheckpointSpec
	Audit       []AuditSpec
	Outputs     []OutputSpec
}

// HasCheckpoint informa se o Stage declara alguma pausa humana.
func (s Stage) HasCheckpoint() bool {
	return s.Meta.Checkpoint == "always" || s.Meta.CheckpointWhen != "" || len(s.Checkpoints) > 0
}

// AlwaysPauses informa se o Stage sempre pausa após a execução (ex.: 03-plan).
func (s Stage) AlwaysPauses() bool {
	return s.Meta.Checkpoint == "always"
}

// TechPackEntry é uma entrada da tabela ## Tech Pack Selection em
// resources/agents/<agent>/CONTEXT.md.
type TechPackEntry struct {
	Slug   string
	Covers string
}

// Agent é a definição carregada e validada de um Agent ICM (Layers 1 a 3).
type Agent struct {
	Name       string
	Root       string
	AgentsRoot string
	Context    string
	TechPacks  []TechPackEntry
	Stages     []Stage
}

// StageByName procura um Stage pelo nome (ex.: "01-intent").
func (a *Agent) StageByName(name string) (*Stage, bool) {
	for i := range a.Stages {
		if a.Stages[i].Name == name {
			return &a.Stages[i], true
		}
	}
	return nil, false
}

// StageIndex retorna o índice do Stage no Pipeline, ou -1 se não existir.
func (a *Agent) StageIndex(name string) int {
	for i := range a.Stages {
		if a.Stages[i].Name == name {
			return i
		}
	}
	return -1
}

// HasTechPack informa se o slug está declarado na tabela Tech Pack Selection.
func (a *Agent) HasTechPack(slug string) bool {
	for _, tp := range a.TechPacks {
		if tp.Slug == slug {
			return true
		}
	}
	return false
}

// TechPackSlugs devolve os slugs declarados na tabela Tech Pack Selection.
func (a *Agent) TechPackSlugs() []string {
	out := make([]string, 0, len(a.TechPacks))
	for _, tp := range a.TechPacks {
		out = append(out, tp.Slug)
	}
	return out
}

// ParseStageContract lê e valida um stages/NN-<name>/CONTEXT.md.
func ParseStageContract(path string, expectedName string, number int) (Stage, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Stage{}, fmt.Errorf("lendo contrato %s: %w", path, err)
	}
	return parseStageContractContent(string(raw), path, expectedName, number)
}

func parseStageContractContent(raw, path, expectedName string, number int) (Stage, error) {
	content := normalizeLF(raw)
	front, body, err := splitFrontmatter(content)
	if err != nil {
		return Stage{}, fmt.Errorf("%w (%s): %v", ErrInvalidContract, path, err)
	}

	var meta StageMeta
	if err := yaml.Unmarshal([]byte(front), &meta); err != nil {
		return Stage{}, fmt.Errorf("%w (%s): frontmatter YAML inválido: %v", ErrInvalidContract, path, err)
	}

	meta.Name = strings.TrimSpace(meta.Name)
	meta.Description = strings.TrimSpace(meta.Description)
	meta.Checkpoint = strings.TrimSpace(meta.Checkpoint)
	meta.CheckpointWhen = strings.TrimSpace(meta.CheckpointWhen)

	if meta.Name == "" {
		return Stage{}, fmt.Errorf("%w (%s): campo 'name' ausente no frontmatter", ErrInvalidContract, path)
	}
	if expectedName != "" && meta.Name != expectedName {
		return Stage{}, fmt.Errorf("%w (%s): frontmatter name=%q diverge da pasta %q", ErrInvalidContract, path, meta.Name, expectedName)
	}
	if meta.Executor != ExecutorLLM && meta.Executor != ExecutorScript {
		return Stage{}, fmt.Errorf("%w (%s): executor inválido %q (esperado %q ou %q)", ErrInvalidContract, path, meta.Executor, ExecutorLLM, ExecutorScript)
	}
	if meta.Description == "" {
		return Stage{}, fmt.Errorf("%w (%s): campo 'description' ausente no frontmatter", ErrInvalidContract, path)
	}
	if meta.Checkpoint != "" && meta.Checkpoint != "always" {
		return Stage{}, fmt.Errorf("%w (%s): campo 'checkpoint' inválido %q (esperado \"always\")", ErrInvalidContract, path, meta.Checkpoint)
	}
	if meta.CheckpointWhen != "" {
		if err := validateBareFilename(meta.CheckpointWhen); err != nil {
			return Stage{}, fmt.Errorf("%w (%s): checkpoint_when inválido %q: %v", ErrInvalidContract, path, meta.CheckpointWhen, err)
		}
	}

	inputs, err := parseInputsTable(body, path, meta.Executor)
	if err != nil {
		return Stage{}, err
	}
	outputs, err := parseOutputsTable(body, path)
	if err != nil {
		return Stage{}, err
	}
	checkpoints, err := parseCheckpointsTable(body, path)
	if err != nil {
		return Stage{}, err
	}
	audit, err := parseAuditTable(body, path)
	if err != nil {
		return Stage{}, err
	}

	return Stage{
		Number:      number,
		Name:        meta.Name,
		Dir:         filepath.Dir(path),
		Meta:        meta,
		Body:        strings.TrimSpace(body),
		Inputs:      inputs,
		Checkpoints: checkpoints,
		Audit:       audit,
		Outputs:     outputs,
	}, nil
}

// splitFrontmatter separa um bloco YAML delimitado por linhas `---` no topo do
// arquivo (já normalizado para LF).
func splitFrontmatter(content string) (string, string, error) {
	trimmed := strings.TrimPrefix(content, "\uFEFF") // tolera BOM UTF-8
	lines := strings.Split(trimmed, "\n")
	if len(lines) < 3 || strings.TrimSpace(lines[0]) != "---" {
		return "", "", fmt.Errorf("frontmatter YAML ausente")
	}
	end := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			end = i
			break
		}
	}
	if end < 0 {
		return "", "", fmt.Errorf("frontmatter YAML não fechado (falta ---)")
	}
	front := strings.Join(lines[1:end], "\n")
	body := strings.Join(lines[end+1:], "\n")
	return front, body, nil
}

func parseInputsTable(body, path string, executor Executor) ([]InputSpec, error) {
	sec, ok := extractH2SectionBody(body, "Inputs")
	if !ok {
		return nil, fmt.Errorf("%w (%s): seção ## Inputs ausente", ErrInvalidContract, path)
	}
	tables := parseMarkdownTables(sec)
	if len(tables) == 0 {
		return nil, fmt.Errorf("%w (%s): tabela ausente em ## Inputs", ErrInvalidContract, path)
	}
	tbl := tables[0]
	if err := requireHeaders(tbl[0], []string{"Source", "File/Location", "Section/Scope", "Why"}); err != nil {
		return nil, fmt.Errorf("%w (%s): ## Inputs: %v", ErrInvalidContract, path, err)
	}

	specs := make([]InputSpec, 0, len(tbl)-1)
	for i, row := range tbl[1:] {
		if len(row) < 4 {
			return nil, fmt.Errorf("%w (%s): ## Inputs linha %d tem %d colunas (esperado 4)", ErrInvalidContract, path, i+1, len(row))
		}
		src, err := ParseSource(row[0])
		if err != nil {
			return nil, fmt.Errorf("%w (%s): ## Inputs linha %d: %w", ErrInvalidContract, path, i+1, err)
		}
		loc := stripOuterBackticks(row[1])
		if loc == "" {
			return nil, fmt.Errorf("%w (%s): ## Inputs linha %d: File/Location vazio", ErrInvalidContract, path, i+1)
		}
		scope, err := ParseScope(row[2])
		if err != nil {
			return nil, fmt.Errorf("%w (%s): ## Inputs linha %d: %w", ErrInvalidContract, path, i+1, err)
		}
		if src == SourceUser && scope.Kind != ScopeFullText {
			return nil, fmt.Errorf("%w (%s): ## Inputs linha %d: Source %q requer Scope \"Full text\" (recebeu %q)", ErrInvalidContract, path, i+1, src, scope.Raw)
		}
		if scope.Kind == ScopeFullText && src != SourceUser {
			return nil, fmt.Errorf("%w (%s): ## Inputs linha %d: Scope \"Full text\" requer Source \"User\" (recebeu %q)", ErrInvalidContract, path, i+1, src)
		}
		if scope.Kind == ScopeReadByScript && executor != ExecutorScript {
			return nil, fmt.Errorf("%w (%s): ## Inputs linha %d: Scope \"Read by the script\" só é válido em stage executor=script", ErrInvalidContract, path, i+1)
		}
		specs = append(specs, InputSpec{
			Source:   src,
			Location: loc,
			Scope:    scope,
			Why:      row[3],
		})
	}
	return specs, nil
}

func parseOutputsTable(body, path string) ([]OutputSpec, error) {
	sec, ok := extractH2SectionBody(body, "Outputs")
	if !ok {
		return nil, fmt.Errorf("%w (%s): seção ## Outputs ausente", ErrInvalidContract, path)
	}
	tables := parseMarkdownTables(sec)
	if len(tables) == 0 {
		return nil, fmt.Errorf("%w (%s): tabela ausente em ## Outputs", ErrInvalidContract, path)
	}
	tbl := tables[0]
	if err := requireHeaders(tbl[0], []string{"Artifact", "Location", "Format"}); err != nil {
		return nil, fmt.Errorf("%w (%s): ## Outputs: %v", ErrInvalidContract, path, err)
	}

	specs := make([]OutputSpec, 0, len(tbl)-1)
	seen := make(map[string]bool, len(tbl)-1)
	for i, row := range tbl[1:] {
		if len(row) < 3 {
			return nil, fmt.Errorf("%w (%s): ## Outputs linha %d tem %d colunas (esperado 3)", ErrInvalidContract, path, i+1, len(row))
		}
		loc := stripOuterBackticks(row[1])
		if err := validateBareFilename(loc); err != nil {
			return nil, fmt.Errorf("%w (%s): ## Outputs linha %d: Location inválido %q: %v", ErrInvalidContract, path, i+1, row[1], err)
		}
		if seen[loc] {
			return nil, fmt.Errorf("%w (%s): ## Outputs declara Location duplicado %q", ErrInvalidContract, path, loc)
		}
		seen[loc] = true
		specs = append(specs, OutputSpec{
			Artifact: row[0],
			Location: loc,
			Format:   row[2],
		})
	}
	if len(specs) == 0 {
		return nil, fmt.Errorf("%w (%s): ## Outputs não declara nenhum artefato", ErrInvalidContract, path)
	}
	return specs, nil
}

func parseCheckpointsTable(body, path string) ([]CheckpointSpec, error) {
	sec, ok := extractH2SectionBody(body, "Checkpoints")
	if !ok {
		return nil, nil
	}
	tables := parseMarkdownTables(sec)
	if len(tables) == 0 {
		return nil, nil
	}
	tbl := tables[0]
	if err := requireHeaders(tbl[0], []string{"After Step", "Agent Presents", "Human Decides"}); err != nil {
		return nil, fmt.Errorf("%w (%s): ## Checkpoints: %v", ErrInvalidContract, path, err)
	}
	out := make([]CheckpointSpec, 0, len(tbl)-1)
	for i, row := range tbl[1:] {
		if len(row) < 3 {
			return nil, fmt.Errorf("%w (%s): ## Checkpoints linha %d tem %d colunas (esperado 3)", ErrInvalidContract, path, i+1, len(row))
		}
		out = append(out, CheckpointSpec{
			AfterStep:     row[0],
			AgentPresents: row[1],
			HumanDecides:  row[2],
		})
	}
	return out, nil
}

func parseAuditTable(body, path string) ([]AuditSpec, error) {
	sec, ok := extractH2SectionBody(body, "Audit")
	if !ok {
		return nil, nil
	}
	tables := parseMarkdownTables(sec)
	if len(tables) == 0 {
		return nil, nil
	}
	tbl := tables[0]
	if err := requireHeaders(tbl[0], []string{"Check", "Pass Condition"}); err != nil {
		return nil, fmt.Errorf("%w (%s): ## Audit: %v", ErrInvalidContract, path, err)
	}
	out := make([]AuditSpec, 0, len(tbl)-1)
	for i, row := range tbl[1:] {
		if len(row) < 2 {
			return nil, fmt.Errorf("%w (%s): ## Audit linha %d tem %d colunas (esperado 2)", ErrInvalidContract, path, i+1, len(row))
		}
		out = append(out, AuditSpec{
			Check:         row[0],
			PassCondition: row[1],
		})
	}
	return out, nil
}

func parseTechPackSelection(contextDoc, path string) ([]TechPackEntry, error) {
	sec, ok := extractH2SectionBody(contextDoc, "Tech Pack Selection")
	if !ok {
		return nil, nil
	}
	tables := parseMarkdownTables(sec)
	if len(tables) == 0 {
		return nil, fmt.Errorf("%w (%s): tabela ausente em ## Tech Pack Selection", ErrInvalidContract, path)
	}
	tbl := tables[0]
	if err := requireHeaders(tbl[0], []string{"Slug", "Covers"}); err != nil {
		return nil, fmt.Errorf("%w (%s): ## Tech Pack Selection: %v", ErrInvalidContract, path, err)
	}

	entries := make([]TechPackEntry, 0, len(tbl)-1)
	seen := make(map[string]bool, len(tbl)-1)
	for i, row := range tbl[1:] {
		if len(row) < 2 {
			return nil, fmt.Errorf("%w (%s): ## Tech Pack Selection linha %d tem %d colunas (esperado 2)", ErrInvalidContract, path, i+1, len(row))
		}
		slug := stripOuterBackticks(row[0])
		if err := validateSlug(slug); err != nil {
			return nil, fmt.Errorf("%w (%s): ## Tech Pack Selection linha %d: slug inválido %q: %v", ErrInvalidContract, path, i+1, row[0], err)
		}
		if seen[slug] {
			return nil, fmt.Errorf("%w (%s): ## Tech Pack Selection declara slug duplicado %q", ErrInvalidContract, path, slug)
		}
		seen[slug] = true
		entries = append(entries, TechPackEntry{
			Slug:   slug,
			Covers: row[1],
		})
	}
	return entries, nil
}

// extractH2SectionBody devolve o conteúdo sob `## <title>` até o próximo `## `
// ou `# ` (ignorando cabeçalhos dentro de blocos cercados).
func extractH2SectionBody(doc, title string) (string, bool) {
	lines := strings.Split(normalizeLF(doc), "\n")
	inFence := false
	fenceChar := byte(0)
	fenceLen := 0
	capturing := false
	var out []string

	for _, line := range lines {
		trimmed := strings.TrimLeft(line, " \t")
		if isFenceToggle(trimmed, &inFence, &fenceChar, &fenceLen) {
			if capturing {
				out = append(out, line)
			}
			continue
		}
		if !inFence {
			if level, hTitle, ok := parseATXHeading(trimmed); ok {
				if capturing && level <= 2 {
					break
				}
				if level == 2 && hTitle == title {
					capturing = true
					continue
				}
			}
		}
		if capturing {
			out = append(out, line)
		}
	}
	if !capturing {
		return "", false
	}
	return strings.Join(out, "\n"), true
}

// parseMarkdownTables extrai todas as tabelas Markdown de um trecho,
// preservando pipes escapados (`\|`) dentro de células e ignorando a linha
// separadora `|---|---|`.
func parseMarkdownTables(body string) [][][]string {
	var tables [][][]string
	var cur [][]string

	inFence := false
	fenceChar := byte(0)
	fenceLen := 0

	flush := func() {
		if len(cur) > 0 {
			tables = append(tables, cur)
			cur = nil
		}
	}

	for _, rawLine := range strings.Split(normalizeLF(body), "\n") {
		trimmed := strings.TrimSpace(rawLine)
		if isFenceToggle(trimmed, &inFence, &fenceChar, &fenceLen) {
			flush()
			continue
		}
		if inFence {
			continue
		}
		if !strings.HasPrefix(trimmed, "|") {
			flush()
			continue
		}
		cells := splitTableRow(trimmed)
		if isSeparatorRow(cells) {
			continue
		}
		cur = append(cur, cells)
	}
	flush()
	return tables
}

func splitTableRow(line string) []string {
	s := strings.TrimPrefix(line, "|")
	// Remove o pipe final apenas se não estiver escapado.
	if strings.HasSuffix(s, "|") && !strings.HasSuffix(s, `\|`) {
		s = s[:len(s)-1]
	}

	var cells []string
	var buf strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) && s[i+1] == '|' {
			buf.WriteByte('|')
			i++
			continue
		}
		if s[i] == '|' {
			cells = append(cells, strings.TrimSpace(buf.String()))
			buf.Reset()
			continue
		}
		buf.WriteByte(s[i])
	}
	cells = append(cells, strings.TrimSpace(buf.String()))
	return cells
}

func isSeparatorRow(cells []string) bool {
	if len(cells) == 0 {
		return false
	}
	for _, c := range cells {
		c = strings.TrimSpace(c)
		if c == "" {
			return false
		}
		trimmed := strings.Trim(c, ":- ")
		if trimmed != "" || !strings.Contains(c, "-") {
			return false
		}
	}
	return true
}

func requireHeaders(got, want []string) error {
	if len(got) < len(want) || !slices.Equal(got[:len(want)], want) {
		return fmt.Errorf("cabeçalhos inválidos %v (esperado %v)", got, want)
	}
	return nil
}

func stripOuterBackticks(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && strings.HasPrefix(s, "`") && strings.HasSuffix(s, "`") {
		return strings.TrimSpace(s[1 : len(s)-1])
	}
	return s
}
