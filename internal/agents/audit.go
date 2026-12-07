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

	ipv4OrCIDRRE    = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}(?:/\d{1,2})?\b`)
	ipv6OrCIDRRE    = regexp.MustCompile(`\b[0-9a-fA-F:]*:[0-9a-fA-F:]+(?:/\d{1,3})?\b`)
	briefASNRE      = regexp.MustCompile(`(?:\b(?:(?i:local\s+as|peer\s+as|remote[- ]?as|asn)|AS)\s*[:=#]?\s*(\d{1,10})\b)`)
	briefKeyChRE    = regexp.MustCompile(`(?i)\bkey[- ]?chain\s*[:=]?\s*([A-Za-z0-9_.-]+)\b`)
	assumptionsRE   = regexp.MustCompile(`(?im)^\s*(?:(?:#{1,6}\s+(?:\d+[.)]\s*)?|[-*]\s+)?(?:\*{1,2}|_{1,2})?assumptions(?:\*{1,2}|_{1,2})?\s*:|#{1,6}\s+(?:\d+[.)]\s*)?(?:\*{1,2}|_{1,2})?assumptions(?:\*{1,2}|_{1,2})?\s*$)`)
	risksRE         = regexp.MustCompile(`(?im)^\s*(?:(?:#{1,6}\s+(?:\d+[.)]\s*)?|[-*]\s+)?(?:\*{1,2}|_{1,2})?risks(?:\*{1,2}|_{1,2})?\s*:|#{1,6}\s+(?:\d+[.)]\s*)?(?:\*{1,2}|_{1,2})?risks(?:\*{1,2}|_{1,2})?\s*$)`)
	regressionRE    = regexp.MustCompile(`(?i)\bregress(?:ions?|ões|oes|ão|ao)\b`)
	negatedRegRE    = regexp.MustCompile(`(?i)(?:(?:\bno\b|\bnone\b|\bzero\b|\bwithout\b|\bnot\s+a\b|\bsem\b|\bnenhum[a]?\b|\bn[ãa]o\s+h[áa]|\bn[ãa]o\s+existem?\b|\bn[ãa]o\s+introduz\b)\s+(?:[\p{L}\d_-]+\s+){0,2}regress(?:ions?|ões|oes|ão|ao)\b|\bregress(?:ions?|ões|oes|ão|ao)\b[^\n]{0,24}(?::|—|\s-\s)\s*\*{0,2}\s*(?:none\b|no\b|n/a\b|nenhum[a]?\b|n[ãa]o\s+h[áa](?:$|[^\p{L}\d_])|zero\b|0\b))`)
	bulletPathRE    = regexp.MustCompile("^\\s*[-*]\\s+`([^`]+)`")
	reviewFileRefRE = regexp.MustCompile(`(?i)\breview\.md\b`)
)

// DeviceRenderTarget descreve um roteador FRR gerenciado e os nomes nus dos
// artefatos que o Stage 04-render deve emitir para ele.
type DeviceRenderTarget struct {
	Slug  string   // "" em single-device; slug canônico [a-z0-9-]+ em multi-device
	Files []string // nomes nus ordenados: ["frr.conf"], ["frr.conf", "daemons"], ...
}

// PlanRenderSpec representa o conjunto determinístico de dispositivos e
// artefatos extraído da seção `## Files touched` de `03-plan/plan.md`.
type PlanRenderSpec struct {
	IsMulti bool
	Targets []DeviceRenderTarget // na ordem de aparição em ## Files touched
}

// ExpectedPaths devolve todos os caminhos relativos de 04-render/ na ordem
// canônica (ordem dos dispositivos em ## Files touched; frr.conf -> daemons -> vtysh.conf).
func (s PlanRenderSpec) ExpectedPaths() []string {
	var out []string
	for _, t := range s.Targets {
		for _, f := range t.Files {
			if s.IsMulti && t.Slug != "" {
				out = append(out, t.Slug+"/"+f)
			} else {
				out = append(out, f)
			}
		}
	}
	return out
}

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
	managedCount := 0
	managedSlugs := make(map[string]string) // slug -> label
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

			rawManaged, hasManaged := dm["managed"]
			managed, isBool := rawManaged.(bool)
			if !hasManaged || !isBool {
				errs = append(errs, fmt.Sprintf("brief.json devices[%d] (%q) deve conter campo booleano explícito 'managed' (true para roteador FRR gerenciado, false para peer externo)", i, lbl))
				continue
			}

			platform, _ := dm["platform"].(string)
			platform = strings.TrimSpace(platform)
			daemonsList := extractRawDaemons(dm["daemons"])

			if managed {
				managedCount++
				if !strings.EqualFold(platform, "frr") {
					errs = append(errs, fmt.Sprintf("brief.json devices[%d] (%q) com managed=true deve ter platform=\"FRR\" (encontrado %q)", i, lbl, platform))
				}
				if len(daemonsList) == 0 {
					errs = append(errs, fmt.Sprintf("brief.json devices[%d] (%q) com managed=true deve ter array 'daemons' não vazio", i, lbl))
				}
				if lbl != "" {
					slug, sErr := CanonicalDeviceSlug(lbl)
					if sErr != nil {
						errs = append(errs, fmt.Sprintf("brief.json devices[%d] (%q) não gera slug canônico válido: %v", i, lbl, sErr))
					} else if prevLbl, dup := managedSlugs[slug]; dup {
						errs = append(errs, fmt.Sprintf("brief.json colisão de slug %q entre dispositivos gerenciados %q e %q", slug, prevLbl, lbl))
					} else {
						managedSlugs[slug] = lbl
					}
				}
			} else {
				if len(daemonsList) > 0 {
					errs = append(errs, fmt.Sprintf("brief.json devices[%d] (%q) com managed=false (peer externo) deve ter daemons=[] (encontrado %v)", i, lbl, daemonsList))
				}
			}
		}
		if managedCount == 0 {
			errs = append(errs, "brief.json deve declarar pelo menos 1 dispositivo com managed=true")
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

	brief, briefErr := ParseBrief([]byte(rawBrief))
	if briefErr != nil {
		errs = append(errs, fmt.Sprintf("brief.json incompatível com o esquema esperado por 02-evidence: %v", briefErr))
	}

	q := strings.TrimSpace(normalizeLF(artifacts["questions.md"]))
	if q != "" {
		blocks := splitQuestionBlocks(q)
		questionCount := 0
		hasRouterID := briefErr == nil && briefHasRouterID(brief)
		hasLocalAS := briefErr == nil && briefHasLocalAS(brief)
		hasHostname := briefErr == nil && briefHasHostname(brief)

		for i, blk := range blocks {
			// Ignora cabeçalho Markdown isolado (ex.: "# Questions") se houver blocos reais de pergunta.
			if len(blocks) > 1 && isPureHeadingBlock(blk) {
				continue
			}
			questionCount++
			if !strings.Contains(strings.ToLower(blk), "why:") {
				errs = append(errs, fmt.Sprintf("questions.md bloco %d sem linha 'why:'", i+1))
			}

			stem := extractQuestionStem(blk)
			if stem == "" {
				continue
			}
			if forbiddenFRRVersionQRE.MatchString(stem) {
				errs = append(errs, fmt.Sprintf("questions.md bloco %d pergunta sobre versão do FRR (item Never Ask — remova esta pergunta)", i+1))
			}
			if forbiddenAuthQRE.MatchString(stem) {
				errs = append(errs, fmt.Sprintf("questions.md bloco %d pergunta sobre autenticação/senha/key-chain (item Warn, Never Ask — remova esta pergunta)", i+1))
			}
			if forbiddenMaxPrefixQRE.MatchString(stem) {
				errs = append(errs, fmt.Sprintf("questions.md bloco %d pergunta sobre maximum-prefix (item Warn, Never Ask — remova esta pergunta)", i+1))
			}
			if hasRouterID && asksRouterIDRE.MatchString(stem) {
				errs = append(errs, fmt.Sprintf("questions.md bloco %d pergunta sobre router-id, que já está em known_facts — remova esta pergunta redundante", i+1))
			}
			if hasLocalAS && asksLocalASRE.MatchString(stem) && !mentionsPeerRE.MatchString(stem) {
				errs = append(errs, fmt.Sprintf("questions.md bloco %d pergunta sobre Local AS, que já está em known_facts — remova esta pergunta redundante", i+1))
			}
			if hasHostname && asksHostnameRE.MatchString(stem) {
				errs = append(errs, fmt.Sprintf("questions.md bloco %d pergunta sobre hostname, que já está em known_facts — remova esta pergunta redundante", i+1))
			}
		}
		if questionCount == 0 {
			errs = append(errs, "questions.md não vazio mas sem perguntas com linha 'why:'")
		}
	}

	return errs
}

