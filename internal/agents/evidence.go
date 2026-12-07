package agents

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	agentapi "github.com/Gabriel-Araujo/network_agent/internal/agent"
	"github.com/Gabriel-Araujo/network_agent/internal/agent/rag"
	"github.com/Gabriel-Araujo/network_agent/internal/agent/rag/env"
	"github.com/Gabriel-Araujo/network_agent/internal/agent/rag/retriever"
)

const (
	// Nomes canônicos dos Stages utilizados pelos executores de script.
	StageIntent   = "01-intent"
	StageEvidence = "02-evidence"
	StageRender   = "04-render"
	StageValidate = "05-validate"

	// MaxEvidenceChunks limita o número de trechos gravados em evidence.json
	// para não inflar o contexto dos Stages 03-plan e 04-render.
	MaxEvidenceChunks = 8

	// MaxEvidenceQueries limita a quantidade de queries derivadas do briefing.
	MaxEvidenceQueries = 4

	// UnknownFRRVersion é gravado em frr_version porque o corpus RAG indexado
	// em frr_docs não carrega metadado de versão.
	UnknownFRRVersion = "unknown"

	// DefaultEvidenceTimeout limita a espera pelo banco/embedder quando o
	// contexto do chamador não traz deadline.
	DefaultEvidenceTimeout = 15 * time.Second
)

// Brief representa o artefato 01-intent/brief.json consumido por 02-evidence e
// validado pela auditoria do Stage 01-intent.
type Brief struct {
	Objective   string         `json:"objective"`
	Devices     []BriefDevice  `json:"devices"`
	Sessions    []BriefSession `json:"sessions"`
	KnownFacts  StringList     `json:"known_facts"`
	Assumptions StringList     `json:"assumptions"`
}

// BriefDevice descreve um dispositivo listado em brief.json.
type BriefDevice struct {
	Label    string   `json:"label"`
	Role     string   `json:"role"`
	Platform string   `json:"platform"`
	Managed  bool     `json:"managed"`
	Daemons  []string `json:"daemons"`
}

// BriefSession descreve uma sessão ou adjacência em brief.json.
type BriefSession struct {
	From      string `json:"from"`
	To        string `json:"to"`
	Type      string `json:"type"`
	Interface string `json:"interface,omitempty"`
}

// StringList aceita []string e também tolera mapas/objetos simples produzidos
// por modelos menores em known_facts/assumptions, convertendo-os de forma
// determinística para strings.
type StringList []string

// UnmarshalJSON decodifica uma lista de strings (ou mapa/array heterogêneo)
// de modo determinístico.
func (s *StringList) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		*s = []string{}
		return nil
	}

	var plain []string
	if err := json.Unmarshal(data, &plain); err == nil {
		*s = plain
		return nil
	}

	var rawSlice []any
	if err := json.Unmarshal(data, &rawSlice); err == nil {
		out := make([]string, 0, len(rawSlice))
		for _, item := range rawSlice {
			if txt := flattenJSONValue(item); txt != "" {
				out = append(out, txt)
			}
		}
		*s = out
		return nil
	}

	var rawMap map[string]any
	if err := json.Unmarshal(data, &rawMap); err == nil {
		keys := make([]string, 0, len(rawMap))
		for k := range rawMap {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		out := make([]string, 0, len(keys))
		for _, k := range keys {
			v := flattenJSONValue(rawMap[k])
			if v != "" {
				out = append(out, k+": "+v)
			}
		}
		*s = out
		return nil
	}

	return fmt.Errorf("valor inválido para lista de strings em brief.json")
}

func flattenJSONValue(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(x)
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			if val := flattenJSONValue(x[k]); val != "" {
				parts = append(parts, k+"="+val)
			}
		}
		return strings.Join(parts, ", ")
	case []any:
		parts := make([]string, 0, len(x))
		for _, item := range x {
			if val := flattenJSONValue(item); val != "" {
				parts = append(parts, val)
			}
		}
		return strings.Join(parts, ", ")
	default:
		return strings.TrimSpace(fmt.Sprint(x))
	}
}

