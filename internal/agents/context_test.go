package agents

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Gabriel-Araujo/network_agent/internal/config"
	"github.com/Gabriel-Araujo/network_agent/internal/frr/validate"
)

func TestAssembleRealBuilderAllStages(t *testing.T) {
	restore := config.SetDir(t.TempDir())
	defer restore()

	ag, err := Load("builder")
	if err != nil {
		t.Fatalf("Load(builder): %v", err)
	}
	run, err := OpenRunStore("builder")
	if err != nil {
		t.Fatalf("OpenRunStore: %v", err)
	}

	// Prepara artefatos simulados na Run tree.
	_, _ = run.WriteArtifact("01-intent", "brief.json", []byte(`{"objective":"eBGP edge","devices":[],"sessions":[],"known_facts":[],"assumptions":["FRR version unknown"]}`))
	_, _ = run.WriteArtifact("01-intent", "questions.md", []byte("What is the peer AS?\nwhy: needed for remote-as"))
	_, _ = run.WriteArtifact("02-evidence", "evidence.json", []byte(`{"chunks":[],"degraded":true,"reason":"db offline"}`))
	_, _ = run.WriteArtifact("03-plan", "plan.md", []byte("## Files touched\nfrr.conf\n## Daemons\nbgpd\n## Blocks\nBGP\n## Security posture\nOK\n## Performance posture\nOK\n## Rollback\nReload\n## Version notes\nUnknown\n"))
	_, _ = run.WriteArtifact("03-plan", "example.md", []byte("ebgp-peer.md\nwhy: single eBGP upstream"))
	_, _ = run.WriteArtifact("04-render", "frr.conf", []byte("frr defaults traditional\n!\n"))
	_, _ = run.WriteArtifact("05-validate", "report.json", []byte(`{"pass":false,"mode":"static","degraded":true,"reason":"no podman","round_trip":1,"findings":[{"severity":"error","file":"frr.conf","line":1,"rule":"static.test","message":"bad"}]}`))

	// Stage 01-intent: turno inicial (Resume=false) não carrega brief.json/questions.md.
	ctx01, err := ag.AssembleStageContext("01-intent", AssembleOptions{
		Tech:     "bgp",
		Run:      run,
		UserTurn: "Configure eBGP on R1",
		Resume:   false,
	})
	if err != nil {
		t.Fatalf("01-intent initial: %v", err)
	}
	if !strings.Contains(ctx01.SystemPrompt, "# Execution Rules") || !strings.Contains(ctx01.SystemPrompt, "# BGP") {
		t.Errorf("01-intent SystemPrompt missing Layer 3 inputs")
	}
	if !strings.Contains(ctx01.UserPrompt, "Configure eBGP on R1") {
		t.Errorf("01-intent UserPrompt missing UserTurn")
	}
	if strings.Contains(ctx01.UserPrompt, "What is the peer AS?") {
		t.Errorf("01-intent initial pass should NOT include Resume only inputs")
	}

	// Stage 01-intent: retomada (Resume=true) carrega brief.json e questions.md.
	ctx01Res, err := ag.AssembleStageContext("01-intent", AssembleOptions{
		Tech:     "bgp",
		Run:      run,
		UserTurn: "Peer AS is 65200",
		Resume:   true,
	})
	if err != nil {
		t.Fatalf("01-intent resume: %v", err)
	}
	if !strings.Contains(ctx01Res.UserPrompt, `"objective":"eBGP edge"`) || !strings.Contains(ctx01Res.UserPrompt, "What is the peer AS?") || !strings.Contains(ctx01Res.UserPrompt, "Peer AS is 65200") {
		t.Errorf("01-intent resume missing Resume only artifacts or UserTurn:\n%s", ctx01Res.UserPrompt)
	}

	// Stage 02-evidence: script stage ignora Read by the script.
	ctx02, err := ag.AssembleStageContext("02-evidence", AssembleOptions{Tech: "bgp", Run: run})
	if err != nil {
		t.Fatalf("02-evidence: %v", err)
	}
	if ctx02.UserPrompt != "" {
		t.Errorf("02-evidence UserPrompt should be empty for Read by the script, got %q", ctx02.UserPrompt)
	}

	// Stage 03-plan: inicial (extrai Daemons e Vocabulary, Titles only com - <filename>: <H1>, sem Resume only).
	ctx03, err := ag.AssembleStageContext("03-plan", AssembleOptions{Tech: "bgp", Run: run})
	if err != nil {
		t.Fatalf("03-plan initial: %v", err)
	}
	if !strings.Contains(ctx03.SystemPrompt, "## Daemons") || !strings.Contains(ctx03.SystemPrompt, "## Vocabulary") {
		t.Errorf("03-plan SystemPrompt missing extracted TECH.md sections")
	}
	if strings.Contains(ctx03.SystemPrompt, "## Verification Commands") {
		t.Errorf("03-plan SystemPrompt leaked unrequested section Verification Commands")
	}
	if !strings.Contains(ctx03.SystemPrompt, "- ebgp-peer.md: ") {
		t.Errorf("03-plan Titles only missing '- ebgp-peer.md: <H1>':\n%s", ctx03.SystemPrompt)
	}
	if strings.Contains(ctx03.UserPrompt, "Resume only") {
		t.Errorf("03-plan initial should not include Resume only")
	}

	// Stage 03-plan: revisão (Resume=true + UserTurn).
	ctx03Rev, err := ag.AssembleStageContext("03-plan", AssembleOptions{
		Tech:     "bgp",
		Run:      run,
		Resume:   true,
		UserTurn: "Adicione BFD na sessão",
	})
	if err != nil {
		t.Fatalf("03-plan revise: %v", err)
	}
	if !strings.Contains(ctx03Rev.UserPrompt, "Adicione BFD na sessão") || !strings.Contains(ctx03Rev.UserPrompt, "ebgp-peer.md") {
		t.Errorf("03-plan revise missing previous plan/example or feedback:\n%s", ctx03Rev.UserPrompt)
	}

	// Stage 04-render: primeira passagem (Retry=false) carrega SKILL.md (com ### Secrets), syntax.md e exemplo nomeado; omite Retry only.
	ctx04, err := ag.AssembleStageContext("04-render", AssembleOptions{Tech: "bgp", Run: run, Retry: false})
	if err != nil {
		t.Fatalf("04-render initial: %v", err)
	}
	for _, want := range []string{"## Rules for every configuration", "## Shared objects", "### Secrets", "## Warnings", "ebgp-peer.md"} {
		if !strings.Contains(ctx04.SystemPrompt, want) {
			t.Errorf("04-render SystemPrompt missing %q", want)
		}
	}
	if strings.Contains(ctx04.UserPrompt, "static.test") || strings.Contains(ctx04.UserPrompt, "frr defaults traditional") {
		t.Errorf("04-render initial should not include Retry only inputs")
	}

	// Stage 04-render: passagem de retry (Retry=true) carrega ../04-render/ e findings[] nomeado.
	ctx04Retry, err := ag.AssembleStageContext("04-render", AssembleOptions{Tech: "bgp", Run: run, Retry: true})
	if err != nil {
		t.Fatalf("04-render retry: %v", err)
	}
	if !strings.Contains(ctx04Retry.UserPrompt, "### frr.conf") || !strings.Contains(ctx04Retry.UserPrompt, `"findings": [`) {
		t.Errorf("04-render retry missing previous artifacts or named findings:\n%s", ctx04Retry.UserPrompt)
	}

	// Stage 05-validate: script stage.
	if _, err := ag.AssembleStageContext("05-validate", AssembleOptions{Tech: "bgp", Run: run}); err != nil {
		t.Fatalf("05-validate: %v", err)
	}

	// Stage 06-review: verifica TECH.md Verification Commands + campos JSON nomeados (assumptions, degraded) + report.json e plan.md completos.
	ctx06, err := ag.AssembleStageContext("06-review", AssembleOptions{Tech: "bgp", Run: run})
	if err != nil {
		t.Fatalf("06-review: %v", err)
	}
	if !strings.Contains(ctx06.SystemPrompt, "## Verification Commands") {
		t.Errorf("06-review SystemPrompt missing Verification Commands")
	}
	for _, want := range []string{
		"### frr.conf",
		`"mode":"static"`,
		`"assumptions": [`,
		`"degraded": true`,
		"## Rollback",
	} {
		if !strings.Contains(ctx06.UserPrompt, want) {
			t.Errorf("06-review UserPrompt missing %q:\n%s", want, ctx06.UserPrompt)
		}
	}

	// Garante que todos os 4 Tech packs instalados (bgp, ospf, isis, bfd) montam 01-intent, 03-plan e 06-review sem erro.
	for _, tech := range []string{"bgp", "ospf", "isis", "bfd"} {
		for _, stage := range []string{"01-intent", "03-plan", "06-review"} {
			if _, err := ag.AssembleStageContext(stage, AssembleOptions{Tech: tech, Run: run, UserTurn: "test"}); err != nil {
				t.Errorf("AssembleStageContext(%s, tech=%s) failed: %v", stage, tech, err)
			}
		}
	}
}