var (
	forbiddenFRRVersionQRE = regexp.MustCompile(`(?i)\b(?:frr\s+version|vers[ãa]o\s+(?:do\s+)?frr)\b`)
	forbiddenAuthQRE       = regexp.MustCompile(`(?i)\b(?:passwords?|senhas?|autentica[çc][ãa]o|authentication|key[- ]?chains?|tcp-ao|md5)\b`)
	forbiddenMaxPrefixQRE  = regexp.MustCompile(`(?i)\b(?:maximum[- ]?prefix|max[- ]?prefix|limite\s+m[áa]ximo\s+de\s+prefixos)\b`)
	asksRouterIDRE         = regexp.MustCompile(`(?i)\brouter[- ]?id\b`)
	asksLocalASRE          = regexp.MustCompile(`(?i)\b(?:local\s+as|as\s+local|asn\s+local|as\s+(?:number\s+)?(?:of|do)\s+(?:this\s+|the\s+|este\s+|o\s+)?(?:router|roteador))\b`)
	asksHostnameRE         = regexp.MustCompile(`(?i)\bhostname\b`)
	mentionsPeerRE         = regexp.MustCompile(`(?i)\b(?:peer|vizinho|remoto|remote|upstream|neighbor)\b`)
	knownRouterIDFactRE    = regexp.MustCompile(`(?i)\brouter[-_ ]?id\b`)
	knownLocalASFactRE     = regexp.MustCompile(`(?i)\b(?:local[-_ ]?as|as[-_ ]?local|asn[-_ ]?local)\s*[:=]\s*\d+\b`)
	knownHostnameFactRE    = regexp.MustCompile(`(?i)\bhostname\s*[:=]\s*([^\s,;]+)`)
)

