package agents

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"
)

var (
	// ErrStageAudit indica que os artefatos emitidos por um Stage LLM falharam
	// na auditoria mecânica do contrato.
	ErrStageAudit = errors.New("agents: falha na auditoria mecânica do stage")

	questionBlockSplitRE = regexp.MustCompile(`\n\s*\n`)

	expectedPlanHeadings = []string{
		"Files touched",
		"Daemons",
		"Blocks",
		"Security posture",
		"Performance posture",
		"Rollback",
		"Version notes",
	}

	planFRRSyntaxPatterns = []*regexp.Regexp{
		regexp.MustCompile(`(?m)^\s*router\s+(?:bgp|ospf|ospf6|isis|rip)\b`),
		regexp.MustCompile(`(?m)^\s*frr\s+defaults\b`),
		regexp.MustCompile(`(?m)^\s*ipv?6?\s+prefix-list\s+\S+\s+(?:seq\s+\d+\s+)?(?:permit|deny)\b`),
		regexp.MustCompile(`(?m)^\s*route-map\s+\S+\s+(?:permit|deny)\s+\d+`),
		regexp.MustCompile(`(?m)^\s*neighbor\s+\S+\s+remote-as\s+\S+`),
		regexp.MustCompile(`(?m)^\s*ip\s+ospf\s+area\s+\S+`),
		regexp.MustCompile(`(?m)^\s*exit-address-family\s*$`),
	}

	ipv4OrCIDRRE  = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}(?:/\d{1,2})?\b`)
	ipv6OrCIDRRE  = regexp.MustCompile(`\b[0-9a-fA-F:]*:[0-9a-fA-F:]+(?:/\d{1,3})?\b`)
	briefASNRE    = regexp.MustCompile(`(?:\b(?:(?i:local\s+as|peer\s+as|remote[- ]?as|asn)|AS)\s*[:=#]?\s*(\d{1,10})\b)`)
	briefKeyChRE  = regexp.MustCompile(`(?i)\bkey[- ]?chain\s*[:=]?\s*([A-Za-z0-9_.-]+)\b`)
	assumptionsRE = regexp.MustCompile(`(?im)^(?:#{1,3}\s*|\*\*)?assumptions:`)
	risksRE       = regexp.MustCompile(`(?im)^(?:#{1,3}\s*|\*\*)?risks:`)
	regressionRE  = regexp.MustCompile(`(?i)\bregress(?:ion|ão|ao)\b`)
	negatedRegRE  = regexp.MustCompile(`(?i)(?:\bno\b|\bnone\b|\bzero\b|\bwithout\b|\bnot\s+a\b|\bsem\b|\bnenhum[a]?\b|\bn[ãa]o\s+h[áa]\b)\s+(?:\w+\s+)?regress(?:ion|ão|ao)\b`)
)

var keyChainStopWords = map[string]bool{
	"name":           true,
	"none":           true,
	"authentication": true,
	"auth":           true,
	"enabled":        true,
	"required":       true,
	"missing":        true,
}

// AuditStageArtifacts executa a auditoria mecânica correspondente ao Stage LLM
// (01-intent, 03-plan, 04-render, 06-review). Devolve lista vazia quando passa.
func AuditStageArtifacts(agent *Agent, st Stage, tech string, run *RunStore, artifacts map[string]string) []string {
	switch st.Name {
	case StageIntent:
		return auditIntentStage(artifacts)
	case StagePlan:
		return auditPlanStage(agent, st, tech, run, artifacts)
	case StageRender:
		return auditRenderStage(artifacts)
	case StageReview:
		return auditReviewStage(run, artifacts)
	default:
		return nil
	}
}

func auditIntentStage(artifacts map[string]string) []string {
	var errs []string

	rawBrief := strings.TrimSpace(artifacts["brief.json"])
	if rawBrief == "" {
		return []string{"brief.json está vazio"}
	}

	var obj map[string]any
	if err := json.Unmarshal([]byte(rawBrief), &obj); err != nil {
		return []string{fmt.Sprintf("brief.json não é JSON válido: %v", err)}
	}
	if obj == nil {
		return []string{"brief.json deve ser um objeto JSON"}
	}

	if s, ok := obj["objective"].(string); !ok || strings.TrimSpace(s) == "" {
		errs = append(errs, "brief.json sem string não vazia em 'objective'")
	}

	labels := make(map[string]bool)
	devs, ok := obj["devices"].([]any)
	if !ok || len(devs) == 0 {
		errs = append(errs, "brief.json sem array não vazio em 'devices'")
	} else {
		for i, d := range devs {
			dm, ok := d.(map[string]any)
			if !ok {
				errs = append(errs, fmt.Sprintf("brief.json devices[%d] não é um objeto", i))
				continue
			}
			lbl, _ := dm["label"].(string)
			lbl = strings.TrimSpace(lbl)
			if lbl == "" {
				errs = append(errs, fmt.Sprintf("brief.json devices[%d] sem 'label' não vazio", i))
			} else {
				labels[lbl] = true
			}
		}
	}

	sessRaw, hasSess := obj["sessions"]
	if !hasSess {
		errs = append(errs, "brief.json sem campo 'sessions'")
	} else if sessList, ok := sessRaw.([]any); !ok {
		errs = append(errs, "brief.json campo 'sessions' deve ser um array")
	} else {
		for i, s := range sessList {
			sm, ok := s.(map[string]any)
			if !ok {
				errs = append(errs, fmt.Sprintf("brief.json sessions[%d] não é um objeto", i))
				continue
			}
			from, _ := sm["from"].(string)
			to, _ := sm["to"].(string)
			from = strings.TrimSpace(from)
			to = strings.TrimSpace(to)
			if from == "" || to == "" {
				errs = append(errs, fmt.Sprintf("brief.json sessions[%d] sem campos string 'from'/'to' preenchidos", i))
				continue
			}
			if !labels[from] {
				errs = append(errs, fmt.Sprintf("brief.json sessions[%d].from %q não existe em devices[].label", i, from))
			}
			if !labels[to] {
				errs = append(errs, fmt.Sprintf("brief.json sessions[%d].to %q não existe em devices[].label", i, to))
			}
		}
	}

	if _, ok := obj["known_facts"]; !ok {
		errs = append(errs, "brief.json sem campo 'known_facts'")
	}
	if _, ok := obj["assumptions"]; !ok {
		errs = append(errs, "brief.json sem campo 'assumptions'")
	}

	if _, err := ParseBrief([]byte(rawBrief)); err != nil {
		errs = append(errs, fmt.Sprintf("brief.json incompatível com o esquema esperado por 02-evidence: %v", err))
	}

	q := strings.TrimSpace(normalizeLF(artifacts["questions.md"]))
	if q != "" {
		blocks := splitQuestionBlocks(q)
		questionCount := 0
		for i, blk := range blocks {
			// Ignora cabeçalho Markdown isolado (ex.: "# Questions") se houver blocos reais de pergunta.
			if len(blocks) > 1 && isPureHeadingBlock(blk) {
				continue
			}
			questionCount++
			if !strings.Contains(strings.ToLower(blk), "why:") {
				errs = append(errs, fmt.Sprintf("questions.md bloco %d sem linha 'why:'", i+1))
			}
		}
		if questionCount == 0 {
			errs = append(errs, "questions.md não vazio mas sem perguntas com linha 'why:'")
		}
	}

	return errs
}

func splitQuestionBlocks(s string) []string {
	rawBlocks := questionBlockSplitRE.Split(strings.TrimSpace(s), -1)
	out := make([]string, 0, len(rawBlocks))
	for _, b := range rawBlocks {
		b = strings.TrimSpace(b)
		if b != "" {
			out = append(out, b)
		}
	}
	return out
}

func isPureHeadingBlock(block string) bool {
	if strings.Contains(block, "\n") || strings.Contains(block, "?") {
		return false
	}
	_, _, ok := parseATXHeading(strings.TrimLeft(block, " \t"))
	return ok
}

func auditPlanStage(agent *Agent, st Stage, tech string, run *RunStore, artifacts map[string]string) []string {
	var errs []string

	plan := normalizeLF(artifacts["plan.md"])
	if strings.TrimSpace(plan) == "" {
		return []string{"plan.md está vazio"}
	}

	// 1. Verificar os 7 headings ## exatos em inglês e na ordem.
	foundIdx := make(map[string]int, len(expectedPlanHeadings))
	inFence := false
	fenceChar := byte(0)
	fenceLen := 0
	for i, line := range strings.Split(plan, "\n") {
		trimmed := strings.TrimLeft(line, " \t")
		if isFenceToggle(trimmed, &inFence, &fenceChar, &fenceLen) {
			continue
		}
		if inFence {
			continue
		}
		if level, title, ok := parseATXHeading(trimmed); ok && level == 2 {
			if _, seen := foundIdx[title]; !seen {
				foundIdx[title] = i
			}
		}
	}

	lastLine := -1
	for _, heading := range expectedPlanHeadings {
		idx, ok := foundIdx[heading]
		if !ok {
			errs = append(errs, fmt.Sprintf("plan.md sem o heading exato em inglês '## %s'", heading))
			continue
		}
		if idx < lastLine {
			errs = append(errs, fmt.Sprintf("plan.md heading '## %s' fora de ordem", heading))
		}
		lastLine = idx
	}

	// 2. Verificar ausência de comandos de sintaxe FRR em plan.md.
	for _, re := range planFRRSyntaxPatterns {
		if m := re.FindString(plan); m != "" {
			errs = append(errs, fmt.Sprintf("plan.md contém comando de sintaxe FRR %q (o plano deve descrever blocos, não comandos)", strings.TrimSpace(m)))
		}
	}

	// 3. Verificar preservação de literais de identidade de brief.json.
	if run != nil {
		if rawBrief, err := run.ReadArtifact(StageIntent, "brief.json"); err == nil {
			if brief, pErr := ParseBrief(rawBrief); pErr == nil {
				lowerPlan := strings.ToLower(plan)
				for _, lit := range ExtractBriefIdentityLiterals(brief) {
					if !strings.Contains(lowerPlan, strings.ToLower(lit)) {
						errs = append(errs, fmt.Sprintf("plan.md omitiu o valor de identidade %q de brief.json (04-render não lê brief.json)", lit))
					}
				}
			}
		}
	}

	// 4. Validar example.md (não vazio, linha why: e seleção válida em examples/).
	ex := strings.TrimSpace(normalizeLF(artifacts["example.md"]))
	if ex == "" {
		errs = append(errs, "example.md está vazio")
	} else {
		if !strings.Contains(strings.ToLower(ex), "why:") {
			errs = append(errs, "example.md sem linha 'why:'")
		}
		if examplesDir, err := resolveStageExamplesDir(agent, st, tech); err == nil && examplesDir != "" {
			if _, _, vErr := ValidateNamedSelection(examplesDir, ex); vErr != nil {
				errs = append(errs, fmt.Sprintf("example.md inválido: %v", vErr))
			}
		}
	}

	return errs
}

func resolveStageExamplesDir(agent *Agent, st Stage, tech string) (string, error) {
	if agent == nil {
		return "", nil
	}
	for _, in := range st.Inputs {
		if in.Source == SourceTechPack && (in.Scope.Kind == ScopeTitlesOnly || in.Scope.Kind == ScopeNamedIn) {
			expanded, err := expandTechPlaceholder(in.Location, tech)
			if err != nil {
				return "", err
			}
			return resolveContained(st.Dir, expanded, agent.AgentsRoot)
		}
	}
	return "", nil
}

// ExtractBriefIdentityLiterals extrai valores literais de identidade de
// brief.json (endereços/CIDRs IPv4 e IPv6, ASNs, key-chains e interfaces de
// sessão) que precisam aparecer literalmente em plan.md porque 04-render não lê
// brief.json.
func ExtractBriefIdentityLiterals(brief Brief) []string {
	var out []string
	seen := make(map[string]bool)
	add := func(v string) {
		v = strings.TrimSpace(v)
		if v == "" {
			return
		}
		key := strings.ToLower(v)
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, v)
	}

	// Interfaces explicitamente declaradas em sessions[].
	for _, s := range brief.Sessions {
		if iface := strings.TrimSpace(s.Interface); iface != "" {
			add(iface)
		}
	}

	factsText := strings.Join(brief.KnownFacts, "\n")

	// Endereços e prefixos IPv4 válidos (ignora 0.0.0.0 nu porque OSPF aceita "area 0" ou "area 0.0.0.0").
	for _, tok := range ipv4OrCIDRRE.FindAllString(factsText, -1) {
		if tok == "0.0.0.0" {
			continue
		}
		if strings.Contains(tok, "/") {
			if _, err := netip.ParsePrefix(tok); err == nil {
				add(tok)
			}
		} else {
			if _, err := netip.ParseAddr(tok); err == nil {
				add(tok)
			}
		}
	}

	// Endereços e prefixos IPv6 válidos.
	for _, tok := range ipv6OrCIDRRE.FindAllString(factsText, -1) {
		if tok == "::" {
			continue
		}
		if strings.Contains(tok, "/") {
			if _, err := netip.ParsePrefix(tok); err == nil {
				add(tok)
			}
		} else if strings.Count(tok, ":") >= 2 {
			if _, err := netip.ParseAddr(tok); err == nil {
				add(tok)
			}
		}
	}

	// ASNs explícitos em known_facts.
	for _, m := range briefASNRE.FindAllStringSubmatch(factsText, -1) {
		add(m[1])
	}

	// Nomes explícitos de key-chain em known_facts.
	for _, m := range briefKeyChRE.FindAllStringSubmatch(factsText, -1) {
		if !keyChainStopWords[strings.ToLower(m[1])] {
			add(m[1])
		}
	}

	slices.Sort(out)
	return out
}

