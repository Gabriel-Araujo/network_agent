package agents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	agentapi "github.com/Gabriel-Araujo/network_agent/internal/agent"
	"github.com/Gabriel-Araujo/network_agent/internal/agent/rag"
	"github.com/Gabriel-Araujo/network_agent/internal/config"
)

func TestDeriveEvidenceQueriesDeterministic(t *testing.T) {
	brief := Brief{
		Objective: "Configurar OSPFv2 no roteador R2-CORE com autenticação via key-chain e BFD nas interfaces de trânsito.",
		Devices: []BriefDevice{
			{Label: "R2-CORE", Role: "Core", Platform: "FRR", Daemons: []string{"zebra", "ospfd", "bfdd"}},
			{Label: "Peer1", Role: "Peer", Platform: "FRR", Daemons: []string{"ospfd"}},
		},
		Sessions: []BriefSession{
			{From: "R2-CORE", To: "Peer1", Type: "OSPF adjacency", Interface: "eth1"},
			{From: "R2-CORE", To: "Peer2", Type: "OSPF adjacency", Interface: "eth2"},
		},
		KnownFacts: StringList{
			"As interfaces eth1 e eth2 são ponto-a-ponto.",
			"A loopback lo deve ser passiva.",
			"Autenticação via key-chain OSPF-AUTH.",
			"BFD habilitado em ambas as interfaces.",
		},
	}

	q1 := DeriveEvidenceQueries(brief, "ospf")
	q2 := DeriveEvidenceQueries(brief, "ospf")
	if !slices.Equal(q1, q2) {
		t.Fatalf("DeriveEvidenceQueries não é determinístico:\nq1=%+v\nq2=%+v", q1, q2)
	}
	if len(q1) < 1 || len(q1) > MaxEvidenceQueries {
		t.Fatalf("len(queries) = %d, esperado entre 1 e %d: %+v", len(q1), MaxEvidenceQueries, q1)
	}

	joined := strings.ToLower(joinQueryTexts(q1))
	for _, want := range []string{"ospfd", "bfdd", "ospf adjacency", "bfd profile", "authentication key-chain"} {
		if !strings.Contains(joined, want) {
			t.Errorf("queries %+v não contêm %q", q1, want)
		}
	}
	// zebra genérico não deve aparecer quando há daemons de protocolo.
	if strings.Contains(joined, "zebra") {
		t.Errorf("daemon genérico zebra não deveria aparecer nas queries: %+v", q1)
	}
}

func TestDeriveEvidenceQueriesMinimalFallback(t *testing.T) {
	q := DeriveEvidenceQueries(Brief{}, "bgp")
	if len(q) != 1 || q[0].Query != "FRR bgp configuration" {
		t.Fatalf("fallback inesperado: %+v", q)
	}
}