func TestAssembleNamedInCasesAndErrors(t *testing.T) {
	restore := config.SetDir(t.TempDir())
	defer restore()

	ag, err := Load("builder")
	if err != nil {
		t.Fatalf("Load(builder): %v", err)
	}
	run, err := OpenRunStore("builder")
	if err != nil {
		t.Fatalf("OpenRunStore: %v", err)
	}
	_, _ = run.WriteArtifact("01-intent", "brief.json", []byte(`{"objective":"OSPF","devices":[],"sessions":[],"known_facts":[],"assumptions":[]}`))
	_, _ = run.WriteArtifact("02-evidence", "evidence.json", []byte(`{"chunks":[],"degraded":false,"reason":""}`))
	_, _ = run.WriteArtifact("03-plan", "plan.md", []byte("## Blocks\nOSPF\n"))

	// 1. example.md ausente -> nenhuma seleção (sem erro).
	ctx, err := ag.AssembleStageContext("04-render", AssembleOptions{Tech: "ospf", Run: run})
	if err != nil {
		t.Fatalf("missing example.md should not error: %v", err)
	}
	if !hasSkippedNamedIn(ctx.SystemInputs) {
		t.Errorf("expected Named in input to be marked Skipped when example.md is missing")
	}

	// 2. example.md = "none" -> nenhuma seleção (sem erro).
	_, _ = run.WriteArtifact("03-plan", "example.md", []byte("none\nwhy: custom topology\n"))
	ctx, err = ag.AssembleStageContext("04-render", AssembleOptions{Tech: "ospf", Run: run})
	if err != nil {
		t.Fatalf("example.md=none should not error: %v", err)
	}
	if !hasSkippedNamedIn(ctx.SystemInputs) {
		t.Errorf("expected Named in input to be marked Skipped for none")
	}

	// 3. example.md com arquivo inexistente -> erro listando nomes válidos.
	_, _ = run.WriteArtifact("03-plan", "example.md", []byte("nonexistent.md\nwhy: bad\n"))
	_, err = ag.AssembleStageContext("04-render", AssembleOptions{Tech: "ospf", Run: run})
	if !errors.Is(err, ErrInvalidNamedSelection) {
		t.Fatalf("nonexistent example err = %v, want ErrInvalidNamedSelection", err)
	}
	if !strings.Contains(err.Error(), "ospf-p2p-core.md") {
		t.Errorf("error should list valid example names, got: %v", err)
	}

	// 4. example.md tentando path traversal -> erro listando nomes válidos.
	_, _ = run.WriteArtifact("03-plan", "example.md", []byte("../syntax.md\nwhy: escape\n"))
	_, err = ag.AssembleStageContext("04-render", AssembleOptions{Tech: "ospf", Run: run})
	if !errors.Is(err, ErrInvalidNamedSelection) {
		t.Fatalf("traversal example err = %v, want ErrInvalidNamedSelection", err)
	}
	if !strings.Contains(err.Error(), "ospf-p2p-core.md") {
		t.Errorf("traversal error should list valid example names, got: %v", err)
	}
}