// HasSecurityRegression informa se plan.md declara uma regressão de doutrina
// em `## Security posture` (ou já inclui o banner `SECURITY WARNING`).
func HasSecurityRegression(planMD string) bool {
	section, err := ExtractMarkdownSections(planMD, []string{"Security posture"})
	if err != nil {
		section = normalizeLF(planMD)
	}
	if strings.Contains(strings.ToUpper(section), "SECURITY WARNING") {
		return true
	}
	for _, line := range strings.Split(section, "\n") {
		if !regressionRE.MatchString(line) {
			continue
		}
		if negatedRegRE.MatchString(line) {
			continue
		}
		return true
	}
	return false
}

func auditRenderStage(artifacts map[string]string) []string {
	var errs []string

	names := make([]string, 0, len(artifacts))
	for name := range artifacts {
		names = append(names, name)
	}
	slices.Sort(names)

	for _, name := range names {
		if !allowedRenderArtifacts[name] {
			errs = append(errs, fmt.Sprintf("artefato %q não permitido em 04-render (use apenas frr.conf, e opcionalmente daemons/vtysh.conf)", name))
		}
	}

	fc := normalizeLF(artifacts["frr.conf"])
	if strings.TrimSpace(fc) == "" {
		return append(errs, "frr.conf está vazio")
	}

	for i, rawLine := range strings.Split(fc, "\n") {
		lineNum := i + 1
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" || strings.HasPrefix(trimmed, "!") {
			continue
		}
		if trimmed == "frr version" || strings.HasPrefix(trimmed, "frr version ") {
			errs = append(errs, fmt.Sprintf("frr.conf linha %d contém diretiva proibida 'frr version'", lineNum))
		}
		if msg := checkLiteralSecretLine(trimmed, ""); msg != "" {
			errs = append(errs, fmt.Sprintf("frr.conf linha %d: %s", lineNum, msg))
		}
		if strings.Contains(trimmed, "!") {
			errs = append(errs, fmt.Sprintf("frr.conf linha %d contém comentário '!' inline após comando: %q", lineNum, trimmed))
		}
	}

	if d, ok := artifacts["daemons"]; ok {
		for _, f := range validateDaemonsFile(normalizeLF(d), nil) {
			if f.Line > 0 {
				errs = append(errs, fmt.Sprintf("daemons linha %d: %s", f.Line, f.Message))
			} else {
				errs = append(errs, fmt.Sprintf("daemons: %s", f.Message))
			}
		}
	}

	if v, ok := artifacts["vtysh.conf"]; ok {
		for _, f := range validateVtyshConf(normalizeLF(v)) {
			if f.Line > 0 {
				errs = append(errs, fmt.Sprintf("vtysh.conf linha %d: %s", f.Line, f.Message))
			} else {
				errs = append(errs, fmt.Sprintf("vtysh.conf: %s", f.Message))
			}
		}
	}

	return errs
}