func TestRunEvidenceStageSuccessDedupeAndCap(t *testing.T) {
	tmpHome := t.TempDir()
	t.Cleanup(config.SetDir(tmpHome))

	run := NewRunStore(filepath.Join(t.TempDir(), "runs", "builder"))
	briefJSON := `{
		"objective": "Configure eBGP session with prefix-list policy",
		"devices": [{"label": "R1", "role": "edge", "platform": "FRR", "daemons": ["zebra", "bgpd"]}],
		"sessions": [{"from": "R1", "to": "ISP", "type": "eBGP"}],
		"known_facts": ["Local AS 65100", "Accept default route 0.0.0.0/0"],
		"assumptions": []
	}`
	if _, err := run.WriteArtifact(StageIntent, "brief.json", []byte(briefJSON)); err != nil {
		t.Fatalf("WriteArtifact brief.json: %v", err)
	}

	var gotFilters rag.Filters
	var gotQueries []rag.QuerySuggestion

	// Retorna 10 chunks com duplicatas para testar deduplicação por ChunkID e teto de 8.
	chunks := make([]rag.Chunk, 0, 11)
	chunks = append(chunks, rag.Chunk{
		ChunkID:       "bgp-1",
		Protocol:      "bgp",
		Daemon:        "bgpd",
		SectionPath:   "BGP > Neighbor",
		SourceURL:     "https://docs.frrouting.org/bgp.html",
		ParentContent: "neighbor PEER remote-as ASN\r\n",
	})
	chunks = append(chunks, rag.Chunk{
		ChunkID:       "bgp-1", // duplicado: deve ser descartado
		Protocol:      "bgp",
		Daemon:        "bgpd",
		SectionPath:   "BGP > Neighbor",
		SourceURL:     "https://docs.frrouting.org/bgp.html",
		ParentContent: "duplicate text",
	})
	for i := 2; i <= 10; i++ {
		chunks = append(chunks, rag.Chunk{
			ChunkID:     fmt.Sprintf("bgp-%d", i),
			Protocol:    "bgp",
			Daemon:      "bgpd",
			SectionPath: fmt.Sprintf("BGP > Section %d", i),
			SourceURL:   "https://docs.frrouting.org/bgp.html",
			Content:     fmt.Sprintf("content %d", i),
		})
	}

	outcome, err := RunEvidenceStage(context.Background(), run, EvidenceOptions{
		Tech: "bgp",
		Retriever: func(ctx context.Context, queries []rag.QuerySuggestion, filters rag.Filters) ([]rag.Chunk, error) {
			gotQueries = queries
			gotFilters = filters
			return chunks, nil
		},
	})
	if err != nil {
		t.Fatalf("RunEvidenceStage() error = %v", err)
	}
	if outcome.Warning != "" {
		t.Errorf("Warning inesperado no caminho feliz: %q", outcome.Warning)
	}
	if outcome.Report.Degraded || outcome.Report.Reason != "" {
		t.Errorf("esperava Degraded=false, Reason=\"\", got %+v", outcome.Report)
	}
	if gotFilters.Protocol != "bgp" {
		t.Errorf("filters.Protocol = %q, want \"bgp\"", gotFilters.Protocol)
	}
	if len(gotQueries) < 1 || len(gotQueries) > MaxEvidenceQueries {
		t.Errorf("len(gotQueries) = %d, esperado 1..%d", len(gotQueries), MaxEvidenceQueries)
	}
	if len(outcome.Report.Chunks) != MaxEvidenceChunks {
		t.Fatalf("len(Chunks) = %d, want %d", len(outcome.Report.Chunks), MaxEvidenceChunks)
	}
	if outcome.Report.Chunks[0].FRRVersion != UnknownFRRVersion {
		t.Errorf("FRRVersion = %q, want %q", outcome.Report.Chunks[0].FRRVersion, UnknownFRRVersion)
	}
	if outcome.Report.Chunks[0].Text != "neighbor PEER remote-as ASN" {
		t.Errorf("Text[0] = %q, want normalized ParentContent", outcome.Report.Chunks[0].Text)
	}
	// Verifica que o segundo chunk é bgp-2 (bgp-1 duplicado foi removido).
	if outcome.Report.Chunks[1].Text != "content 2" {
		t.Errorf("Text[1] = %q, want \"content 2\" (bgp-1 duplicado deveria ser descartado)", outcome.Report.Chunks[1].Text)
	}

	// Verifica que evidence.json foi gravado na Run tree e pode ser lido com
	// ExtractJSONField (`degraded`).
	raw, err := run.ReadArtifact(StageEvidence, "evidence.json")
	if err != nil {
		t.Fatalf("ReadArtifact evidence.json: %v", err)
	}
	var disk EvidenceReport
	if err := json.Unmarshal(raw, &disk); err != nil {
		t.Fatalf("evidence.json inválido: %v", err)
	}
	if len(disk.Chunks) != MaxEvidenceChunks || disk.Degraded {
		t.Errorf("conteúdo em disco inesperado: %+v", disk)
	}

	// Garante que nenhum espelho foi gravado em tmp/retrieval/.
	if _, err := os.Stat(filepath.Join(tmpHome, rag.RetrievalDir)); !os.IsNotExist(err) {
		t.Errorf("02-evidence não deve gravar espelho em %s", rag.RetrievalDir)
	}
}