func TestAssembleErrorsPathTraversalMissingHeadingAndBadTech(t *testing.T) {
	root := t.TempDir()
	agentsRoot := filepath.Join(root, "agents")
	agentDir := filepath.Join(agentsRoot, "demo")
	writeFixture(t, filepath.Join(agentDir, "CONTEXT.md"), "# Demo\n")
	writeFixture(t, filepath.Join(agentDir, "shared", "doc.md"), "# Doc\n\n## Exists\n\nHello.\n")
	writeFixture(t, filepath.Join(root, "secret.txt"), "top-secret")

	t.Run("layer 3 path traversal", func(t *testing.T) {
		writeFixture(t, filepath.Join(agentDir, "stages", "01-test", "CONTEXT.md"), `---
name: 01-test
executor: llm
description: Traversal test.
---
## Inputs
| Source | File/Location | Section/Scope | Why |
|--------|---------------|---------------|-----|
| Shared | ../../../../secret.txt | Full file | Escape |

## Outputs
| Artifact | Location | Format |
|----------|----------|--------|
| Out | out.md | MD |
`)
		ag, err := LoadFromDir(agentDir, agentsRoot)
		if err != nil {
			t.Fatalf("LoadFromDir: %v", err)
		}
		_, err = ag.AssembleStageContext("01-test", AssembleOptions{Run: NewRunStore(filepath.Join(root, "run"))})
		if !errors.Is(err, ErrPathEscape) {
			t.Errorf("Layer 3 traversal err = %v, want ErrPathEscape", err)
		}
	})

	t.Run("layer 4 path traversal", func(t *testing.T) {
		writeFixture(t, filepath.Join(agentDir, "stages", "01-test", "CONTEXT.md"), `---
name: 01-test
executor: llm
description: Layer 4 traversal.
---
## Inputs
| Source | File/Location | Section/Scope | Why |
|--------|---------------|---------------|-----|
| Previous stage | ../../secret.txt | Full file | Escape |

## Outputs
| Artifact | Location | Format |
|----------|----------|--------|
| Out | out.md | MD |
`)
		ag, err := LoadFromDir(agentDir, agentsRoot)
		if err != nil {
			t.Fatalf("LoadFromDir: %v", err)
		}
		_, err = ag.AssembleStageContext("01-test", AssembleOptions{Run: NewRunStore(filepath.Join(root, "run"))})
		if !errors.Is(err, ErrPathEscape) {
			t.Errorf("Layer 4 traversal err = %v, want ErrPathEscape", err)
		}
	})

	t.Run("missing heading fails explicitly", func(t *testing.T) {
		writeFixture(t, filepath.Join(agentDir, "stages", "01-test", "CONTEXT.md"), `---
name: 01-test
executor: llm
description: Missing heading test.
---
## Inputs
| Source | File/Location | Section/Scope | Why |
|--------|---------------|---------------|-----|
| Shared | ../../shared/doc.md | "Exists" and "Missing" | Need both |

## Outputs
| Artifact | Location | Format |
|----------|----------|--------|
| Out | out.md | MD |
`)
		ag, err := LoadFromDir(agentDir, agentsRoot)
		if err != nil {
			t.Fatalf("LoadFromDir: %v", err)
		}
		_, err = ag.AssembleStageContext("01-test", AssembleOptions{Run: NewRunStore(filepath.Join(root, "run"))})
		if !errors.Is(err, ErrHeadingNotFound) {
			t.Errorf("missing heading err = %v, want ErrHeadingNotFound", err)
		}
	})

	t.Run("invalid tech placeholder rejected", func(t *testing.T) {
		writeFixture(t, filepath.Join(agentDir, "stages", "01-test", "CONTEXT.md"), `---
name: 01-test
executor: llm
description: Bad tech test.
---
## Inputs
| Source | File/Location | Section/Scope | Why |
|--------|---------------|---------------|-----|
| Tech pack | ../../shared/{{TECH}}.md | Full file | Tech |

## Outputs
| Artifact | Location | Format |
|----------|----------|--------|
| Out | out.md | MD |
`)
		ag, err := LoadFromDir(agentDir, agentsRoot)
		if err != nil {
			t.Fatalf("LoadFromDir: %v", err)
		}
		if _, err := ag.AssembleStageContext("01-test", AssembleOptions{Tech: ""}); err == nil {
			t.Errorf("expected error for empty {{TECH}}")
		}
		if _, err := ag.AssembleStageContext("01-test", AssembleOptions{Tech: "../secret"}); err == nil {
			t.Errorf("expected error for traversal {{TECH}}")
		}
	})
}

