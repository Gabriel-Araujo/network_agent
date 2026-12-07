package agents

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

var (
	// ErrInvalidNamedSelection indica que o nome gravado no artefato referenciado
	// por `Named in <path>` escapa do diretório alvo ou não corresponde a nenhum
	// arquivo existente nele.
	ErrInvalidNamedSelection = errors.New("agents: seleção inválida em Named in")
)

// AssembleOptions controla a montagem do contexto de um Stage pelo Walker.
type AssembleOptions struct {
	Tech     string    // slug do Tech pack vinculado a {{TECH}} (ex.: "bgp")
	Run      *RunStore // Run tree para inputs de Layer 4 e referências Named in
	UserTurn string    // mensagem atual do usuário para SourceUser / Full text
	Retry    bool      // inclui linhas SourceRetryOnly quando true
	Resume   bool      // inclui linhas SourceResumeOnly quando true
}

// ResolvedInput representa uma linha de ## Inputs após resolução de caminho e
// extração de Scope.
type ResolvedInput struct {
	Spec    InputSpec
	Path    string
	Label   string
	Content string
	Skipped bool
}

// StageContext contém o contexto montado para um Stage: Layer 2+3 no
// SystemPrompt e Layer 4 no UserPrompt, além das entradas individuais.
type StageContext struct {
	Stage        string
	SystemPrompt string
	UserPrompt   string
	SystemInputs []ResolvedInput
	TurnInputs   []ResolvedInput
}

// AssembleStageContext monta o contexto de um Stage do Agent respeitando
// estritamente sua tabela ## Inputs:
//   - Layer 3 (Shared, Tech pack, Reference) → SystemPrompt
//   - Layer 4 (Previous stage, Retry only, Resume only, User) → UserPrompt
func (a *Agent) AssembleStageContext(stageName string, opts AssembleOptions) (*StageContext, error) {
	st, ok := a.StageByName(stageName)
	if !ok {
		return nil, fmt.Errorf("agents: stage %q não encontrado em %q", stageName, a.Name)
	}
	return AssembleStageContext(a, *st, opts)
}

// AssembleStageContext resolve todos os inputs declarados no Contract de st.
func AssembleStageContext(agent *Agent, st Stage, opts AssembleOptions) (*StageContext, error) {
	ctx := &StageContext{
		Stage: st.Name,
	}

	sysParts := []string{st.Body}
	var turnParts []string

	for _, in := range st.Inputs {
		res, err := resolveInput(agent, st, in, opts)
		if err != nil {
			return nil, fmt.Errorf("stage %s input (%s | %s | %s): %w", st.Name, in.Source, in.Location, in.Scope.Raw, err)
		}

		if in.Source.Layer() == 3 {
			ctx.SystemInputs = append(ctx.SystemInputs, res)
			if !res.Skipped {
				sysParts = append(sysParts, formatResolvedSection(res))
			}
		} else {
			ctx.TurnInputs = append(ctx.TurnInputs, res)
			if !res.Skipped {
				turnParts = append(turnParts, formatResolvedSection(res))
			}
		}
	}

	ctx.SystemPrompt = strings.Join(sysParts, "\n\n---\n\n")
	ctx.UserPrompt = strings.Join(turnParts, "\n\n---\n\n")
	return ctx, nil
}

