package retriever

import (
	"context"
	"strings"
	"testing"

	"github.com/Gabriel-Araujo/network_agent/internal/agent/rag"
)

func TestMergeScoredChunksDeduplicatesAndRanks(t *testing.T) {
	batches := [][]rag.ScoredChunk{
		{
			{ID: "c1", Score: 0.030},
			{ID: "c2", Score: 0.025},
			{ID: "c3", Score: 0.015},
		},
		{
			{ID: "c2", Score: 0.020}, // total 0.045 -> 1st
			{ID: "c4", Score: 0.030}, // tie with c1 -> tie-break by ID ("c1" < "c4")
			{ID: "", Score: 0.999},   // empty ID ignored
		},
	}

	got := MergeScoredChunks(batches, 3)
	if len(got) != 3 {
		t.Fatalf("len = %d, want 3: %+v", len(got), got)
	}
	wantOrder := []string{"c2", "c1", "c4"}
	for i, wantID := range wantOrder {
		if got[i].ID != wantID {
			t.Errorf("got[%d].ID = %q, want %q (all: %+v)", i, got[i].ID, wantID, got)
		}
	}
}

func TestMergeScoredChunksEmptyAndNoLimit(t *testing.T) {
	if got := MergeScoredChunks(nil, 8); len(got) != 0 {
		t.Fatalf("expected empty slice, got %+v", got)
	}
	batches := [][]rag.ScoredChunk{
		{{ID: "b", Score: 0.1}, {ID: "a", Score: 0.1}},
	}
	got := MergeScoredChunks(batches, 0)
	if len(got) != 2 || got[0].ID != "a" || got[1].ID != "b" {
		t.Fatalf("unexpected deterministic tie-break order: %+v", got)
	}
}

func TestRetrieveChunksEmptyQueriesAndMissingDSN(t *testing.T) {
	got, err := RetrieveChunks(context.Background(), rag.Config{}, nil, rag.Filters{Protocol: "bgp"})
	if err != nil {
		t.Fatalf("RetrieveChunks(empty queries) error = %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected 0 chunks for empty queries, got %d", len(got))
	}

	_, err = RetrieveChunks(context.Background(), rag.Config{DSN: ""}, []rag.QuerySuggestion{{Query: "bgp neighbor"}}, rag.Filters{Protocol: "bgp"})
	if err == nil {
		t.Fatal("esperava erro quando DSN está vazio")
	}
	if !strings.Contains(err.Error(), "DATABASE_URL") {
		t.Errorf("erro = %q, esperava menção a DATABASE_URL", err.Error())
	}
}
