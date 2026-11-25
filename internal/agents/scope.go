package agents

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

var (
	// ErrInvalidSource indica que a coluna Source de um Contract usa um valor
	// fora do vocabulário fechado do ICM.
	ErrInvalidSource = errors.New("agents: source inválido")

	// ErrInvalidScope indica que a coluna Section/Scope de um Contract usa um
	// valor fora do vocabulário fechado do ICM.
	ErrInvalidScope = errors.New("agents: scope inválido")

	// ErrHeadingNotFound indica que um heading declarado em ScopeHeadings não
	// existe no documento Markdown alvo.
	ErrHeadingNotFound = errors.New("agents: heading não encontrado")

	// ErrJSONFieldNotFound indica que um campo declarado em ScopeJSONField não
	// existe no objeto JSON alvo.
	ErrJSONFieldNotFound = errors.New("agents: campo JSON não encontrado")
)

// Executor indica como um Stage é executado pelo Walker.
type Executor string

const (
	ExecutorLLM    Executor = "llm"
	ExecutorScript Executor = "script"
)

// Source indica a origem (e consequentemente a Layer ICM) de uma linha de
// ## Inputs em um Contract.
type Source string

const (
	SourceShared        Source = "Shared"
	SourceTechPack      Source = "Tech pack"
	SourceReference     Source = "Reference"
	SourcePreviousStage Source = "Previous stage"
	SourceRetryOnly     Source = "Retry only"
	SourceResumeOnly    Source = "Resume only"
	SourceUser          Source = "User"
)

// Layer retorna a camada ICM (3 para material estável que vai ao system prompt;
// 4 para artefatos da Run e turno atual que vão ao turn; 0 se inválido).
func (s Source) Layer() int {
	switch s {
	case SourceShared, SourceTechPack, SourceReference:
		return 3
	case SourcePreviousStage, SourceRetryOnly, SourceResumeOnly, SourceUser:
		return 4
	default:
		return 0
	}
}

// ParseSource valida o valor contra o vocabulário fechado de Source.
func ParseSource(raw string) (Source, error) {
	s := Source(strings.TrimSpace(raw))
	if s.Layer() == 0 {
		return "", fmt.Errorf("%w: %q", ErrInvalidSource, raw)
	}
	return s, nil
}

// ScopeKind identifica a variante da gramática fechada de Section/Scope.
type ScopeKind string

const (
	ScopeFullFile     ScopeKind = "full_file"
	ScopeFullText     ScopeKind = "full_text"
	ScopeAllFiles     ScopeKind = "all_files"
	ScopeTitlesOnly   ScopeKind = "titles_only"
	ScopeNamedIn      ScopeKind = "named_in"
	ScopeHeadings     ScopeKind = "headings"
	ScopeJSONField    ScopeKind = "json_field"
	ScopeReadByScript ScopeKind = "read_by_script"
)

// Scope representa o escopo validado de uma linha de ## Inputs.
type Scope struct {
	Kind     ScopeKind
	Raw      string
	Headings []string // preenchido para ScopeHeadings
	Field    string   // preenchido para ScopeJSONField (sem sufixo [])
	RefPath  string   // preenchido para ScopeNamedIn (sem backticks)
}

var (
	jsonFieldRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
	headingSep  = regexp.MustCompile(`^(?:,\s*and\s+|,\s*|\s+and\s+)`)
)