func resolveInput(agent *Agent, st Stage, in InputSpec, opts AssembleOptions) (ResolvedInput, error) {
	res := ResolvedInput{Spec: in}

	if in.Scope.Kind == ScopeReadByScript {
		res.Skipped = true
		return res, nil
	}
	if in.Source == SourceRetryOnly && !opts.Retry {
		res.Skipped = true
		return res, nil
	}
	if in.Source == SourceResumeOnly && !opts.Resume {
		res.Skipped = true
		return res, nil
	}
	if in.Source == SourceUser {
		text := strings.TrimSpace(normalizeLF(opts.UserTurn))
		if text == "" {
			res.Skipped = true
			return res, nil
		}
		res.Label = fmt.Sprintf("%s (%s)", in.Source, in.Location)
		res.Content = text
		return res, nil
	}

	expandedLoc, err := expandTechPlaceholder(in.Location, opts.Tech)
	if err != nil {
		return res, err
	}

	target, err := resolveInputTarget(agent, st, in.Source, expandedLoc, opts.Run)
	if err != nil {
		return res, err
	}
	res.Path = target
	res.Label = formatInputLabel(in.Source, expandedLoc, in.Scope)

	switch in.Scope.Kind {
	case ScopeFullFile:
		content, err := readNormalizedFile(target)
		if err != nil {
			return res, err
		}
		res.Content = content
		return res, nil

	case ScopeAllFiles:
		withLineNums := in.Source == SourceRetryOnly
		content, err := readAllFilesInDir(target, withLineNums)
		if err != nil {
			return res, err
		}
		res.Content = content
		return res, nil

	case ScopeTitlesOnly:
		content, err := listMarkdownTitles(target)
		if err != nil {
			return res, err
		}
		res.Content = content
		return res, nil

	case ScopeHeadings:
		content, err := readNormalizedFile(target)
		if err != nil {
			return res, err
		}
		extracted, err := ExtractMarkdownSections(content, in.Scope.Headings)
		if err != nil {
			return res, fmt.Errorf("em %s: %w", target, err)
		}
		res.Content = extracted
		return res, nil

	case ScopeJSONField:
		raw, err := os.ReadFile(target)
		if err != nil {
			return res, fmt.Errorf("lendo %s: %w", target, err)
		}
		extracted, err := ExtractJSONField(raw, in.Scope.Field)
		if err != nil {
			return res, fmt.Errorf("em %s: %w", target, err)
		}
		res.Content = extracted
		return res, nil

	case ScopeNamedIn:
		selectedPath, selectedName, ok, err := resolveNamedIn(st, target, in.Scope.RefPath, opts)
		if err != nil {
			return res, err
		}
		if !ok {
			res.Skipped = true
			res.Path = ""
			return res, nil
		}
		content, err := readNormalizedFile(selectedPath)
		if err != nil {
			return res, err
		}
		res.Path = selectedPath
		res.Label = fmt.Sprintf("%s: %s%s", in.Source, ensureTrailingSlash(expandedLoc), selectedName)
		res.Content = content
		return res, nil

	default:
		return res, fmt.Errorf("%w: %q", ErrInvalidScope, in.Scope.Raw)
	}
}

func resolveInputTarget(agent *Agent, st Stage, src Source, relPath string, run *RunStore) (string, error) {
	if src.Layer() == 3 {
		return resolveContained(st.Dir, relPath, agent.AgentsRoot)
	}
	if run == nil {
		return "", fmt.Errorf("RunStore obrigatório para input de Layer 4 (%s)", src)
	}
	stageRunDir, err := run.StageDir(st.Name)
	if err != nil {
		return "", err
	}
	return resolveContained(stageRunDir, relPath, run.Root())
}

func expandTechPlaceholder(s, tech string) (string, error) {
	if !strings.Contains(s, "{{TECH}}") {
		return s, nil
	}
	if strings.TrimSpace(tech) == "" {
		return "", fmt.Errorf("placeholder {{TECH}} não vinculado (tech pack vazio)")
	}
	if err := validateSlug(tech); err != nil {
		return "", fmt.Errorf("slug de tech pack inválido %q: %w", tech, err)
	}
	return strings.ReplaceAll(s, "{{TECH}}", tech), nil
}

func readNormalizedFile(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("lendo %s: %w", path, err)
	}
	if info.IsDir() {
		return "", fmt.Errorf("%s é um diretório (esperado arquivo)", path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("lendo %s: %w", path, err)
	}
	return normalizeLF(string(raw)), nil
}

