package agents

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Gabriel-Araujo/network_agent/internal/config"
)

func TestRunStoreStateAndArtifacts(t *testing.T) {
	tmp := t.TempDir()
	restore := config.SetDir(tmp)
	defer restore()

	store, err := OpenRunStore("builder")
	if err != nil {
		t.Fatalf("OpenRunStore(builder): %v", err)
	}

	wantRoot := filepath.Join(tmp, "runs", "builder")
	if store.Root() != wantRoot {
		t.Fatalf("store.Root() = %q, want %q", store.Root(), wantRoot)
	}

	if _, err := store.LoadState(); !errors.Is(err, ErrNoActiveRun) {
		t.Fatalf("LoadState empty = %v, want ErrNoActiveRun", err)
	}

	st := RunState{
		ConversationID:  "conv-123",
		Tech:            "bgp",
		Status:          RunStatusAwaitingApproval,
		CurrentStage:    "03-plan",
		Checkpoint:      "03-plan",
		RenderRetries:   1,
		OriginalRequest: "Configurar eBGP no R1",
		WorkspaceFiles:  []string{"frr.conf"},
	}
	if err := store.SaveState(&st); err != nil {
		t.Fatalf("SaveState: %v", err)
	}
	if st.RunID == "" || st.CreatedAt.IsZero() || st.UpdatedAt.IsZero() {
		t.Errorf("SaveState did not populate RunID/timestamps: %+v", st)
	}

	got, err := store.LoadState()
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	if got.RunID != st.RunID || got.ConversationID != "conv-123" || got.Tech != "bgp" ||
		got.Status != RunStatusAwaitingApproval || got.CurrentStage != "03-plan" ||
		got.Checkpoint != "03-plan" || got.RenderRetries != 1 ||
		got.OriginalRequest != "Configurar eBGP no R1" || !slices.Equal(got.WorkspaceFiles, []string{"frr.conf"}) {
		t.Errorf("LoadState mismatch: got %+v, want %+v", got, st)
	}
	if !got.Status.IsActive() || !got.Status.IsPaused() {
		t.Errorf("awaiting_approval should be active and paused")
	}

	// Nenhum .tmp remanescente após escrita atômica.
	entries, err := os.ReadDir(store.Root())
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), tmpSuffix) {
			t.Errorf("leftover temp file %q", e.Name())
		}
	}

	// Escrita e leitura segura de artefatos (incluindo normalização CRLF -> LF).
	if _, err := store.WriteArtifact("01-intent", "brief.json", []byte("{\"objective\":\"test\"}\r\n")); err != nil {
		t.Fatalf("WriteArtifact brief.json: %v", err)
	}
	if _, err := store.WriteArtifact("01-intent", "questions.md", []byte("")); err != nil {
		t.Fatalf("WriteArtifact questions.md: %v", err)
	}
	if !store.HasArtifact("01-intent", "brief.json") {
		t.Errorf("HasArtifact(brief.json) = false")
	}
	text, err := store.ReadArtifactText("01-intent", "brief.json")
	if err != nil {
		t.Fatalf("ReadArtifactText: %v", err)
	}
	if strings.Contains(text, "\r") {
		t.Errorf("ReadArtifactText did not normalize CRLF: %q", text)
	}
	list, err := store.ListArtifacts("01-intent")
	if err != nil {
		t.Fatalf("ListArtifacts: %v", err)
	}
	if !slices.Equal(list, []string{"brief.json", "questions.md"}) {
		t.Errorf("ListArtifacts = %v, want [brief.json questions.md]", list)
	}

	// Path traversal em stage ou artifact name deve ser bloqueado.
	if _, err := store.WriteArtifact("../outside", "a.txt", []byte("x")); !errors.Is(err, ErrPathEscape) {
		t.Errorf("WriteArtifact traversal stage err = %v, want ErrPathEscape", err)
	}
	if _, err := store.WriteArtifact("01-intent", "../escape.txt", []byte("x")); !errors.Is(err, ErrPathEscape) {
		t.Errorf("WriteArtifact traversal name err = %v, want ErrPathEscape", err)
	}
	if _, err := store.ReadArtifact("01-intent", "sub/file.txt"); !errors.Is(err, ErrPathEscape) {
		t.Errorf("ReadArtifact nested name err = %v, want ErrPathEscape", err)
	}

	// Reset limpa artefatos antigos e inicia nova Run.
	next := RunState{
		Tech:            "ospf",
		Status:          RunStatusRunning,
		CurrentStage:    "01-intent",
		OriginalRequest: "Configurar OSPF",
	}
	if err := store.Reset(&next); err != nil {
		t.Fatalf("Reset: %v", err)
	}
	if store.HasArtifact("01-intent", "brief.json") {
		t.Errorf("Reset did not clear previous stage artifacts")
	}
	reloaded, err := store.LoadState()
	if err != nil || reloaded.Tech != "ospf" {
		t.Fatalf("LoadState after Reset = (%+v, %v)", reloaded, err)
	}

	// Clear remove toda a Run tree.
	if err := store.Clear(); err != nil {
		t.Fatalf("Clear: %v", err)
	}
	if _, err := store.LoadState(); !errors.Is(err, ErrNoActiveRun) {
		t.Errorf("LoadState after Clear = %v, want ErrNoActiveRun", err)
	}
}

func TestRunStoreCorruptJSONAndFormatStatus(t *testing.T) {
	restore := config.SetDir(t.TempDir())
	defer restore()

	ag, err := Load("builder")
	if err != nil {
		t.Fatalf("Load(builder): %v", err)
	}

	store := NewRunStore(filepath.Join(t.TempDir(), "runs", "builder"))
	emptyStatus, err := store.FormatStatus(ag)
	if err != nil {
		t.Fatalf("FormatStatus empty: %v", err)
	}
	if !strings.Contains(strings.ToLower(emptyStatus), "nenhuma run") {
		t.Errorf("unexpected empty status: %q", emptyStatus)
	}

	st := RunState{
		Tech:         "ospf",
		Status:       RunStatusAwaitingApproval,
		CurrentStage: "03-plan",
		Checkpoint:   "03-plan",
	}
	if err := store.SaveState(&st); err != nil {
		t.Fatalf("SaveState: %v", err)
	}
	_, _ = store.WriteArtifact("01-intent", "brief.json", []byte(`{}`))
	_, _ = store.WriteArtifact("02-evidence", "evidence.json", []byte(`{}`))
	_, _ = store.WriteArtifact("03-plan", "plan.md", []byte("# Plan"))
	_, _ = store.WriteArtifact("03-plan", "example.md", []byte("ospf-p2p-core.md\nwhy: test"))

	status, err := store.FormatStatus(ag)
	if err != nil {
		t.Fatalf("FormatStatus: %v", err)
	}
	for _, want := range []string{
		"Tech pack: ospf",
		"Status: awaiting_approval",
		"Checkpoint pendente: 03-plan",
		"- 01-intent: concluído (brief.json)",
		"- 03-plan: checkpoint (awaiting_approval) (example.md, plan.md)",
		"- 04-render: pendente",
	} {
		if !strings.Contains(status, want) {
			t.Errorf("FormatStatus missing %q:\n%s", want, status)
		}
	}

	// Corrompe run.json e verifica ErrInvalidRun.
	if err := os.WriteFile(filepath.Join(store.Root(), runStateFile), []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.LoadState(); !errors.Is(err, ErrInvalidRun) {
		t.Errorf("LoadState corrupt = %v, want ErrInvalidRun", err)
	}
}