// ParseBrief decodifica brief.json (normalizando LF e tolerando BOM).
func ParseBrief(raw []byte) (Brief, error) {
	cleaned := strings.TrimPrefix(normalizeLF(string(raw)), "\uFEFF")
	var b Brief
	if err := json.Unmarshal([]byte(cleaned), &b); err != nil {
		return Brief{}, fmt.Errorf("agents: brief.json inválido: %w", err)
	}
	if b.Devices == nil {
		b.Devices = []BriefDevice{}
	}
	if b.Sessions == nil {
		b.Sessions = []BriefSession{}
	}
	if b.KnownFacts == nil {
		b.KnownFacts = StringList{}
	}
	if b.Assumptions == nil {
		b.Assumptions = StringList{}
	}
	return b, nil
}

// EvidenceChunk é um trecho de documentação FRR gravado em 02-evidence/evidence.json.
type EvidenceChunk struct {
	Source     string `json:"source"`
	Section    string `json:"section"`
	FRRVersion string `json:"frr_version"`
	Text       string `json:"text"`
}

// EvidenceReport é o artefato 02-evidence/evidence.json produzido pelo Stage 02.
type EvidenceReport struct {
	Chunks   []EvidenceChunk `json:"chunks"`
	Degraded bool            `json:"degraded"`
	Reason   string          `json:"reason"`
}

// ChunkRetrieverFunc executa busca híbrida em nível de chunks para o Stage 02.
// Costura injetável para testes unitários offline.
type ChunkRetrieverFunc func(ctx context.Context, queries []rag.QuerySuggestion, filters rag.Filters) ([]rag.Chunk, error)

// EvidenceOptions configura a execução do Stage 02-evidence.
type EvidenceOptions struct {
	Tech      string
	Retriever ChunkRetrieverFunc
	MaxChunks int
	Timeout   time.Duration
}

// EvidenceOutcome resume a execução do Stage 02-evidence.
type EvidenceOutcome struct {
	Report       EvidenceReport
	Queries      []rag.QuerySuggestion
	ArtifactPath string
	Warning      string
}

type featureQueryRule struct {
	keywords []string
	term     string
}

// Catálogo ordenado e determinístico de recursos FRR mapeados de pt-BR/EN para
// vocabulário da documentação oficial FRR em inglês.
var evidenceFeatureRules = []featureQueryRule{
	{keywords: []string{"bfd"}, term: "bfd profile"},
	{keywords: []string{"key-chain", "keychain", "key chain", "autentica", "authentication", "md5", "sha-256", "hmac", "tcp-ao", "password"}, term: "authentication key-chain"},
	{keywords: []string{"prefix-list", "prefix list", "route-map", "route map", "política", "politica", "policy", "default route", "rota default", "0.0.0.0/0"}, term: "prefix-list route-map policy"},
	{keywords: []string{"vrf"}, term: "vrf"},
	{keywords: []string{"rpki", "roa"}, term: "rpki origin validation"},
	{keywords: []string{"community", "comunidade"}, term: "community-list"},
	{keywords: []string{"route-reflector", "route reflector", "refletor"}, term: "route-reflector-client"},
	{keywords: []string{"graceful-restart", "graceful restart"}, term: "graceful-restart"},
	{keywords: []string{"stub", "nssa", "abr", "sumariz", "summariz"}, term: "area stub nssa range"},
	{keywords: []string{"point-to-point", "ponto-a-ponto", "passive", "passiva"}, term: "point-to-point passive interface"},
	{keywords: []string{"redistribute", "redistribui"}, term: "redistribute route-map"},
	{keywords: []string{"ipv6", "dual-stack", "mp-bgp"}, term: "ipv6 unicast address-family"},
	{keywords: []string{"evpn", "vxlan"}, term: "evpn vxlan"},
	{keywords: []string{"lfa", "fast-reroute", "ti-lfa"}, term: "fast-reroute lfa"},
	{keywords: []string{"level-1", "level-2", "metric-style", "overload", "circuit-type"}, term: "is-type metric-style circuit-type"},
	{keywords: []string{"maximum-prefix", "max-prefix", "gtsm", "ttl-security"}, term: "maximum-prefix ttl-security"},
	{keywords: []string{"multihop", "multi-hop", "ebgp-multihop"}, term: "ebgp-multihop"},
	{keywords: []string{"peer-group", "peer group"}, term: "peer-group"},
}