func hasSkippedNamedIn(inputs []ResolvedInput) bool {
	for _, in := range inputs {
		if in.Spec.Scope.Kind == ScopeNamedIn && in.Skipped {
			return true
		}
	}
	return false
}

func TestAssembleStageContextRetryLineNumbersAndMultiDevice(t *testing.T) {
	restore := config.SetDir(t.TempDir())
	defer restore()

	ag, err := Load("builder")
	if err != nil {
		t.Fatalf("Load(builder): %v", err)
	}
	run := NewRunStore(filepath.Join(t.TempDir(), "runs", "builder"))
	_, _ = run.WriteArtifact(StageIntent, "brief.json", []byte(`{"objective":"multi","devices":[],"sessions":[],"known_facts":[],"assumptions":[]}`))
	_, _ = run.WriteArtifact(StageEvidence, "evidence.json", []byte(`{"chunks":[],"degraded":false}`))
	_, _ = run.WriteArtifact(StagePlan, "plan.md", []byte("## Files touched\n- rr/frr.conf\n- c1/frr.conf\n"))
	_, _ = run.WriteArtifact(StagePlan, "example.md", []byte("ibgp-route-reflector.md\nwhy: test\n"))
	_, _ = run.WriteArtifact(StageValidate, "report.json", []byte(`{"pass":false,"findings":[{"file":"c1/frr.conf","line":2,"message":"err"}]}`))
	if err := run.ReplaceStageArtifacts(StageRender, map[string][]byte{
		"rr/frr.conf": []byte("frr defaults traditional\nhostname rr\n"),
		"c1/frr.conf": []byte("frr defaults traditional\nhostname c1\n"),
	}); err != nil {
		t.Fatalf("ReplaceStageArtifacts: %v", err)
	}

	// Em retry de 04-render, os arquivos anteriores devem vir numerados por linha (1-based).
	retryCtx, err := ag.AssembleStageContext(StageRender, AssembleOptions{
		Tech:  "bgp",
		Run:   run,
		Retry: true,
	})
	if err != nil {
		t.Fatalf("AssembleStageContext(04-render retry): %v", err)
	}
	for _, want := range []string{"### rr/frr.conf", "### c1/frr.conf", "   1 | frr defaults traditional", "   2 | hostname c1"} {
		if !strings.Contains(retryCtx.UserPrompt, want) {
			t.Errorf("04-render retry UserPrompt missing %q:\n%s", want, retryCtx.UserPrompt)
		}
	}

	// Em 06-review, os mesmos arquivos <device>/frr.conf devem ser lidos SEM prefixo de linha.
	reviewCtx, err := ag.AssembleStageContext(StageReview, AssembleOptions{
		Tech: "bgp",
		Run:  run,
	})
	if err != nil {
		t.Fatalf("AssembleStageContext(06-review): %v", err)
	}
	for _, want := range []string{"### rr/frr.conf", "### c1/frr.conf", "hostname rr", "hostname c1"} {
		if !strings.Contains(reviewCtx.UserPrompt, want) {
			t.Errorf("06-review UserPrompt missing %q:\n%s", want, reviewCtx.UserPrompt)
		}
	}
	if strings.Contains(reviewCtx.UserPrompt, "   1 | frr defaults traditional") {
		t.Errorf("06-review UserPrompt não deve conter prefixos de número de linha")
	}
}