func TestRunEvidenceStageDegradesOnErrorAndEmpty(t *testing.T) {
	cases := []struct {
		name      string
		retriever ChunkRetrieverFunc
		wantSub   string
	}{
		{
			name: "erro do retriever",
			retriever: func(ctx context.Context, queries []rag.QuerySuggestion, filters rag.Filters) ([]rag.Chunk, error) {
				return nil, errors.New("connection refused")
			},
			wantSub: "connection refused",
		},
		{
			name: "resultado vazio",
			retriever: func(ctx context.Context, queries []rag.QuerySuggestion, filters rag.Filters) ([]rag.Chunk, error) {
				return []rag.Chunk{}, nil
			},
			wantSub: "nenhum trecho",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			run := NewRunStore(filepath.Join(t.TempDir(), "runs", "builder"))
			if _, err := run.WriteArtifact(StageIntent, "brief.json", []byte(`{"objective":"Configure BGP","devices":[],"sessions":[],"known_facts":[],"assumptions":[]}`)); err != nil {
				t.Fatal(err)
			}

			outcome, err := RunEvidenceStage(context.Background(), run, EvidenceOptions{
				Tech:      "bgp",
				Retriever: tc.retriever,
			})
			if err != nil {
				t.Fatalf("degradação não deve abortar a Run: error = %v", err)
			}
			if !outcome.Report.Degraded {
				t.Fatal("esperava Degraded=true")
			}
			if len(outcome.Report.Chunks) != 0 {
				t.Errorf("esperava 0 chunks, got %d", len(outcome.Report.Chunks))
			}
			if !strings.Contains(outcome.Report.Reason, tc.wantSub) {
				t.Errorf("Reason = %q, esperava conter %q", outcome.Report.Reason, tc.wantSub)
			}
			if outcome.Warning == "" {
				t.Error("esperava Warning não vazio na degradação")
			}

			// Confirma que `chunks` serializa como `[]` (não `null`).
			raw, err := run.ReadArtifactText(StageEvidence, "evidence.json")
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(raw, `"chunks": []`) {
				t.Errorf("evidence.json deveria serializar chunks como []:\n%s", raw)
			}
		})
	}
}

func TestParseBriefToleratesMapAndHeterogeneousFacts(t *testing.T) {
	raw := []byte(`{
		"objective": "Configure IS-IS",
		"devices": [{"label": "R1", "role": "core", "platform": "FRR", "daemons": ["isisd"]}],
		"sessions": [],
		"known_facts": {"net": "49.0001.0100.0000.0001.00", "level": "level-2-only"},
		"assumptions": [{"item": "metric-style", "value": "wide"}]
	}`)
	b, err := ParseBrief(raw)
	if err != nil {
		t.Fatalf("ParseBrief error = %v", err)
	}
	if len(b.KnownFacts) != 2 || b.KnownFacts[0] != "level: level-2-only" {
		t.Errorf("KnownFacts = %+v", b.KnownFacts)
	}
	if len(b.Assumptions) != 1 || !strings.Contains(b.Assumptions[0], "metric-style") {
		t.Errorf("Assumptions = %+v", b.Assumptions)
	}
}

func TestConnectEmbedAgentAlignsWithRAGDefault(t *testing.T) {
	t.Setenv("EMBEDDING_MODEL", "")
	t.Setenv("EMBEDDING_BASE_URL", "")
	t.Setenv("EMBEDDING_API_KEY", "")

	emb, err := agentapi.ConnectEmbedAgent("")
	if err != nil {
		t.Fatalf("ConnectEmbedAgent error = %v", err)
	}
	if emb.ModelName != rag.DefaultEmbeddingModel {
		t.Errorf("ConnectEmbedAgent default = %q, want rag.DefaultEmbeddingModel (%q)", emb.ModelName, rag.DefaultEmbeddingModel)
	}
}

func joinQueryTexts(qs []rag.QuerySuggestion) string {
	parts := make([]string, len(qs))
	for i, q := range qs {
		parts[i] = q.Query
	}
	return strings.Join(parts, " | ")
}