var genericDaemons = map[string]bool{
	"zebra":    true,
	"watchfrr": true,
	"mgmtd":    true,
	"staticd":  true,
}

// DeriveEvidenceQueries deriva deterministicamente de 1 a 4 queries de busca a
// partir de brief.json (objective, sessions, devices/daemons e known_facts) sem
// chamar nenhum LLM.
func DeriveEvidenceQueries(brief Brief, tech string) []rag.QuerySuggestion {
	tech = strings.ToLower(strings.TrimSpace(tech))
	var out []rag.QuerySuggestion
	seen := make(map[string]bool)

	add := func(q string) {
		q = collapseSpaces(q)
		if q == "" || len(out) >= MaxEvidenceQueries {
			return
		}
		key := strings.ToLower(q)
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, rag.QuerySuggestion{Query: q})
	}

	// 1. Objective + tech.
	if obj := collapseSpaces(brief.Objective); obj != "" {
		if tech != "" && !strings.Contains(strings.ToLower(obj), tech) {
			add(fmt.Sprintf("FRR %s %s", tech, obj))
		} else {
			add(obj)
		}
	}

	// 2. Tipos de sessão / adjacência declarados em sessions[].
	var sessionTypes []string
	seenTypes := make(map[string]bool)
	for _, s := range brief.Sessions {
		t := collapseSpaces(s.Type)
		if t == "" {
			continue
		}
		key := strings.ToLower(t)
		if !seenTypes[key] {
			seenTypes[key] = true
			sessionTypes = append(sessionTypes, t)
		}
	}
	if len(sessionTypes) > 0 {
		joined := strings.Join(sessionTypes, " ")
		if tech != "" && !strings.Contains(strings.ToLower(joined), tech) {
			add(fmt.Sprintf("FRR %s %s configuration", tech, joined))
		} else {
			add(fmt.Sprintf("FRR %s configuration", joined))
		}
	}

	// 3. Daemons específicos de protocolo em devices[].
	var protoDaemons []string
	var fallbackDaemons []string
	seenDaemons := make(map[string]bool)
	for _, d := range brief.Devices {
		for _, dm := range d.Daemons {
			dm = strings.ToLower(strings.TrimSpace(dm))
			if dm == "" || seenDaemons[dm] {
				continue
			}
			seenDaemons[dm] = true
			if genericDaemons[dm] {
				fallbackDaemons = append(fallbackDaemons, dm)
			} else {
				protoDaemons = append(protoDaemons, dm)
			}
		}
	}
	daemonsForQuery := protoDaemons
	if len(daemonsForQuery) == 0 {
		daemonsForQuery = fallbackDaemons
	}
	if len(daemonsForQuery) > 0 {
		add(fmt.Sprintf("FRR %s configuration commands", strings.Join(daemonsForQuery, " ")))
	}

	// 4. Features extraídas de known_facts e objective (mapeadas para termos FRR em inglês).
	corpus := strings.ToLower(brief.Objective + "\n" + strings.Join(brief.KnownFacts, "\n"))
	var matchedTerms []string
	for _, rule := range evidenceFeatureRules {
		for _, kw := range rule.keywords {
			if strings.Contains(corpus, kw) {
				matchedTerms = append(matchedTerms, rule.term)
				break
			}
		}
		if len(matchedTerms) >= 4 {
			break
		}
	}
	if len(matchedTerms) > 0 {
		if tech != "" {
			add(fmt.Sprintf("FRR %s %s", tech, strings.Join(matchedTerms, " ")))
		} else {
			add(fmt.Sprintf("FRR %s", strings.Join(matchedTerms, " ")))
		}
	}

	if len(out) == 0 {
		if tech != "" {
			add(fmt.Sprintf("FRR %s configuration", tech))
		} else {
			add("FRR configuration")
		}
	}
	return out
}