func extractQuestionStem(block string) string {
	var lines []string
	for _, line := range strings.Split(normalizeLF(block), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(strings.ToLower(trimmed), "why:") {
			break
		}
		if trimmed != "" {
			lines = append(lines, trimmed)
		}
	}
	return strings.Join(lines, " ")
}

func briefHasRouterID(b Brief) bool {
	for _, fact := range b.KnownFacts {
		if knownRouterIDFactRE.MatchString(fact) && ipv4OrCIDRRE.MatchString(fact) {
			return true
		}
	}
	return false
}

func briefHasLocalAS(b Brief) bool {
	for _, fact := range b.KnownFacts {
		if knownLocalASFactRE.MatchString(fact) {
			return true
		}
	}
	return false
}

func briefHasHostname(b Brief) bool {
	for _, fact := range b.KnownFacts {
		m := knownHostnameFactRE.FindStringSubmatch(fact)
		if len(m) < 2 {
			continue
		}
		val := strings.ToLower(strings.Trim(m[1], `"'`))
		if val != "" && val != "unknown" && val != "missing" && val != "none" && val != "tbd" && val != "n/a" {
			return true
		}
	}
	return false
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

var leadingHeadingNumRE = regexp.MustCompile(`^\d+(?:\.\d+)*[\.\)\-:]?\s+`)

func normalizePlanHeadingHint(title string) string {
	s := strings.TrimSpace(title)
	s = strings.Trim(s, "*_` ")
	s = leadingHeadingNumRE.ReplaceAllString(s, "")
	s = strings.Trim(s, "*_` :")
	return strings.TrimSpace(s)
}

func extractRawDaemons(v any) []string {
	list, ok := v.([]any)
	if !ok {
		return nil
	}
	var out []string
	for _, item := range list {
		if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
			out = append(out, strings.TrimSpace(s))
		}
	}
	return out
}

// ParsePlanRenderTargets analisa a seção `## Files touched` de `03-plan/plan.md`
// e devolve os dispositivos e artefatos FRR a renderizar no Stage `04-render`,
// preservando a ordem de primeira aparição dos dispositivos e ordenando os
// arquivos de cada dispositivo como frr.conf -> daemons -> vtysh.conf.
func ParsePlanRenderTargets(planMD string) (PlanRenderSpec, error) {
	sec, err := ExtractMarkdownSections(planMD, []string{"Files touched"})
	if err != nil {
		return PlanRenderSpec{}, fmt.Errorf("plan.md sem seção '## Files touched': %w", err)
	}

	var paths []string
	seen := make(map[string]bool)
	inFence := false
	fenceChar := byte(0)
	fenceLen := 0

	for _, line := range strings.Split(normalizeLF(sec), "\n") {
		trimmed := strings.TrimLeft(line, " \t")
		if isFenceToggle(trimmed, &inFence, &fenceChar, &fenceLen) {
			continue
		}
		if inFence {
			continue
		}
		m := bulletPathRE.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		p := strings.TrimSpace(m[1])
		if p == "" {
			continue
		}
		if seen[p] {
			return PlanRenderSpec{}, fmt.Errorf("## Files touched contém caminho duplicado %q", p)
		}
		seen[p] = true
		paths = append(paths, p)
	}

	if len(paths) == 0 {
		return PlanRenderSpec{}, fmt.Errorf("## Files touched deve listar ao menos 1 arquivo FRR no formato `- `<path>` — <motivo>`")
	}

	hasRoot := false
	hasMulti := false
	var deviceOrder []string
	deviceFiles := make(map[string][]string)

	for _, p := range paths {
		if strings.EqualFold(p, "README.md") || strings.HasSuffix(strings.ToLower(p), "/readme.md") {
			return PlanRenderSpec{}, fmt.Errorf("## Files touched não deve listar %q (README.md é gerado no Stage 06-review)", p)
		}
		devDir, base, sErr := splitArtifactPath(p)
		if sErr != nil {
			return PlanRenderSpec{}, fmt.Errorf("## Files touched contém caminho inválido %q: %v", p, sErr)
		}
		if !allowedRenderArtifacts[base] {
			return PlanRenderSpec{}, fmt.Errorf("## Files touched contém arquivo não permitido para 04-render: %q (permitidos apenas frr.conf, daemons, vtysh.conf)", p)
		}
		if devDir == "" {
			hasRoot = true
		} else {
			hasMulti = true
		}
		if _, exists := deviceFiles[devDir]; !exists {
			deviceOrder = append(deviceOrder, devDir)
		}
		deviceFiles[devDir] = append(deviceFiles[devDir], base)
	}

	if hasRoot && hasMulti {
		return PlanRenderSpec{}, fmt.Errorf("## Files touched mistura arquivos na raiz com subdiretórios `<slug>/` (use apenas um layout)")
	}

	spec := PlanRenderSpec{
		IsMulti: hasMulti,
		Targets: make([]DeviceRenderTarget, 0, len(deviceOrder)),
	}
	for _, slug := range deviceOrder {
		files := canonicalizeDeviceFiles(deviceFiles[slug])
		if !slices.Contains(files, "frr.conf") {
			if hasMulti {
				return PlanRenderSpec{}, fmt.Errorf("## Files touched lista arquivos para %q sem o obrigatório `%s/frr.conf`", slug, slug)
			}
			return PlanRenderSpec{}, fmt.Errorf("## Files touched deve incluir o arquivo obrigatório `frr.conf`")
		}
		spec.Targets = append(spec.Targets, DeviceRenderTarget{
			Slug:  slug,
			Files: files,
		})
	}
	return spec, nil
}