func TestValidateNamedSelectionToleratesOmittedExtAndExamplesPrefix(t *testing.T) {
	dir := t.TempDir()
	writeFixture(t, filepath.Join(dir, "multihoming-traffic-engineering.md"), "# Example\n")
	writeFixture(t, filepath.Join(dir, "ebgp-peer.md"), "# Peer\n")

	for _, tc := range []struct {
		in   string
		want string
	}{
		{"multihoming-traffic-engineering\nwhy: omitted .md", "multihoming-traffic-engineering.md"},
		{"references/bgp/examples/multihoming-traffic-engineering.md\nwhy: full path from TECH.md", "multihoming-traffic-engineering.md"},
		{"examples/ebgp-peer\nwhy: prefix and omitted .md", "ebgp-peer.md"},
	} {
		got, ok, err := ValidateNamedSelection(dir, tc.in)
		if err != nil || !ok || got != tc.want {
			t.Errorf("ValidateNamedSelection(%q) = (%q, %v, %v), want (%q, true, nil)", tc.in, got, ok, err, tc.want)
		}
	}

	// Path traversal continua estritamente bloqueado.
	for _, bad := range []string{"../ebgp-peer.md\nwhy: escape", "references/../ebgp-peer.md\nwhy: escape", "/etc/passwd\nwhy: abs"} {
		if _, _, err := ValidateNamedSelection(dir, bad); !errors.Is(err, ErrInvalidNamedSelection) {
			t.Errorf("ValidateNamedSelection(%q) err = %v, want ErrInvalidNamedSelection", bad, err)
		}
	}
}

