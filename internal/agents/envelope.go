package agents

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

var (
	// ErrEnvelopeParse indica falha ao extrair os artefatos declarados nas tags
	// <artifact path="...">...</artifact> da resposta de um Stage LLM.
	ErrEnvelopeParse = errors.New("agents: erro de formato no envelope de artefatos")

	artifactOpenTagRE = regexp.MustCompile(`<artifact\s+path="([^"]+)"\s*>`)
	artifactFenceRE   = regexp.MustCompile("(?m)^```[a-zA-Z0-9_-]*\\s*$")
)

const artifactCloseTag = "</artifact>"

// StageOutputPolicy descreve os artefatos obrigatórios, opcionais e regras de
// cerca Markdown derivados da tabela ## Outputs de um Stage.
type StageOutputPolicy struct {
	Required    []string
	Optional    []string
	Allowed     map[string]bool
	AllowFences map[string]bool
}

// ClassifyStageOutputs deriva a política de saída de um Stage a partir da sua
// tabela ## Outputs. Entradas cujo Format começa com "Only when", "Only if" ou
// contém "optional" são tratadas como opcionais (ex.: `daemons`, `vtysh.conf`).
func ClassifyStageOutputs(st Stage) StageOutputPolicy {
	policy := StageOutputPolicy{
		Allowed:     make(map[string]bool, len(st.Outputs)),
		AllowFences: make(map[string]bool, len(st.Outputs)),
	}
	for _, out := range st.Outputs {
		name := out.Location
		policy.Allowed[name] = true
		if allowsMarkdownFences(name) {
			policy.AllowFences[name] = true
		}
		if isOptionalOutput(out.Format) {
			policy.Optional = append(policy.Optional, name)
		} else {
			policy.Required = append(policy.Required, name)
		}
	}
	return policy
}

func isOptionalOutput(format string) bool {
	lower := strings.ToLower(strings.TrimSpace(format))
	return strings.HasPrefix(lower, "only when ") ||
		strings.HasPrefix(lower, "only if ") ||
		strings.Contains(lower, "optional")
}

func allowsMarkdownFences(filename string) bool {
	lower := strings.ToLower(strings.TrimSpace(filename))
	return strings.HasSuffix(lower, ".md") && lower != "example.md"
}