// DefaultChunkRetriever constrói a configuração real do RAG (DATABASE_URL,
// EMBEDDING_MODEL com fallback rag.DefaultEmbeddingModel e cliente de embedding
// sem panic) e executa retriever.RetrieveChunks.
func DefaultChunkRetriever(ctx context.Context, queries []rag.QuerySuggestion, filters rag.Filters) ([]rag.Chunk, error) {
	dsn, embModel := env.LoadEnv()
	if strings.TrimSpace(dsn) == "" {
		return nil, fmt.Errorf("DATABASE_URL ausente — configure em ~/.network_agent/.env, .env ou no ambiente")
	}

	embAgent, err := agentapi.ConnectEmbedAgent(embModel)
	if err != nil {
		return nil, fmt.Errorf("inicializando cliente de embedding: %w", err)
	}

	cfg := rag.Config{
		DSN:            dsn,
		EmbeddingModel: embAgent.ModelName,
		Embedder:       embAgent.Client,
		Limit:          MaxEvidenceChunks,
	}
	return retriever.RetrieveChunks(ctx, cfg, queries, filters)
}

type auxiliaryEvidenceQuery struct {
	Protocol string
	Queries  []rag.QuerySuggestion
	MaxTake  int
}

// deriveAuxiliaryEvidenceQueries identifica protocolos auxiliares indexados sob
// um `protocol` distinto na base RAG (ex.: `bfd` para `bfdd` quando o tech pack
// principal é `bgp`/`ospf`/`isis`, ou `evpn` em topologias BGP EVPN/VXLAN).
func deriveAuxiliaryEvidenceQueries(brief Brief, tech string) []auxiliaryEvidenceQuery {
	tech = strings.ToLower(strings.TrimSpace(tech))
	corpus := strings.ToLower(strings.Join([]string{
		brief.Objective,
		strings.Join(brief.KnownFacts, "\n"),
		strings.Join(brief.Assumptions, "\n"),
	}, "\n"))

	var out []auxiliaryEvidenceQuery

	if tech != "bfd" && briefUsesBFD(brief, corpus) {
		out = append(out, auxiliaryEvidenceQuery{
			Protocol: "bfd",
			Queries: []rag.QuerySuggestion{
				{Query: "bfd profile receive-interval transmit-interval detect-multiplier"},
			},
			MaxTake: 1,
		})
		switch tech {
		case "bgp":
			out = append(out, auxiliaryEvidenceQuery{
				Protocol: "bfd",
				Queries:  []rag.QuerySuggestion{{Query: "neighbor bfd profile"}},
				MaxTake:  1,
			})
		case "ospf":
			out = append(out, auxiliaryEvidenceQuery{
				Protocol: "bfd",
				Queries:  []rag.QuerySuggestion{{Query: "ip ospf bfd profile"}},
				MaxTake:  1,
			})
		case "isis":
			out = append(out, auxiliaryEvidenceQuery{
				Protocol: "bfd",
				Queries:  []rag.QuerySuggestion{{Query: "isis bfd profile"}},
				MaxTake:  1,
			})
		}
	}

	if tech == "bgp" && (strings.Contains(corpus, "evpn") || strings.Contains(corpus, "vxlan")) {
		out = append(out, auxiliaryEvidenceQuery{
			Protocol: "evpn",
			Queries: []rag.QuerySuggestion{
				{Query: "FRR bgp l2vpn evpn vxlan configuration"},
			},
			MaxTake: 2,
		})
	}

	return out
}