func TestAssembleRenderDeviceContextAndSlicePlan(t *testing.T) {
	restore := config.SetDir(t.TempDir())
	defer restore()

	ag, err := Load("builder")
	if err != nil {
		t.Fatalf("Load(builder): %v", err)
	}
	renderStage, ok := ag.StageByName(StageRender)
	if !ok {
		t.Fatal("04-render stage not found")
	}

	run := NewRunStore(filepath.Join(t.TempDir(), "runs", "builder"))
	evidencePayload := `{"chunks":[{"id":"c1","content":"BGP RFC 4271"}],"degraded":false}`
	multiPlan := strings.Join([]string{
		"## Files touched",
		"- `rr1/frr.conf` — RR1 config",
		"- `rr1/daemons` — enable bfdd on RR1",
		"- `leaf1/frr.conf` — LEAF1 config",
		"",
		"## Daemons",
		"RR1: zebra, bgpd, bfdd. LEAF1: zebra, bgpd.",
		"",
		"## Blocks",
		"Política compartilhada AS 65001.",
		"",
		"### rr1/frr.conf",
		"- RR1 router-id 10.0.0.1 e eBGP Transit-A.",
		"",
		"### leaf1/frr.conf",
		"- LEAF1 router-id 10.0.0.3 e iBGP para RR1.",
		"",
		"## Security posture",
		"Sem regressão.",
		"",
		"## Performance posture",
		"BFD em RR1.",
		"",
		"## Rollback",
		"Restaurar backup e executar frr-reload.py.",
		"",
		"## Version notes",
		"ASSUMPTION: FRR version unknown.",
	}, "\n")

	briefPayload := `{"objective":"multi","devices":[{"label":"RR1","managed":true}],"known_facts":["AS 65001","LEAF1 10.0.0.3"]}`
	_, _ = run.WriteArtifact(StageIntent, "brief.json", []byte(briefPayload))
	_, _ = run.WriteArtifact(StageEvidence, "evidence.json", []byte(evidencePayload))
	_, _ = run.WriteArtifact(StagePlan, "plan.md", []byte(multiPlan))
	_, _ = run.WriteArtifact(StagePlan, "example.md", []byte("ibgp-route-reflector.md\nwhy: multi-router\n"))

	rr1Target := DeviceRenderTarget{Slug: "rr1", Files: []string{"frr.conf", "daemons"}}
	leaf1Target := DeviceRenderTarget{Slug: "leaf1", Files: []string{"frr.conf"}}

	ctxRR1, err := AssembleRenderDeviceContext(ag, *renderStage, "bgp", run, rr1Target, true, nil, nil, "")
	if err != nil {
		t.Fatalf("AssembleRenderDeviceContext(rr1): %v", err)
	}
	ctxLeaf1, err := AssembleRenderDeviceContext(ag, *renderStage, "bgp", run, leaf1Target, true, nil, nil, "")
	if err != nil {
		t.Fatalf("AssembleRenderDeviceContext(leaf1): %v", err)
	}

	// 1. SystemPrompt 100% byte-a-byte idêntico entre dispositivos distintos.
	if ctxRR1.SystemPrompt != ctxLeaf1.SystemPrompt {
		t.Fatalf("SystemPrompt divergiu entre rr1 e leaf1 (quebra KV/prefix cache)")
	}
	if !strings.Contains(ctxRR1.SystemPrompt, "## Output Format (Walker Contract)") {
		t.Errorf("SystemPrompt sem bloco ## Output Format (Walker Contract)")
	}

	// 2. UserPrompt começa com o bloco evidence.json + brief.json idêntico byte-a-byte.
	wantPrefix := "## Previous stage: ../02-evidence/evidence.json\n\n" + evidencePayload +
		"\n\n---\n\n## Previous stage: ../01-intent/brief.json\n\n" + briefPayload
	if !strings.HasPrefix(ctxRR1.UserPrompt, wantPrefix) || !strings.HasPrefix(ctxLeaf1.UserPrompt, wantPrefix) {
		t.Fatalf("UserPrompt não começa com prefixo invariante de evidence.json + brief.json")
	}

	// 3. SlicePlanForDevice em multi-device isola apenas o roteador alvo, preserva intro e omite Rollback/Files touched.
	if !strings.Contains(ctxRR1.UserPrompt, "Política compartilhada AS 65001.") || !strings.Contains(ctxRR1.UserPrompt, "### rr1/frr.conf") {
		t.Errorf("ctxRR1 faltando intro compartilhada ou bloco rr1:\n%s", ctxRR1.UserPrompt)
	}
	if strings.Contains(ctxRR1.UserPrompt, "### leaf1/frr.conf") || strings.Contains(ctxRR1.UserPrompt, "## Rollback") || strings.Contains(ctxRR1.UserPrompt, "## Files touched") {
		t.Errorf("ctxRR1 vazou bloco de outro dispositivo, Rollback ou Files touched:\n%s", ctxRR1.UserPrompt)
	}
	if !strings.Contains(ctxLeaf1.UserPrompt, "### leaf1/frr.conf") || strings.Contains(ctxLeaf1.UserPrompt, "### rr1/frr.conf") {
		t.Errorf("ctxLeaf1 não isolou corretamente leaf1:\n%s", ctxLeaf1.UserPrompt)
	}

	// 4. Target Device proíbe explicitamente daemons/vtysh.conf quando fora de target.Files.
	if strings.Contains(ctxRR1.UserPrompt, "Do NOT emit `daemons`") {
		t.Errorf("ctxRR1 não deveria proibir daemons quando planejado")
	}
	if !strings.Contains(ctxRR1.UserPrompt, "Do NOT emit `vtysh.conf`") {
		t.Errorf("ctxRR1 deveria proibir vtysh.conf")
	}
	if !strings.Contains(ctxLeaf1.UserPrompt, "Do NOT emit `daemons`") || !strings.Contains(ctxLeaf1.UserPrompt, "Do NOT emit `vtysh.conf`") {
		t.Errorf("ctxLeaf1 deveria proibir daemons e vtysh.conf")
	}

	// 5. Single-device SlicePlanForDevice preserva plan.md completo omitindo apenas ## Rollback.
	singleSliced := SlicePlanForDevice("## Files touched\n- `frr.conf` — ok\n\n## Blocks\n- BGP\n\n## Rollback\nRestore\n\n## Version notes\nUnknown\n", "", false)
	if !strings.Contains(singleSliced, "## Files touched") || !strings.Contains(singleSliced, "## Version notes") || strings.Contains(singleSliced, "## Rollback") {
		t.Errorf("SlicePlanForDevice(single) inesperado:\n%s", singleSliced)
	}

	// 6. Retry only filtra artefatos nus do alvo (com números de linha) e findings do alvo.
	retryCtx, err := AssembleRenderDeviceContext(
		ag,
		*renderStage,
		"bgp",
		run,
		rr1Target,
		true,
		map[string]string{"frr.conf": "frr defaults traditional\nhostname RR1\n"},
		[]validate.Finding{{Severity: validate.SeverityError, File: "rr1/frr.conf", Line: 2, Rule: "static.test", Message: "bad line"}},
		"- Retry note",
	)
	if err != nil {
		t.Fatalf("AssembleRenderDeviceContext(retry): %v", err)
	}
	for _, want := range []string{"### frr.conf", "   1 | frr defaults traditional", `"rule": "static.test"`, "- Retry note"} {
		if !strings.Contains(retryCtx.UserPrompt, want) && !strings.Contains(retryCtx.SystemPrompt, want) {
			t.Errorf("retryCtx faltando %q", want)
		}
	}
}