// FormatOutputContractBlock gera o bloco `## Output Format (Walker Contract)`
// anexado à Layer 3 (system prompt) dos Stages `executor: llm` (exceto o laço
// por dispositivo do 04-render, que usa FormatRenderDeviceOutputContract).
func FormatOutputContractBlock(policy StageOutputPolicy, extraNotes string) string {
	var b strings.Builder
	b.WriteString("## Output Format (Walker Contract)\n\n")
	b.WriteString("You have no file-writing tools. Return every output artifact wrapped in explicit `<artifact path=\"...\">` tags:\n\n")
	b.WriteString("<artifact path=\"FILENAME\">\nCONTENT\n</artifact>\n\n")
	b.WriteString("Rules:\n")
	b.WriteString("- Emit ONLY `<artifact path=\"...\">...</artifact>` blocks (no prose outside the tags).\n")
	if len(policy.Required) > 0 {
		b.WriteString("- Required artifacts: `" + strings.Join(policy.Required, "`, `") + "`.\n")
	}
	if len(policy.Optional) > 0 {
		b.WriteString("- Optional artifacts (emit ONLY when required by the plan): `" + strings.Join(policy.Optional, "`, `") + "`.\n")
	}
	b.WriteString("- Use exact bare filenames only (no directory prefixes).\n")
	b.WriteString("- For non-Markdown artifacts (`brief.json`, `frr.conf`, `daemons`, `vtysh.conf`, `example.md`), NEVER wrap the content in Markdown code fences (no ```json, no ```).\n")
	b.WriteString("- For Markdown artifacts (`plan.md`, `review.md`, `README.md`), emit the raw Markdown directly inside `<artifact>` without wrapping the entire file in an outer ```markdown code fence.\n")
	b.WriteString("- For an empty file (for example `questions.md` when no questions remain), emit `<artifact path=\"questions.md\"></artifact>`.\n")
	if trimmed := strings.TrimSpace(extraNotes); trimmed != "" {
		b.WriteString(trimmed + "\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// FormatRenderDeviceOutputContract gera o bloco fixo `## Output Format (Walker Contract)`
// para o Stage `04-render` no Mecanismo (A). O texto é 100% invariante entre
// todos os dispositivos de uma mesma passada (preservando o KV/prefix cache).
func FormatRenderDeviceOutputContract(extraNotes string) string {
	var b strings.Builder
	b.WriteString("## Output Format (Walker Contract)\n\n")
	b.WriteString("You have no file-writing tools. Return every output artifact wrapped in explicit `<artifact path=\"...\">` tags:\n\n")
	b.WriteString("<artifact path=\"FILENAME\">\nCONTENT\n</artifact>\n\n")
	b.WriteString("Rules:\n")
	b.WriteString("- Emit ONLY `<artifact path=\"...\">...</artifact>` blocks (no prose outside the tags).\n")
	b.WriteString("- Emit ONLY the exact bare filenames listed in the `## Target Device` section at the end of the user prompt (never emit directory prefixes, never emit other devices, never emit `README.md`, `plan.md`, or `review.md`).\n")
	b.WriteString("- Allowed bare filenames in this stage: `frr.conf` (always required), plus `daemons` and `vtysh.conf` ONLY when explicitly listed in `## Target Device`.\n")
	b.WriteString("- NEVER wrap the content of `frr.conf`, `daemons`, or `vtysh.conf` in Markdown code fences (no ```).")
	if trimmed := strings.TrimSpace(extraNotes); trimmed != "" {
		b.WriteString("\n" + trimmed)
	}
	return b.String()
}

// ParseArtifactEnvelope extrai e valida estritamente os blocos
// `<artifact path="...">...</artifact>` retornados por um Stage LLM com nomes
// nus (01-intent, 03-plan, 06-review).
func ParseArtifactEnvelope(raw string, policy StageOutputPolicy) (map[string]string, error) {
	norm := normalizeLF(raw)
	artifacts := make(map[string]string, len(policy.Required)+len(policy.Optional))

	pos := 0
	for {
		loc := artifactOpenTagRE.FindStringSubmatchIndex(norm[pos:])
		if loc == nil {
			break
		}

		path := strings.TrimSpace(norm[pos+loc[2] : pos+loc[3]])
		bodyStart := pos + loc[1]
		endRel := strings.Index(norm[bodyStart:], artifactCloseTag)
		if endRel < 0 {
			return nil, fmt.Errorf("%w: tag <artifact path=%q> não fechada (falta </artifact>)", ErrEnvelopeParse, path)
		}

		body := norm[bodyStart : bodyStart+endRel]
		// Remove exatamente uma quebra de linha inicial e final da formatação da tag.
		body = strings.TrimPrefix(body, "\n")
		body = strings.TrimSuffix(body, "\n")

		if err := validateBareFilename(path); err != nil {
			return nil, fmt.Errorf("%w: caminho de artefato inválido %q (%v)", ErrEnvelopeParse, path, err)
		}
		if !policy.Allowed[path] {
			allowedNames := sortedAllowedArtifacts(policy.Allowed)
			return nil, fmt.Errorf("%w: artefato não declarado em ## Outputs: %q (permitidos neste estágio: %s; remova o bloco <artifact path=%q>)", ErrEnvelopeParse, path, strings.Join(allowedNames, ", "), path)
		}
		if _, dup := artifacts[path]; dup {
			return nil, fmt.Errorf("%w: artefato duplicado %q", ErrEnvelopeParse, path)
		}
		if policy.AllowFences[path] {
			body = unwrapOuterMarkdownFence(body)
		} else if strings.TrimSpace(body) != "" && artifactFenceRE.MatchString(body) {
			return nil, fmt.Errorf("%w: artefato %q contém cercas Markdown (```); emita apenas o conteúdo cru dentro de <artifact>", ErrEnvelopeParse, path)
		}

		artifacts[path] = body
		pos = bodyStart + endRel + len(artifactCloseTag)
	}

	if len(artifacts) == 0 {
		return nil, fmt.Errorf("%w: nenhum bloco <artifact path=\"...\">...</artifact> encontrado na resposta", ErrEnvelopeParse)
	}

	var missing []string
	for _, req := range policy.Required {
		if _, ok := artifacts[req]; !ok {
			missing = append(missing, req)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("%w: artefato(s) obrigatório(s) ausente(s): %s", ErrEnvelopeParse, strings.Join(missing, ", "))
	}

	return artifacts, nil
}

// ParseDeviceArtifactEnvelope extrai e valida estritamente os blocos
// `<artifact path="...">...</artifact>` emitidos para um único dispositivo alvo
// no Stage `04-render` (Mecanismo A).
//
// Aplica a tolerância cirúrgica provada empiricamente: em multi-device
// (`target.Slug != ""`), se o modelo ecoar `<target.Slug>/<base>` (comparação
// exata com o próprio slug alvo), normaliza para `<base>` e retorna
// `normalizedOwnSlug = true`. Qualquer outro subdiretório, `README.md`, cerca
// Markdown, duplicata ou arquivo fora de `target.Files` falha com
// `ErrEnvelopeParse`.
func ParseDeviceArtifactEnvelope(raw string, target DeviceRenderTarget) (map[string]string, bool, error) {
	norm := normalizeLF(raw)
	expectedSet := make(map[string]bool, len(target.Files))
	for _, f := range target.Files {
		expectedSet[f] = true
	}

	artifacts := make(map[string]string, len(target.Files))
	normalizedOwnSlug := false

	pos := 0
	for {
		loc := artifactOpenTagRE.FindStringSubmatchIndex(norm[pos:])
		if loc == nil {
			break
		}

		rawPath := strings.TrimSpace(norm[pos+loc[2] : pos+loc[3]])
		bodyStart := pos + loc[1]
		endRel := strings.Index(norm[bodyStart:], artifactCloseTag)
		if endRel < 0 {
			return nil, normalizedOwnSlug, fmt.Errorf("%w: tag <artifact path=%q> não fechada (falta </artifact>)", ErrEnvelopeParse, rawPath)
		}

		body := norm[bodyStart : bodyStart+endRel]
		body = strings.TrimPrefix(body, "\n")
		body = strings.TrimSuffix(body, "\n")
		pos = bodyStart + endRel + len(artifactCloseTag)

		if rawPath == "" || strings.Contains(rawPath, `\`) || strings.Contains(rawPath, "..") {
			return nil, normalizedOwnSlug, fmt.Errorf("%w: caminho de artefato inválido %q (emita apenas nomes nus exigidos: %s)", ErrEnvelopeParse, rawPath, strings.Join(target.Files, ", "))
		}

		cleanPath := strings.TrimPrefix(rawPath, "./")
		base := cleanPath
		if strings.Contains(cleanPath, "/") {
			parts := strings.Split(cleanPath, "/")
			if len(parts) == 2 && target.Slug != "" && parts[0] == target.Slug && expectedSet[parts[1]] {
				base = parts[1]
				normalizedOwnSlug = true
			} else {
				return nil, normalizedOwnSlug, fmt.Errorf("%w: caminho com diretório inesperado %q (emita apenas nomes nus para este dispositivo alvo: %s)", ErrEnvelopeParse, rawPath, strings.Join(target.Files, ", "))
			}
		}

		if !expectedSet[base] {
			return nil, normalizedOwnSlug, fmt.Errorf("%w: artefato não permitido %q (esperados apenas: %s; remova <artifact path=%q>)", ErrEnvelopeParse, rawPath, strings.Join(target.Files, ", "), rawPath)
		}
		if _, dup := artifacts[base]; dup {
			return nil, normalizedOwnSlug, fmt.Errorf("%w: artefato duplicado %q", ErrEnvelopeParse, base)
		}
		if strings.TrimSpace(body) != "" && artifactFenceRE.MatchString(body) {
			return nil, normalizedOwnSlug, fmt.Errorf("%w: artefato %q contém cercas Markdown (```); emita apenas o conteúdo cru dentro de <artifact>", ErrEnvelopeParse, base)
		}

		artifacts[base] = body
	}

	if len(artifacts) == 0 {
		return nil, normalizedOwnSlug, fmt.Errorf("%w: nenhum bloco <artifact path=\"...\">...</artifact> encontrado na resposta", ErrEnvelopeParse)
	}

	var missing []string
	for _, req := range target.Files {
		if _, ok := artifacts[req]; !ok {
			missing = append(missing, req)
		}
	}
	if len(missing) > 0 {
		return nil, normalizedOwnSlug, fmt.Errorf("%w: artefato(s) obrigatório(s) ausente(s): %s", ErrEnvelopeParse, strings.Join(missing, ", "))
	}

	return artifacts, normalizedOwnSlug, nil
}

// unwrapOuterMarkdownFence remove uma cerca externa redundante (```markdown,
// ```md ou ``` genérica) quando o modelo envolve todo o conteúdo de um artefato
// Markdown dentro de uma única cerca.
func unwrapOuterMarkdownFence(body string) string {
	lines := strings.Split(body, "\n")
	start := 0
	for start < len(lines) && strings.TrimSpace(lines[start]) == "" {
		start++
	}
	end := len(lines) - 1
	for end > start && strings.TrimSpace(lines[end]) == "" {
		end--
	}
	if end <= start {
		return body
	}

	first := strings.TrimLeft(lines[start], " \t")
	if len(first) < 3 || (first[0] != '`' && first[0] != '~') {
		return body
	}
	ch := first[0]
	fenceLen := 0
	for fenceLen < len(first) && first[fenceLen] == ch {
		fenceLen++
	}
	if fenceLen < 3 {
		return body
	}
	info := strings.ToLower(strings.TrimSpace(first[fenceLen:]))
	if info != "" && info != "markdown" && info != "md" {
		return body
	}

	last := strings.TrimSpace(lines[end])
	if len(last) < fenceLen {
		return body
	}
	for i := 0; i < len(last); i++ {
		if last[i] != ch {
			return body
		}
	}

	// Para cerca genérica sem idioma (```), só remove se não houver fechamento
	// intermediário antes da última linha.
	if info == "" {
		for i := start + 1; i < end; i++ {
			t := strings.TrimSpace(lines[i])
			if len(t) >= fenceLen && strings.Trim(t, string(ch)) == "" {
				return body
			}
		}
	}

	return strings.Join(lines[start+1:end], "\n")
}

func sortedAllowedArtifacts(allowed map[string]bool) []string {
	names := make([]string, 0, len(allowed))
	for name := range allowed {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// FormatCorrectionPrompt monta a mensagem de correção enviada ao modelo quando
// uma tentativa falha no parsing do envelope ou na auditoria mecânica do Stage.
func FormatCorrectionPrompt(parseErr error, auditErrs []string, policy StageOutputPolicy) string {
	var b strings.Builder
	b.WriteString("Your previous response failed validation and was rejected. Fix ONLY the issues below and re-emit ONLY the output artifacts allowed for this stage in `<artifact path=\"...\">...</artifact>` tags:\n\n")
	if parseErr != nil {
		b.WriteString("- Format error: " + parseErr.Error() + "\n")
	}
	for _, e := range auditErrs {
		b.WriteString("- Audit error: " + e + "\n")
	}
	if len(policy.Required) > 0 {
		b.WriteString("\nRequired artifacts for this stage: " + strings.Join(policy.Required, ", "))
	}
	if len(policy.Optional) > 0 {
		b.WriteString(" (optional: " + strings.Join(policy.Optional, ", ") + ")")
	}
	b.WriteString("\nDo NOT emit any artifact outside this stage's allowed list (artifacts belonging to other stages will be rejected).")
	var nonMarkdown, markdown []string
	for _, name := range sortedAllowedArtifacts(policy.Allowed) {
		if policy.AllowFences[name] {
			markdown = append(markdown, "`"+name+"`")
		} else {
			nonMarkdown = append(nonMarkdown, "`"+name+"`")
		}
	}
	if len(nonMarkdown) > 0 {
		b.WriteString("\nDo NOT wrap " + strings.Join(nonMarkdown, ", ") + " in Markdown code fences (```).")
	}
	if len(markdown) > 0 {
		b.WriteString("\nDo NOT wrap " + strings.Join(markdown, ", ") + " in an outer ```markdown fence.")
	}
	return b.String()
}

// FormatRenderDeviceCorrectionPrompt monta a mensagem de correção enviada ao
// modelo quando uma tentativa por dispositivo do Stage `04-render` falha no
// envelope ou na auditoria mecânica.
func FormatRenderDeviceCorrectionPrompt(parseErr error, auditErrs []string, target DeviceRenderTarget) string {
	var b strings.Builder
	b.WriteString("Your previous response failed validation and was rejected. Fix ONLY the issues below and re-emit ONLY the exact bare artifacts required for this target device in `<artifact path=\"...\">...</artifact>` tags:\n\n")
	if parseErr != nil {
		b.WriteString("- Format error: " + parseErr.Error() + "\n")
	}
	for _, e := range auditErrs {
		b.WriteString("- Audit error: " + e + "\n")
	}
	b.WriteString("\nExact required bare filenames for this call: " + strings.Join(target.Files, ", "))
	b.WriteString("\nDo NOT emit directory prefixes, do NOT emit other devices, do NOT emit README.md, and do NOT wrap content in Markdown code fences (```).")
	return b.String()
}