func briefUsesBFD(brief Brief, corpusLower string) bool {
	for _, d := range brief.Devices {
		for _, dm := range d.Daemons {
			if strings.EqualFold(strings.TrimSpace(dm), "bfdd") {
				return true
			}
		}
	}
	if strings.Contains(corpusLower, "bfd") {
		return true
	}
	for _, s := range brief.Sessions {
		if strings.Contains(strings.ToLower(s.Type), "bfd") {
			return true
		}
	}
	return false
}

// RunEvidenceStage executa o Stage 02-evidence (`executor: script`): lê
// 01-intent/brief.json da Run tree, deriva queries deterministicamente, consulta
// o retriever em nível de chunks filtrado por {{TECH}} (e protocolos auxiliares
// como BFD quando presentes no briefing) e grava 02-evidence/evidence.json.
// Indisponibilidade do banco/embedder ou retorno vazio degradam explicitamente
// sem abortar a Run.
func RunEvidenceStage(ctx context.Context, run *RunStore, opts EvidenceOptions) (*EvidenceOutcome, error) {
	if run == nil {
		return nil, fmt.Errorf("agents: RunStore obrigatório para %s", StageEvidence)
	}

	rawBrief, err := run.ReadArtifact(StageIntent, "brief.json")
	if err != nil {
		return nil, fmt.Errorf("agents: %s lendo 01-intent/brief.json: %w", StageEvidence, err)
	}
	brief, err := ParseBrief(rawBrief)
	if err != nil {
		return nil, err
	}

	tech := strings.ToLower(strings.TrimSpace(opts.Tech))
	queries := DeriveEvidenceQueries(brief, tech)
	filters := rag.Filters{Protocol: tech}

	maxChunks := opts.MaxChunks
	if maxChunks <= 0 {
		maxChunks = MaxEvidenceChunks
	}

	retrieveFn := opts.Retriever
	if retrieveFn == nil {
		retrieveFn = DefaultChunkRetriever
	}

	retCtx, cancel := withOptionalTimeout(ctx, opts.Timeout, DefaultEvidenceTimeout)
	defer cancel()

	rawChunks, rErr := retrieveFn(retCtx, queries, filters)

	var auxMapped []EvidenceChunk
	if rErr == nil {
		for _, aux := range deriveAuxiliaryEvidenceQueries(brief, tech) {
			auxRaw, auxErr := retrieveFn(retCtx, aux.Queries, rag.Filters{Protocol: aux.Protocol})
			if auxErr != nil || len(auxRaw) == 0 {
				continue
			}
			take := aux.MaxTake
			if take <= 0 {
				take = 1
			}
			auxMapped = append(auxMapped, mapEvidenceChunks(auxRaw, take)...)
		}
	}

	var report EvidenceReport
	var warning string

	if rErr != nil {
		reason := fmt.Sprintf("busca de documentação FRR indisponível: %v", rErr)
		report = EvidenceReport{
			Chunks:   []EvidenceChunk{},
			Degraded: true,
			Reason:   reason,
		}
		warning = fmt.Sprintf("Stage %s degradado (%s); o pipeline continuará apenas com o Tech pack.", StageEvidence, reason)
	} else {
		chunks := mergeEvidenceChunks(rawChunks, auxMapped, maxChunks)
		if len(chunks) == 0 {
			reason := fmt.Sprintf("nenhum trecho de documentação FRR retornado para %q", tech)
			report = EvidenceReport{
				Chunks:   []EvidenceChunk{},
				Degraded: true,
				Reason:   reason,
			}
			warning = fmt.Sprintf("Stage %s degradado (%s); o pipeline continuará apenas com o Tech pack.", StageEvidence, reason)
		} else {
			report = EvidenceReport{
				Chunks:   chunks,
				Degraded: false,
				Reason:   "",
			}
		}
	}

	payload, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("agents: serializando evidence.json: %w", err)
	}
	payload = append(payload, '\n')

	artifactPath, err := run.WriteArtifact(StageEvidence, "evidence.json", payload)
	if err != nil {
		return nil, fmt.Errorf("agents: gravando %s/evidence.json: %w", StageEvidence, err)
	}

	return &EvidenceOutcome{
		Report:       report,
		Queries:      queries,
		ArtifactPath: artifactPath,
		Warning:      warning,
	}, nil
}