func canonicalizeDeviceFiles(files []string) []string {
	order := map[string]int{
		"frr.conf":   0,
		"daemons":    1,
		"vtysh.conf": 2,
	}
	out := slices.Clone(files)
	slices.SortFunc(out, func(a, b string) int {
		oa, oka := order[a]
		ob, okb := order[b]
		if oka && okb && oa != ob {
			return oa - ob
		}
		return strings.Compare(a, b)
	})
	return out
}

// validatePlanBlocksMulti valida que, em modo multi-device, a seção `## Blocks`
// de plan.md contém exatamente um subheading `### <slug>/frr.conf` para cada
// dispositivo listado em spec.Targets (sem faltantes, duplicados ou slugs extras).
func validatePlanBlocksMulti(planMD string, spec PlanRenderSpec) []string {
	if !spec.IsMulti {
		return nil
	}
	sec, err := ExtractMarkdownSections(planMD, []string{"Blocks"})
	if err != nil {
		return []string{"plan.md sem seção '## Blocks'"}
	}

	expected := make(map[string]bool, len(spec.Targets))
	for _, t := range spec.Targets {
		expected[t.Slug] = true
	}

	seen := make(map[string]int, len(spec.Targets))
	var errs []string

	inFence := false
	fenceChar := byte(0)
	fenceLen := 0
	for _, line := range strings.Split(normalizeLF(sec), "\n") {
		trimmed := strings.TrimLeft(line, " \t")
		if isFenceToggle(trimmed, &inFence, &fenceChar, &fenceLen) {
			continue
		}
		if inFence {
			continue
		}
		level, title, ok := parseATXHeading(trimmed)
		if !ok || level != 3 {
			continue
		}
		if slug, ok := extractBlockHeaderSlug(title); ok {
			if !expected[slug] {
				errs = append(errs, fmt.Sprintf("## Blocks contém subheading '### %s' cujo slug %q não consta em ## Files touched", strings.TrimSpace(title), slug))
				continue
			}
			seen[slug]++
			if seen[slug] > 1 {
				errs = append(errs, fmt.Sprintf("## Blocks contém subheading duplicado '### %s/frr.conf'", slug))
			}
		}
	}

	for _, t := range spec.Targets {
		if seen[t.Slug] == 0 {
			errs = append(errs, fmt.Sprintf("## Blocks sem o subheading obrigatório '### %s/frr.conf'", t.Slug))
		}
	}
	return errs
}

func extractBlockHeaderSlug(title string) (string, bool) {
	fields := strings.Fields(strings.TrimSpace(title))
	if len(fields) == 0 {
		return "", false
	}
	first := strings.Trim(fields[0], "`")
	if !strings.HasSuffix(strings.ToLower(first), "/frr.conf") {
		return "", false
	}
	slug := first[:len(first)-len("/frr.conf")]
	if slug == "" || strings.Contains(slug, "/") {
		return "", false
	}
	return slug, true
}

// ValidatePlanStructureForRender executa a pré-validação estrutural interna de
// `03-plan/plan.md` antes de iniciar `04-render` (honrando edições manuais do
// humano no Checkpoint sem exigir correspondência rígida com `brief.json`).
func ValidatePlanStructureForRender(planMD string) (PlanRenderSpec, error) {
	spec, err := ParsePlanRenderTargets(planMD)
	if err != nil {
		return PlanRenderSpec{}, err
	}
	if blockErrs := validatePlanBlocksMulti(planMD, spec); len(blockErrs) > 0 {
		return PlanRenderSpec{}, fmt.Errorf("%s", strings.Join(blockErrs, "; "))
	}
	return spec, nil
}