func readAllFilesInDir(dir string, withLineNumbers bool) (string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", fmt.Errorf("lendo diretório %s: %w", dir, err)
	}
	var relNames []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), tmpSuffix) {
			continue
		}
		if !e.IsDir() {
			relNames = append(relNames, e.Name())
			continue
		}
		subEntries, sErr := os.ReadDir(filepath.Join(dir, e.Name()))
		if sErr != nil {
			return "", fmt.Errorf("lendo subdiretório %s/%s: %w", dir, e.Name(), sErr)
		}
		for _, se := range subEntries {
			if se.IsDir() || strings.HasSuffix(se.Name(), tmpSuffix) {
				continue
			}
			relNames = append(relNames, e.Name()+"/"+se.Name())
		}
	}
	slices.Sort(relNames)

	parts := make([]string, 0, len(relNames))
	for _, rel := range relNames {
		content, err := readNormalizedFile(filepath.Join(dir, filepath.FromSlash(rel)))
		if err != nil {
			return "", err
		}
		body := strings.TrimRight(content, "\n")
		if withLineNumbers && body != "" {
			body = formatWithLineNumbers(body)
		}
		parts = append(parts, fmt.Sprintf("### %s\n\n%s", rel, body))
	}
	return strings.Join(parts, "\n\n"), nil
}

func formatWithLineNumbers(content string) string {
	lines := strings.Split(content, "\n")
	var b strings.Builder
	for i, line := range lines {
		if i > 0 {
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, "%4d | %s", i+1, line)
	}
	return b.String()
}

func listMarkdownTitles(dir string) (string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", fmt.Errorf("lendo diretório %s: %w", dir, err)
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(strings.ToLower(e.Name()), ".md") {
			names = append(names, e.Name())
		}
	}
	slices.Sort(names)

	lines := make([]string, 0, len(names))
	for _, name := range names {
		content, err := readNormalizedFile(filepath.Join(dir, name))
		if err != nil {
			return "", err
		}
		title := firstH1Heading(content)
		if title == "" {
			title = "(untitled)"
		}
		lines = append(lines, fmt.Sprintf("- %s: %s", name, title))
	}
	return strings.Join(lines, "\n"), nil
}

func firstH1Heading(doc string) string {
	inFence := false
	fenceChar := byte(0)
	fenceLen := 0
	for _, line := range strings.Split(normalizeLF(doc), "\n") {
		trimmed := strings.TrimLeft(line, " \t")
		if isFenceToggle(trimmed, &inFence, &fenceChar, &fenceLen) {
			continue
		}
		if inFence {
			continue
		}
		if level, title, ok := parseATXHeading(trimmed); ok && level == 1 {
			return title
		}
	}
	return ""
}

func resolveNamedIn(st Stage, targetDir, refPath string, opts AssembleOptions) (string, string, bool, error) {
	validNames, err := listRegularFilenames(targetDir)
	if err != nil {
		return "", "", false, err
	}
	if opts.Run == nil {
		return "", "", false, fmt.Errorf("RunStore obrigatório para resolver Named in %q", refPath)
	}
	expandedRef, err := expandTechPlaceholder(refPath, opts.Tech)
	if err != nil {
		return "", "", false, err
	}
	stageRunDir, err := opts.Run.StageDir(st.Name)
	if err != nil {
		return "", "", false, err
	}
	refAbs, err := resolveContained(stageRunDir, expandedRef, opts.Run.Root())
	if err != nil {
		return "", "", false, err
	}

	raw, err := os.ReadFile(refAbs)
	if err != nil {
		if os.IsNotExist(err) {
			// Artefato ausente conta como nenhuma seleção (builder/CONTEXT.md).
			return "", "", false, nil
		}
		return "", "", false, fmt.Errorf("lendo %s: %w", refAbs, err)
	}

	selected, ok, err := ValidateNamedSelection(targetDir, string(raw))
	if err != nil {
		return "", "", false, err
	}
	if !ok {
		return "", "", false, nil
	}
	_ = validNames
	selectedPath, err := resolveContained(targetDir, selected, targetDir)
	if err != nil {
		return "", "", false, fmt.Errorf("%w: %q escapa de %s (nomes válidos: %s)", ErrInvalidNamedSelection, selected, targetDir, strings.Join(validNames, ", "))
	}
	return selectedPath, selected, true, nil
}