// mergeEvidenceChunks combina os chunks do protocolo principal com chunks de
// protocolos auxiliares (ex.: BFD), reservando espaço para os auxiliares sem
// ultrapassar maxChunks e deduplicando por origem/seção/texto.
func mergeEvidenceChunks(primaryRaw []rag.Chunk, auxChunks []EvidenceChunk, maxChunks int) []EvidenceChunk {
	if maxChunks <= 0 {
		return []EvidenceChunk{}
	}
	if len(auxChunks) == 0 {
		return mapEvidenceChunks(primaryRaw, maxChunks)
	}

	// Deduplica auxiliares mantendo a ordem e garantindo ao menos 1 slot para o protocolo principal.
	maxAux := len(auxChunks)
	if maxAux >= maxChunks {
		maxAux = max(maxChunks-1, 0)
	}
	seenContent := make(map[string]bool, maxChunks)
	dedupAux := make([]EvidenceChunk, 0, maxAux)
	for _, c := range auxChunks {
		if len(dedupAux) >= maxAux {
			break
		}
		key := c.Source + "\x00" + c.Section + "\x00" + c.Text
		if seenContent[key] {
			continue
		}
		seenContent[key] = true
		dedupAux = append(dedupAux, c)
	}

	primaryBudget := maxChunks - len(dedupAux)
	primary := mapEvidenceChunks(primaryRaw, primaryBudget)
	out := make([]EvidenceChunk, 0, len(primary)+len(dedupAux))
	seenOut := make(map[string]bool, maxChunks)
	for _, c := range primary {
		key := c.Source + "\x00" + c.Section + "\x00" + c.Text
		if seenOut[key] {
			continue
		}
		seenOut[key] = true
		out = append(out, c)
	}
	for _, c := range dedupAux {
		if len(out) >= maxChunks {
			break
		}
		key := c.Source + "\x00" + c.Section + "\x00" + c.Text
		if seenOut[key] {
			continue
		}
		seenOut[key] = true
		out = append(out, c)
	}
	return out
}

func mapEvidenceChunks(raw []rag.Chunk, maxChunks int) []EvidenceChunk {
	out := make([]EvidenceChunk, 0, min(len(raw), maxChunks))
	seen := make(map[string]bool, len(raw))

	for _, c := range raw {
		text := strings.TrimSpace(normalizeLF(c.ParentContent))
		if text == "" {
			text = strings.TrimSpace(normalizeLF(c.Content))
		}
		if text == "" {
			continue
		}

		source := strings.TrimSpace(c.SourceURL)
		if source == "" {
			source = strings.TrimSpace(c.Daemon)
		}
		if source == "" {
			source = strings.TrimSpace(c.Protocol)
		}

		section := strings.TrimSpace(c.SectionPath)

		dedupeID := strings.TrimSpace(c.ChunkID)
		contentKey := source + "\x00" + section + "\x00" + text
		if (dedupeID != "" && seen["id:"+dedupeID]) || seen["content:"+contentKey] {
			continue
		}
		if dedupeID != "" {
			seen["id:"+dedupeID] = true
		}
		seen["content:"+contentKey] = true

		out = append(out, EvidenceChunk{
			Source:     source,
			Section:    section,
			FRRVersion: UnknownFRRVersion,
			Text:       text,
		})
		if len(out) >= maxChunks {
			break
		}
	}
	return out
}

func collapseSpaces(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func withOptionalTimeout(ctx context.Context, explicit, fallback time.Duration) (context.Context, context.CancelFunc) {
	if explicit > 0 {
		return context.WithTimeout(ctx, explicit)
	}
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, fallback)
}