// ParseScope valida e analisa um valor da coluna Section/Scope segundo o
// vocabulário fechado definido em resources/agents/builder/CONTEXT.md.
func ParseScope(raw string) (Scope, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return Scope{}, fmt.Errorf("%w: valor vazio", ErrInvalidScope)
	}

	switch trimmed {
	case "Full file":
		return Scope{Kind: ScopeFullFile, Raw: trimmed}, nil
	case "Full text":
		return Scope{Kind: ScopeFullText, Raw: trimmed}, nil
	case "All files":
		return Scope{Kind: ScopeAllFiles, Raw: trimmed}, nil
	case "Titles only":
		return Scope{Kind: ScopeTitlesOnly, Raw: trimmed}, nil
	case "Read by the script":
		return Scope{Kind: ScopeReadByScript, Raw: trimmed}, nil
	}

	if strings.HasPrefix(trimmed, "Named in ") {
		rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "Named in "))
		if strings.HasPrefix(rest, "`") || strings.HasSuffix(rest, "`") {
			if len(rest) < 3 || !strings.HasPrefix(rest, "`") || !strings.HasSuffix(rest, "`") {
				return Scope{}, fmt.Errorf("%w: backticks malformados em %q", ErrInvalidScope, raw)
			}
			rest = strings.TrimSpace(rest[1 : len(rest)-1])
		}
		if rest == "" || strings.Contains(rest, "`") || strings.ContainsAny(rest, " \t\n\r") {
			return Scope{}, fmt.Errorf("%w: caminho inválido em %q", ErrInvalidScope, raw)
		}
		return Scope{Kind: ScopeNamedIn, Raw: trimmed, RefPath: rest}, nil
	}

	if strings.HasPrefix(trimmed, "`") && strings.HasSuffix(trimmed, "`") && len(trimmed) >= 3 {
		inner := trimmed[1 : len(trimmed)-1]
		if strings.Contains(inner, "`") {
			return Scope{}, fmt.Errorf("%w: %q", ErrInvalidScope, raw)
		}
		field := strings.TrimSuffix(inner, "[]")
		if !jsonFieldRe.MatchString(field) {
			return Scope{}, fmt.Errorf("%w: campo JSON inválido em %q", ErrInvalidScope, raw)
		}
		return Scope{Kind: ScopeJSONField, Raw: trimmed, Field: field}, nil
	}

	if strings.HasPrefix(trimmed, `"`) {
		headings, err := parseQuotedHeadings(trimmed)
		if err != nil {
			return Scope{}, fmt.Errorf("%w: %q (%v)", ErrInvalidScope, raw, err)
		}
		return Scope{Kind: ScopeHeadings, Raw: trimmed, Headings: headings}, nil
	}

	return Scope{}, fmt.Errorf("%w: %q", ErrInvalidScope, raw)
}

func parseQuotedHeadings(s string) ([]string, error) {
	var headings []string
	rest := s
	for {
		if !strings.HasPrefix(rest, `"`) {
			return nil, fmt.Errorf("esperava aspas em %q", rest)
		}
		rest = rest[1:]
		end := strings.IndexByte(rest, '"')
		if end < 0 {
			return nil, fmt.Errorf("aspas não fechadas")
		}
		h := strings.TrimSpace(rest[:end])
		if h == "" {
			return nil, fmt.Errorf("heading vazio")
		}
		headings = append(headings, h)
		rest = rest[end+1:]
		if rest == "" {
			return headings, nil
		}
		loc := headingSep.FindStringIndex(rest)
		if loc == nil {
			return nil, fmt.Errorf("separador inválido em %q", rest)
		}
		rest = rest[loc[1]:]
		if rest == "" {
			return nil, fmt.Errorf("separador final sem heading")
		}
	}
}

// normalizeLF padroniza finais de linha CRLF e CR para LF.
func normalizeLF(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.ReplaceAll(s, "\r", "\n")
}

// ExtractMarkdownSections extrai as seções Markdown correspondentes aos
// headings solicitados (em ordem). Cada seção inclui seu cabeçalho e todas as
// subseções de nível mais profundo até o próximo cabeçalho de nível igual ou
// superior. Falha com ErrHeadingNotFound se qualquer heading não existir.
func ExtractMarkdownSections(doc string, headings []string) (string, error) {
	lines := strings.Split(normalizeLF(doc), "\n")

	type mdSection struct {
		title string
		text  string
	}
	var parsed []mdSection

	type openSec struct {
		title string
		level int
		start int
	}
	var stack []openSec

	closeDownTo := func(level, endLine int) {
		for len(stack) > 0 && stack[len(stack)-1].level >= level {
			top := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			body := strings.TrimRight(strings.Join(lines[top.start:endLine], "\n"), "\n \t")
			parsed = append(parsed, mdSection{title: top.title, text: body})
		}
	}

	inFence := false
	fenceChar := byte(0)
	fenceLen := 0

	for i, line := range lines {
		trimmed := strings.TrimLeft(line, " \t")
		if isFenceToggle(trimmed, &inFence, &fenceChar, &fenceLen) {
			continue
		}
		if inFence {
			continue
		}
		if level, title, ok := parseATXHeading(trimmed); ok {
			closeDownTo(level, i)
			stack = append(stack, openSec{title: title, level: level, start: i})
		}
	}
	closeDownTo(0, len(lines))

	byTitle := make(map[string]string, len(parsed))
	for _, s := range parsed {
		if _, exists := byTitle[s.title]; !exists {
			byTitle[s.title] = s.text
		}
	}

	out := make([]string, 0, len(headings))
	for _, want := range headings {
		sec, ok := byTitle[want]
		if !ok {
			return "", fmt.Errorf("%w: %q", ErrHeadingNotFound, want)
		}
		out = append(out, sec)
	}
	return strings.Join(out, "\n\n"), nil
}