func auditReviewStage(run *RunStore, artifacts map[string]string) []string {
	var errs []string

	rev := strings.TrimSpace(normalizeLF(artifacts["review.md"]))
	if rev == "" {
		return []string{"review.md está vazio"}
	}

	if !strings.Contains(rev, "frr-reload.py --test") {
		errs = append(errs, "review.md sem comando obrigatório 'frr-reload.py --test'")
	}
	if !strings.Contains(rev, "frr-reload.py --reload") {
		errs = append(errs, "review.md sem comando obrigatório 'frr-reload.py --reload'")
	}

	if run != nil {
		if rawBrief, err := run.ReadArtifact(StageIntent, "brief.json"); err == nil {
			if brief, pErr := ParseBrief(rawBrief); pErr == nil && len(brief.Assumptions) > 0 {
				if !assumptionsRE.MatchString(rev) {
					errs = append(errs, "review.md sem bloco 'ASSUMPTIONS:' apesar de brief.json carregar premissas")
				}
			}
		}

		needsRisks := false
		if rawEv, err := run.ReadArtifact(StageEvidence, "evidence.json"); err == nil {
			var ev EvidenceReport
			if json.Unmarshal(rawEv, &ev) == nil && ev.Degraded {
				needsRisks = true
			}
		}
		if rawRep, err := run.ReadArtifact(StageValidate, "report.json"); err == nil {
			var rep ValidationReport
			if json.Unmarshal(rawRep, &rep) == nil && rep.Degraded {
				needsRisks = true
			}
		}
		if needsRisks && !risksRE.MatchString(rev) {
			errs = append(errs, "review.md sem bloco 'RISKS:' para sinalizar a execução degradada de 02-evidence e/ou 05-validate")
		}
	}

	return errs
}