func auditPlanStage(agent *Agent, st Stage, tech string, run *RunStore, artifacts map[string]string) []string {
	var errs []string

	plan := normalizeLF(artifacts["plan.md"])
	if strings.TrimSpace(plan) == "" {
		return []string{"plan.md está vazio"}
	}

	// 1. Verificar os 7 headings ## exatos em inglês e na ordem.
	foundIdx := make(map[string]int, len(expectedPlanHeadings))
	nearMatch := make(map[string]string, len(expectedPlanHeadings))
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
		if level, title, ok := parseATXHeading(trimmed); ok {
			normTitle := normalizePlanHeadingHint(title)
			if level == 2 {
				if strings.EqualFold(strings.TrimSpace(title), "Canonical shape") {
					errs = append(errs, "plan.md não deve incluir '## Canonical shape' (o exemplo canônico pertence ao artefato separado example.md)")
					continue
				}
				if _, seen := foundIdx[title]; !seen {
					foundIdx[title] = i
				}
			}
			for _, exp := range expectedPlanHeadings {
				if strings.EqualFold(normTitle, exp) && (level != 2 || title != exp) {
					if _, exists := nearMatch[exp]; !exists {
						nearMatch[exp] = strings.TrimSpace(trimmed)
					}
				}
			}
		}
	}

	lastLine := -1
	missingCount := 0
	for _, heading := range expectedPlanHeadings {
		idx, ok := foundIdx[heading]
		if !ok {
			missingCount++
			if got, hasNear := nearMatch[heading]; hasNear {
				errs = append(errs, fmt.Sprintf("plan.md sem o heading exato em inglês '## %s' (encontrado %q — use exatamente nível 2 sem numeração ou negrito)", heading, got))
			} else {
				errs = append(errs, fmt.Sprintf("plan.md sem o heading exato em inglês '## %s'", heading))
			}
			continue
		}
		if idx < lastLine {
			errs = append(errs, fmt.Sprintf("plan.md heading '## %s' fora de ordem", heading))
		}
		lastLine = idx
	}
	if missingCount == len(expectedPlanHeadings) {
		errs = append(errs, "plan.md deve conter exatamente os 7 headings nível 2 em inglês (## Files touched, ## Daemons, ## Blocks, ## Security posture, ## Performance posture, ## Rollback, ## Version notes) sem tradução e sem cercas ```markdown ao redor do arquivo")
	}

	// 2. Parsear ## Files touched e validar ## Blocks em multi-device.
	var planSpec PlanRenderSpec
	var planSpecOK bool
	if _, hasFiles := foundIdx["Files touched"]; hasFiles {
		spec, pErr := ParsePlanRenderTargets(plan)
		if pErr != nil {
			errs = append(errs, fmt.Sprintf("plan.md: %v", pErr))
		} else {
			planSpec = spec
			planSpecOK = true
			if _, hasBlocks := foundIdx["Blocks"]; hasBlocks && spec.IsMulti {
				errs = append(errs, validatePlanBlocksMulti(plan, spec)...)
			}
		}
	}

	// 3. Verificar ausência de comandos de sintaxe FRR em plan.md.
	for _, re := range planFRRSyntaxPatterns {
		if m := re.FindString(plan); m != "" {
			errs = append(errs, fmt.Sprintf("plan.md contém comando de sintaxe FRR %q (o plano deve descrever blocos, não comandos)", strings.TrimSpace(m)))
		}
	}

	// 4. Cruzamento 1-para-1 com dispositivos managed=true e preservação de literais de brief.json.
	if run != nil {
		if rawBrief, err := run.ReadArtifact(StageIntent, "brief.json"); err == nil {
			if brief, pErr := ParseBrief(rawBrief); pErr == nil {
				lowerPlan := strings.ToLower(plan)
				for _, lit := range ExtractBriefIdentityLiterals(brief) {
					if !planContainsIdentityLiteral(lowerPlan, lit) {
						errs = append(errs, fmt.Sprintf("plan.md omitiu o valor de identidade %q de brief.json (04-render não lê brief.json)", lit))
					}
				}
				if planSpecOK {
					errs = append(errs, crossCheckPlanTargetsWithBrief(planSpec, brief)...)
				}
			}
		}
	}

	// 5. Validar example.md (não vazio, linha why: e seleção válida em examples/).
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