// isFenceToggle atualiza o estado de code fence Markdown (``` ou ~~~).
func isFenceToggle(trimmed string, inFence *bool, fenceChar *byte, fenceLen *int) bool {
	if len(trimmed) < 3 {
		return false
	}
	ch := trimmed[0]
	if ch != '`' && ch != '~' {
		return false
	}
	n := 0
	for n < len(trimmed) && trimmed[n] == ch {
		n++
	}
	if n < 3 {
		return false
	}
	if !*inFence {
		*inFence = true
		*fenceChar = ch
		*fenceLen = n
		return true
	}
	if ch == *fenceChar && n >= *fenceLen && strings.TrimSpace(trimmed[n:]) == "" {
		*inFence = false
		*fenceChar = 0
		*fenceLen = 0
		return true
	}
	return false
}

// parseATXHeading reconhece cabeçalhos Markdown `# ...` até `###### ...`.
func parseATXHeading(trimmed string) (int, string, bool) {
	if len(trimmed) == 0 || trimmed[0] != '#' {
		return 0, "", false
	}
	level := 0
	for level < len(trimmed) && level < 6 && trimmed[level] == '#' {
		level++
	}
	if level >= len(trimmed) || (trimmed[level] != ' ' && trimmed[level] != '\t') {
		return 0, "", false
	}
	title := strings.TrimSpace(trimmed[level:])
	// Remove fechamento ATX opcional (ex.: "## Title ##").
	title = strings.TrimRight(title, " \t")
	if strings.HasSuffix(title, "#") {
		without := strings.TrimRight(title, "#")
		if without == "" || strings.HasSuffix(without, " ") || strings.HasSuffix(without, "\t") {
			title = strings.TrimSpace(without)
		}
	}
	if title == "" {
		return 0, "", false
	}
	return level, title, true
}

// ExtractJSONField extrai um campo de topo de um objeto JSON e o serializa
// sempre como um objeto JSON nomeado `{"<field>": <value>}` para preservar o
// nome semântico no contexto do modelo (decisão do protótipo gemma-4-e4b).
func ExtractJSONField(raw []byte, field string) (string, error) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return "", fmt.Errorf("JSON inválido: %w", err)
	}
	if obj == nil {
		return "", fmt.Errorf("JSON não é um objeto")
	}
	val, ok := obj[field]
	if !ok {
		return "", fmt.Errorf("%w: %q", ErrJSONFieldNotFound, field)
	}
	wrapped := map[string]json.RawMessage{field: val}
	out, err := json.MarshalIndent(wrapped, "", "  ")
	if err != nil {
		return "", fmt.Errorf("falha ao serializar campo %q: %w", field, err)
	}
	return string(out), nil
}

// ParseNamedArtifact extrai o nome do arquivo selecionado na linha 1 de um
// artefato como `example.md`. Retorna ("", false) quando o arquivo está vazio,
// traz `none`, ou começa diretamente por `why:` (nenhuma seleção).
func ParseNamedArtifact(content string) (string, bool) {
	for _, line := range strings.Split(normalizeLF(content), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		trimmed = strings.TrimSpace(strings.Trim(trimmed, "`"))
		if trimmed == "" || strings.EqualFold(trimmed, "none") || strings.HasPrefix(strings.ToLower(trimmed), "why:") {
			return "", false
		}
		return trimmed, true
	}
	return "", false
}
