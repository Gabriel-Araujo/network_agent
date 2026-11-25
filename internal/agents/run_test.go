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
	if _, err := store.ReadArtifact("01-intent", "sub/nested/file.txt"); !errors.Is(err, ErrPathEscape) {
		t.Errorf("ReadArtifact deep nested name err = %v, want ErrPathEscape", err)
	}
	if _, err := store.WriteArtifact("04-render", "sub/../escape.txt", []byte("x")); !errors.Is(err, ErrPathEscape) {
		t.Errorf("WriteArtifact dotdot nested name err = %v, want ErrPathEscape", err)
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

func TestRunStoreMultiDeviceArtifactsAndCleanup(t *testing.T) {
	store := NewRunStore(filepath.Join(t.TempDir(), "runs", "builder"))

	if err := store.ReplaceStageArtifacts(StageRender, map[string][]byte{
		"rr/frr.conf": []byte("hostname rr\n"),
		"rr/daemons":  []byte("bgpd=yes\n"),
		"c1/frr.conf": []byte("hostname c1\n"),
	}); err != nil {
		t.Fatalf("ReplaceStageArtifacts initial: %v", err)
	}

	got, err := store.ListArtifacts(StageRender)
	if err != nil {
		t.Fatalf("ListArtifacts: %v", err)
	}
	want := []string{"c1/frr.conf", "rr/daemons", "rr/frr.conf"}
	if !slices.Equal(got, want) {
		t.Fatalf("ListArtifacts = %v, want %v", got, want)
	}

	txt, err := store.ReadArtifactText(StageRender, "rr/frr.conf")
	if err != nil || strings.TrimSpace(txt) != "hostname rr" {
		t.Fatalf("ReadArtifactText(rr/frr.conf) = (%q, %v)", txt, err)
	}

	// Substituir por novo conjunto remove subdiretório obsoleto (c1/) e arquivo antigo (rr/daemons).
	if err := store.ReplaceStageArtifacts(StageRender, map[string][]byte{
		"rr/frr.conf": []byte("hostname rr-v2\n"),
		"c2/frr.conf": []byte("hostname c2\n"),
	}); err != nil {
		t.Fatalf("ReplaceStageArtifacts update: %v", err)
	}
	got2, err := store.ListArtifacts(StageRender)
	if err != nil {
		t.Fatalf("ListArtifacts after replace: %v", err)
	}
	want2 := []string{"c2/frr.conf", "rr/frr.conf"}
	if !slices.Equal(got2, want2) {
		t.Fatalf("ListArtifacts after replace = %v, want %v", got2, want2)
	}
	stageDir, err := store.StageDir(StageRender)
	if err != nil {
		t.Fatalf("StageDir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(stageDir, "c1")); !os.IsNotExist(err) {
		t.Errorf("subdiretório obsoleto c1/ não foi removido (err=%v)", err)
	}
}

func TestRunStoreRecoverableFailureAndPerDevicePrimitives(t *testing.T) {
	restore := config.SetDir(t.TempDir())
	defer restore()

	for _, tc := range []struct {
		st        RunStatus
		resumable bool
	}{
		{RunStatusAwaitingAnswers, true},
		{RunStatusAwaitingApproval, true},
		{RunStatusFailedValidation, true},
		{RunStatusFailedStage, true},
		{RunStatusRunning, true},
		{RunStatusCompleted, false},
		{RunStatusCancelled, false},
	} {
		if got := tc.st.IsResumable(); got != tc.resumable {
			t.Errorf("%q.IsResumable() = %v, want %v", tc.st, got, tc.resumable)
		}
	}

	ag, err := Load("builder")
	if err != nil {
		t.Fatalf("Load(builder): %v", err)
	}
	store := NewRunStore(filepath.Join(t.TempDir(), "runs", "builder"))

	// WriteStageFiles preserva dispositivos já gravados e limpa em erro de I/O.
	if err := store.WriteStageFiles(StageRender, map[string][]byte{
		"rr1/frr.conf": []byte("hostname rr1\n"),
		"rr1/daemons":  []byte("bgpd=yes\n"),
	}); err != nil {
		t.Fatalf("WriteStageFiles rr1: %v", err)
	}
	if err := store.WriteStageFiles(StageRender, map[string][]byte{
		"leaf1/frr.conf": []byte("hostname leaf1\n"),
	}); err != nil {
		t.Fatalf("WriteStageFiles leaf1: %v", err)
	}

	got, err := store.ListArtifacts(StageRender)
	if err != nil {
		t.Fatalf("ListArtifacts: %v", err)
	}
	want := []string{"leaf1/frr.conf", "rr1/daemons", "rr1/frr.conf"}
	if !slices.Equal(got, want) {
		t.Fatalf("ListArtifacts = %v, want %v", got, want)
	}

	// Erro de I/O no meio de WriteStageFiles para leaf2: pré-cria diretório no lugar de leaf2/frr.conf
	// para forçar falha no 2º arquivo ("leaf2/frr.conf" vem depois de "leaf2/daemons" em ordem alfabética).
	stageDir, err := store.StageDir(StageRender)
	if err != nil {
		t.Fatalf("StageDir: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(stageDir, "leaf2", "frr.conf"), 0o700); err != nil {
		t.Fatalf("mkdir blocker: %v", err)
	}
	err = store.WriteStageFiles(StageRender, map[string][]byte{
		"leaf2/daemons":  []byte("bgpd=yes\n"),
		"leaf2/frr.conf": []byte("hostname leaf2\n"),
	})
	if err == nil {
		t.Fatalf("esperava erro de I/O quando destino é diretório")
	}
	// leaf2/daemons (já gravado na mesma chamada) deve ter sido limpo; rr1 e leaf1 intactos.
	if store.HasArtifact(StageRender, "leaf2/daemons") {
		t.Errorf("leaf2/daemons não foi limpo após falha parcial em WriteStageFiles")
	}
	if !store.HasArtifact(StageRender, "rr1/frr.conf") || !store.HasArtifact(StageRender, "leaf1/frr.conf") {
		t.Errorf("dispositivos anteriores rr1/leaf1 foram afetados indevidamente")
	}
	_ = os.RemoveAll(filepath.Join(stageDir, "leaf2"))

	// RemoveStageFiles remove arquivos e subdiretório vazio.
	if err := store.RemoveStageFiles(StageRender, []string{"leaf1/frr.conf"}); err != nil {
		t.Fatalf("RemoveStageFiles: %v", err)
	}
	if _, err := os.Stat(filepath.Join(stageDir, "leaf1")); !os.IsNotExist(err) {
		t.Errorf("subdiretório vazio leaf1/ não foi removido")
	}

	// FormatStatus exibe failed_stage, último erro e dispositivos já renderizados.
	st := RunState{
		Tech:                   "bgp",
		Status:                 RunStatusFailedStage,
		CurrentStage:           StageRender,
		LastError:              "erro simulado no leaf1",
		FailedKind:             StageFailureFormat,
		RenderPlanHash:         "abc123",
		RenderCompletedDevices: []string{"rr1"},
	}
	if err := store.SaveState(&st); err != nil {
		t.Fatalf("SaveState: %v", err)
	}
	status, err := store.FormatStatus(ag)
	if err != nil {
		t.Fatalf("FormatStatus: %v", err)
	}
	for _, sub := range []string{
		"Status: failed_stage",
		"Dispositivos já renderizados: rr1",
		"Último erro: erro simulado no leaf1",
		"- 04-render: falhou (",
	} {
		if !strings.Contains(status, sub) {
			t.Errorf("FormatStatus faltando %q:\n%s", sub, status)
		}
	}

	// ClearStage remove toda a pasta do stage.
	if err := store.ClearStage(StageRender); err != nil {
		t.Fatalf("ClearStage: %v", err)
	}
	afterClear, err := store.ListArtifacts(StageRender)
	if err != nil || len(afterClear) != 0 {
		t.Fatalf("ListArtifacts após ClearStage = (%v, %v), want empty", afterClear, err)
	}
}