func crossCheckPlanTargetsWithBrief(spec PlanRenderSpec, brief Brief) []string {
	var managedSlugs []string
	managedSet := make(map[string]string) // slug -> label
	unmanagedSet := make(map[string]string)
	for _, d := range brief.Devices {
		slug, err := CanonicalDeviceSlug(d.Label)
		if d.Managed {
			if err == nil {
				managedSlugs = append(managedSlugs, slug)
				managedSet[slug] = d.Label
			}
		} else if err == nil {
			unmanagedSet[slug] = d.Label
		}
	}
	if len(managedSlugs) == 0 {
		return nil
	}

	var errs []string
	if len(managedSlugs) == 1 {
		if spec.IsMulti {
			errs = append(errs, fmt.Sprintf("brief.json tem apenas 1 dispositivo gerenciado (%q): ## Files touched deve usar layout plano na raiz (`frr.conf`), sem subdiretório `<slug>/`", managedSet[managedSlugs[0]]))
		}
		return errs
	}

	// Multi-device: len(managed) >= 2.
	if !spec.IsMulti {
		errs = append(errs, fmt.Sprintf("brief.json tem %d dispositivos gerenciados (%s): ## Files touched deve usar layout multi-device `<slug>/frr.conf`", len(managedSlugs), strings.Join(managedSlugs, ", ")))
		return errs
	}

	plannedSet := make(map[string]bool, len(spec.Targets))
	for _, t := range spec.Targets {
		plannedSet[t.Slug] = true
		if peerLabel, isUnmanaged := unmanagedSet[t.Slug]; isUnmanaged {
			errs = append(errs, fmt.Sprintf("## Files touched inclui peer externo não gerenciado %q (%q, managed=false); remova-o", t.Slug, peerLabel))
		} else if _, ok := managedSet[t.Slug]; !ok {
			errs = append(errs, fmt.Sprintf("## Files touched inclui dispositivo %q ausente dos dispositivos gerenciados de brief.json (esperados: %s)", t.Slug, strings.Join(managedSlugs, ", ")))
		}
	}
	for _, slug := range managedSlugs {
		if !plannedSet[slug] {
			errs = append(errs, fmt.Sprintf("## Files touched omitiu dispositivo gerenciado %q (slug esperado: `%s/frr.conf`)", managedSet[slug], slug))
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

var (
	linuxIfaceNameRE      = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.:-]{0,31}$`)
	nonInterfaceStopWords = map[string]bool{
		"none":     true,
		"n/a":      true,
		"unknown":  true,
		"tbd":      true,
		"auto":     true,
		"default":  true,
		"loopback": true,
		"physical": true,
		"ethernet": true,
		"any":      true,
		"direct":   true,
		"multihop": true,
	}
)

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

	unmanaged := make(map[string]bool)
	for _, d := range brief.Devices {
		if !d.Managed {
			unmanaged[strings.ToLower(strings.TrimSpace(d.Label))] = true
		}
	}

	// Interfaces explicitamente declaradas em sessions[] de dispositivos gerenciados.
	// Ignora peers externos não gerenciados e prosa/CIDRs malformados (ex.: "Loopback 198.51.100.1/32").
	for _, s := range brief.Sessions {
		if unmanaged[strings.ToLower(strings.TrimSpace(s.From))] {
			continue
		}
		iface := strings.TrimSpace(s.Interface)
		if iface == "" {
			continue
		}
		if linuxIfaceNameRE.MatchString(iface) && !nonInterfaceStopWords[strings.ToLower(iface)] {
			add(iface)
			continue
		}
		// Se o modelo colocou prosa contendo um endereço IP em sessions[].interface,
		// exige apenas o endereço IP válido (nunca a frase literal inteira).
		for _, tok := range ipv4OrCIDRRE.FindAllString(iface, -1) {
			if tok == "0.0.0.0" {
				continue
			}
			if p, err := netip.ParsePrefix(tok); err == nil {
				add(p.Addr().String())
			} else if a, err := netip.ParseAddr(tok); err == nil {
				add(a.String())
			}
		}
		for _, tok := range ipv6OrCIDRRE.FindAllString(iface, -1) {
			if tok == "::" {
				continue
			}
			if p, err := netip.ParsePrefix(tok); err == nil {
				add(p.Addr().String())
			} else if strings.Count(tok, ":") >= 2 {
				if a, err := netip.ParseAddr(tok); err == nil {
					add(a.String())
				}
			}
		}
	}

	combinedFacts := make([]string, 0, len(brief.KnownFacts)+len(brief.Assumptions))
	combinedFacts = append(combinedFacts, brief.KnownFacts...)
	combinedFacts = append(combinedFacts, brief.Assumptions...)
	factsText := strings.Join(combinedFacts, "\n")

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

func planContainsIdentityLiteral(lowerPlan, lit string) bool {
	if strings.Contains(lowerPlan, strings.ToLower(lit)) {
		return true
	}
	// Para prefixos de host (/32 IPv4 ou /128 IPv6) ou endereços de interface com
	// máscara (ex.: 198.51.100.1/30 onde o endereço não é o endereço de rede .0),
	// aceita também o IP nu (ex.: 10.1.1.1 ou 198.51.100.1), preservando a
	// exigência estrita de CIDR completo para prefixos de rede como 203.0.113.0/24.
	if strings.Contains(lit, "/") {
		if pfx, err := netip.ParsePrefix(lit); err == nil {
			hostBits := 32
			if pfx.Addr().Is6() {
				hostBits = 128
			}
			if pfx.Bits() == hostBits || pfx.Addr() != pfx.Masked().Addr() {
				return strings.Contains(lowerPlan, strings.ToLower(pfx.Addr().String()))
			}
		}
	}
	return false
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
		if isPureRegressionLabelLine(line) {
			continue
		}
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

func isPureRegressionLabelLine(line string) bool {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return true
	}
	// Ignora cabeçalhos/rótulos isolados como "### Security Regression" ou "**Security Regression:**".
	cleaned := strings.TrimLeft(trimmed, "#*-• \t")
	cleaned = strings.Trim(cleaned, "*_` \t")
	cleaned = strings.TrimSuffix(cleaned, ":")
	cleaned = strings.TrimSpace(strings.ToLower(cleaned))
	switch cleaned {
	case "security regression", "security regressions", "regressão de segurança", "regressao de seguranca", "regressões de segurança", "regressoes de seguranca", "regression", "regressions", "regressão", "regressao", "regressões", "regressoes":
		return true
	default:
		return false
	}
}

var retryLinePrefixRE = regexp.MustCompile(`^\s*\d+\s*\|\s*`)

// auditRenderSpec audita todos os artefatos emitidos em passada única pelo
// Stage 04-render, exigindo correspondência exata 1-para-1 com
// spec.ExpectedPaths().
func auditRenderSpec(spec PlanRenderSpec, artifacts map[string]string) []string {
	var errs []string

	expectedList := spec.ExpectedPaths()
	expected := make(map[string]bool, len(expectedList))
	for _, p := range expectedList {
		expected[p] = true
		if _, ok := artifacts[p]; !ok {
			errs = append(errs, fmt.Sprintf("artefato obrigatório %q ausente em 04-render", p))
		}
	}

	names := make([]string, 0, len(artifacts))
	for name := range artifacts {
		names = append(names, name)
	}
	slices.Sort(names)

	for _, name := range names {
		if !expected[name] {
			errs = append(errs, fmt.Sprintf("artefato extra não planejado %q (esperados apenas: %s)", name, strings.Join(expectedList, ", ")))
			continue
		}
		_, base, err := splitArtifactPath(name)
		if err != nil {
			errs = append(errs, fmt.Sprintf("caminho de artefato inválido %q: %v", name, err))
			continue
		}
		errs = append(errs, auditRenderFileContent(name, base, normalizeLF(artifacts[name]))...)
	}

	return errs
}

func auditRenderFileContent(displayName, base, content string) []string {
	var errs []string
	switch base {
	case "frr.conf":
		if strings.TrimSpace(content) == "" {
			return []string{fmt.Sprintf("%s está vazio", displayName)}
		}
		for i, rawLine := range strings.Split(content, "\n") {
			lineNum := i + 1
			trimmed := strings.TrimSpace(rawLine)
			if trimmed == "" {
				continue
			}
			if retryLinePrefixRE.MatchString(rawLine) {
				errs = append(errs, fmt.Sprintf("%s linha %d contém prefixo de numeração de linha (%q); emita o arquivo cru sem números de linha", displayName, lineNum, trimmed))
				continue
			}
			if strings.HasPrefix(trimmed, "!") {
				continue
			}
			if trimmed == "frr version" || strings.HasPrefix(trimmed, "frr version ") {
				errs = append(errs, fmt.Sprintf("%s linha %d contém diretiva proibida 'frr version'", displayName, lineNum))
			}
			if msg := checkLiteralSecretLine(trimmed, ""); msg != "" {
				errs = append(errs, fmt.Sprintf("%s linha %d: %s", displayName, lineNum, msg))
			}
			if strings.Contains(trimmed, "!") {
				errs = append(errs, fmt.Sprintf("%s linha %d contém comentário '!' inline após comando: %q", displayName, lineNum, trimmed))
			}
		}

	case "daemons":
		if strings.TrimSpace(content) == "" {
			return []string{fmt.Sprintf("%s está vazio", displayName)}
		}
		for i, rawLine := range strings.Split(content, "\n") {
			if retryLinePrefixRE.MatchString(rawLine) {
				errs = append(errs, fmt.Sprintf("%s linha %d contém prefixo de numeração de linha (%q); emita o arquivo cru sem números de linha", displayName, i+1, strings.TrimSpace(rawLine)))
			}
		}
		for _, f := range validateDaemonsFile(displayName, content, nil) {
			if f.Line > 0 {
				errs = append(errs, fmt.Sprintf("%s linha %d: %s", displayName, f.Line, f.Message))
			} else {
				errs = append(errs, fmt.Sprintf("%s: %s", displayName, f.Message))
			}
		}

	case "vtysh.conf":
		if strings.TrimSpace(content) == "" {
			return []string{fmt.Sprintf("%s está vazio", displayName)}
		}
		for i, rawLine := range strings.Split(content, "\n") {
			if retryLinePrefixRE.MatchString(rawLine) {
				errs = append(errs, fmt.Sprintf("%s linha %d contém prefixo de numeração de linha (%q); emita o arquivo cru sem números de linha", displayName, i+1, strings.TrimSpace(rawLine)))
			}
		}
		for _, f := range validateVtyshConf(displayName, content) {
			if f.Line > 0 {
				errs = append(errs, fmt.Sprintf("%s linha %d: %s", displayName, f.Line, f.Message))
			} else {
				errs = append(errs, fmt.Sprintf("%s: %s", displayName, f.Message))
			}
		}
	}
	return errs
}

func auditRenderStage(artifacts map[string]string) []string {
	var errs []string

	names := make([]string, 0, len(artifacts))
	for name := range artifacts {
		names = append(names, name)
	}
	slices.Sort(names)

	hasRoot := false
	hasSubdir := false
	frrCount := 0
	deviceHasFRR := make(map[string]bool)
	deviceSeen := make(map[string]bool)

	for _, name := range names {
		devDir, base, err := splitArtifactPath(name)
		if err != nil || !allowedRenderArtifacts[base] {
			errs = append(errs, fmt.Sprintf("artefato %q não permitido em 04-render (use apenas frr.conf ou <slug>/frr.conf, e opcionalmente daemons/vtysh.conf)", name))
			continue
		}
		if devDir == "" {
			hasRoot = true
		} else {
			hasSubdir = true
			deviceSeen[devDir] = true
		}
		if base == "frr.conf" {
			frrCount++
			if devDir != "" {
				deviceHasFRR[devDir] = true
			}
		}
		errs = append(errs, auditRenderFileContent(name, base, normalizeLF(artifacts[name]))...)
	}

	if hasRoot && hasSubdir {
		errs = append(errs, "04-render misturou arquivos na raiz com subdiretórios <slug>/; use apenas um layout")
	}
	if frrCount == 0 {
		errs = append(errs, "frr.conf está vazio ou ausente em 04-render")
	}
	var devs []string
	for d := range deviceSeen {
		devs = append(devs, d)
	}
	slices.Sort(devs)
	for _, d := range devs {
		if !deviceHasFRR[d] {
			errs = append(errs, fmt.Sprintf("%s/frr.conf está ausente", d))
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

	readme := strings.TrimSpace(normalizeLF(artifacts["README.md"]))
	if readme == "" {
		errs = append(errs, "README.md está vazio (emita o guia de uso dos arquivos gerados)")
	} else {
		if !strings.Contains(readme, "frr-reload.py --test") {
			errs = append(errs, "README.md sem comando obrigatório 'frr-reload.py --test'")
		}
		if !strings.Contains(readme, "frr-reload.py --reload") {
			errs = append(errs, "README.md sem comando obrigatório 'frr-reload.py --reload'")
		}
		if reviewFileRefRE.MatchString(readme) {
			errs = append(errs, "README.md não deve listar 'review.md' como arquivo da entrega/instalação (review.md vai apenas na Conversa)")
		}
	}

	if run != nil {
		var brief Brief
		hasBrief := false
		if rawBrief, err := run.ReadArtifact(StageIntent, "brief.json"); err == nil {
			if b, pErr := ParseBrief(rawBrief); pErr == nil {
				brief = b
				hasBrief = true
				if len(brief.Assumptions) > 0 && !assumptionsRE.MatchString(rev) {
					errs = append(errs, "review.md sem bloco 'ASSUMPTIONS:' apesar de brief.json carregar premissas")
				}
			}
		}

		evDegraded := false
		if rawEv, err := run.ReadArtifact(StageEvidence, "evidence.json"); err == nil {
			var ev EvidenceReport
			if json.Unmarshal(rawEv, &ev) == nil && ev.Degraded {
				evDegraded = true
			}
		}
		repDegraded := false
		if rawRep, err := run.ReadArtifact(StageValidate, "report.json"); err == nil {
			var rep ValidationReport
			if json.Unmarshal(rawRep, &rep) == nil && rep.Degraded {
				repDegraded = true
			}
		}
		if (evDegraded || repDegraded) && !risksRE.MatchString(rev) {
			errs = append(errs, "review.md sem bloco 'RISKS:' para sinalizar a execução degradada de 02-evidence e/ou 05-validate")
		}

		if readme != "" {
			// 1. Completude de layout: todos os caminhos de 04-render/ aparecem em README.md.
			expectedRenderPaths := expectedRenderPathsForReview(run)
			for _, p := range expectedRenderPaths {
				if !strings.Contains(readme, p) {
					errs = append(errs, fmt.Sprintf("README.md omitiu o arquivo gerado %q na documentação da entrega", p))
				}
			}

			// 2. Proibição de caminhos de configuração para peers externos (managed=false).
			if hasBrief {
				lowerReadme := strings.ToLower(readme)
				for _, d := range brief.Devices {
					if d.Managed {
						continue
					}
					slug, err := CanonicalDeviceSlug(d.Label)
					if err != nil {
						continue
					}
					for _, base := range []string{"frr.conf", "daemons", "vtysh.conf"} {
						forbiddenPath := slug + "/" + base
						if strings.Contains(lowerReadme, forbiddenPath) {
							errs = append(errs, fmt.Sprintf("README.md referencia caminho de configuração %q para peer externo não gerenciado %q (managed=false)", forbiddenPath, d.Label))
						}
					}
				}
			}

			// 3. Sinalização explícita de estágios degradados em README.md.
			if evDegraded && !strings.Contains(readme, StageEvidence) {
				errs = append(errs, "README.md deve mencionar '02-evidence' ao documentar limitações da execução degradada")
			}
			if repDegraded && !strings.Contains(readme, StageValidate) {
				errs = append(errs, "README.md deve mencionar '05-validate' ao documentar limitações da validação degradada")
			}
		}
	}

	return errs
}

func expectedRenderPathsForReview(run *RunStore) []string {
	if planMD, err := run.ReadArtifactText(StagePlan, "plan.md"); err == nil && strings.TrimSpace(planMD) != "" {
		if spec, pErr := ParsePlanRenderTargets(planMD); pErr == nil {
			return spec.ExpectedPaths()
		}
	}
	listed, err := run.ListArtifacts(StageRender)
	if err != nil {
		return nil
	}
	return listed
}
