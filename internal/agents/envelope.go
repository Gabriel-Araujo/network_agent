package agents

import (
	"errors"
	"fmt"
	"regexp"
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
// anexado à Layer 3 (system prompt) de todos os Stages `executor: llm`.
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
	b.WriteString("- For an empty file (for example `questions.md` when no questions remain), emit `<artifact path=\"questions.md\"></artifact>`.\n")
	if trimmed := strings.TrimSpace(extraNotes); trimmed != "" {
		b.WriteString(trimmed + "\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// ParseArtifactEnvelope extrai e valida estritamente os blocos
// `<artifact path="...">...</artifact>` retornados por um Stage LLM.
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
			return nil, fmt.Errorf("%w: artefato não declarado em ## Outputs: %q", ErrEnvelopeParse, path)
		}
		if _, dup := artifacts[path]; dup {
			return nil, fmt.Errorf("%w: artefato duplicado %q", ErrEnvelopeParse, path)
		}
		if !policy.AllowFences[path] && strings.TrimSpace(body) != "" && artifactFenceRE.MatchString(body) {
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

// FormatCorrectionPrompt monta a mensagem de correção enviada ao modelo quando
// uma tentativa falha no parsing do envelope ou na auditoria mecânica do Stage.
func FormatCorrectionPrompt(parseErr error, auditErrs []string, policy StageOutputPolicy) string {
	var b strings.Builder
	b.WriteString("Your previous response failed validation and was rejected. Fix ONLY the issues below and re-emit all output artifacts in `<artifact path=\"...\">...</artifact>` tags:\n\n")
	if parseErr != nil {
		b.WriteString("- Format error: " + parseErr.Error() + "\n")
	}
	for _, e := range auditErrs {
		b.WriteString("- Audit error: " + e + "\n")
	}
	if len(policy.Required) > 0 {
		b.WriteString("\nRequired artifacts: " + strings.Join(policy.Required, ", "))
	}
	if len(policy.Optional) > 0 {
		b.WriteString(" (optional: " + strings.Join(policy.Optional, ", ") + ")")
	}
	b.WriteString("\nDo NOT wrap non-Markdown artifacts (`brief.json`, `frr.conf`, `daemons`, `vtysh.conf`, `example.md`) in Markdown code fences (```).")
	return b.String()
}