// ValidateNamedSelection valida o conteúdo de um artefato como `example.md`
// contra os arquivos disponíveis em targetDir. Devolve ("", false, nil) quando
// o arquivo não seleciona nada (`none`, vazio ou apenas `why:`); devolve erro
// envolvendo ErrInvalidNamedSelection listando os nomes válidos caso o valor
// tente escapar do diretório ou não exista em targetDir.
func ValidateNamedSelection(targetDir, refContent string) (string, bool, error) {
	validNames, err := listRegularFilenames(targetDir)
	if err != nil {
		return "", false, err
	}

	selected, hasSelection := ParseNamedArtifact(refContent)
	if !hasSelection {
		return "", false, nil
	}

	// Rejeita imediatamente qualquer tentativa de path traversal ou caminho absoluto.
	if strings.Contains(selected, "..") || strings.Contains(selected, `\`) || strings.HasPrefix(selected, "/") || strings.Contains(selected, ":") {
		return "", false, fmt.Errorf("%w: %q não é um nome de arquivo válido; nomes válidos: %s",
			ErrInvalidNamedSelection, selected, strings.Join(validNames, ", "))
	}

	// Tolera o caminho relativo copiado da tabela ## Examples de TECH.md
	// (ex.: "references/bgp/examples/ebgp-peer.md" ou "examples/ebgp-peer.md").
	candidate := selected
	if idx := strings.LastIndex(candidate, "/examples/"); idx >= 0 && strings.HasPrefix(candidate, "references/") {
		candidate = candidate[idx+len("/examples/"):]
	} else if strings.HasPrefix(candidate, "examples/") {
		candidate = strings.TrimPrefix(candidate, "examples/")
	}

	if err := validateBareFilename(candidate); err != nil {
		return "", false, fmt.Errorf("%w: %q não é um nome de arquivo válido (%v); nomes válidos: %s",
			ErrInvalidNamedSelection, selected, err, strings.Join(validNames, ", "))
	}

	resolveExact := func(name string) (string, bool) {
		p, rErr := resolveContained(targetDir, name, targetDir)
		if rErr != nil {
			return "", false
		}
		info, sErr := os.Stat(p)
		if sErr != nil || info.IsDir() {
			return "", false
		}
		return name, true
	}

	if name, ok := resolveExact(candidate); ok {
		return name, true, nil
	}
	// Tolera omissão da extensão ".md" (ex.: "multihoming-traffic-engineering").
	if !strings.HasSuffix(strings.ToLower(candidate), ".md") {
		if name, ok := resolveExact(candidate + ".md"); ok {
			return name, true, nil
		}
	}

	return "", false, fmt.Errorf("%w: %q não existe em %s; nomes válidos: %s",
		ErrInvalidNamedSelection, selected, targetDir, strings.Join(validNames, ", "))
}

func listRegularFilenames(dir string) ([]string, error) {
	info, err := os.Stat(dir)
	if err != nil {
		return nil, fmt.Errorf("acessando diretório %s: %w", dir, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s não é um diretório", dir)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("lendo diretório %s: %w", dir, err)
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && !strings.HasSuffix(e.Name(), tmpSuffix) {
			names = append(names, e.Name())
		}
	}
	slices.Sort(names)
	return names, nil
}

func formatInputLabel(src Source, loc string, scope Scope) string {
	if src == SourceRetryOnly && scope.Kind == ScopeAllFiles {
		return fmt.Sprintf("%s: %s (reference line numbers — do NOT copy line numbers into output)", src, loc)
	}
	switch scope.Kind {
	case ScopeFullFile, ScopeAllFiles:
		return fmt.Sprintf("%s: %s", src, loc)
	default:
		return fmt.Sprintf("%s: %s (%s)", src, loc, scope.Raw)
	}
}

func formatResolvedSection(res ResolvedInput) string {
	return fmt.Sprintf("## %s\n\n%s", res.Label, strings.TrimRight(res.Content, "\n"))
}

func ensureTrailingSlash(p string) string {
	if strings.HasSuffix(p, "/") {
		return p
	}
	return p + "/"
}
