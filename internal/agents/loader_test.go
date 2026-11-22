package agents

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/Gabriel-Araujo/network_agent/internal/config"
)

func TestLoadRealBuilderFromMirror(t *testing.T) {
	restore := config.SetDir(t.TempDir())
	defer restore()

	ag, err := Load("builder")
	if err != nil {
		t.Fatalf("Load(builder) failed: %v", err)
	}

	if ag.Name != "builder" {
		t.Errorf("Agent.Name = %q, want builder", ag.Name)
	}

	wantSlugs := []string{"bgp", "ospf", "isis", "bfd"}
	if got := ag.TechPackSlugs(); !slices.Equal(got, wantSlugs) {
		t.Errorf("TechPackSlugs = %v, want %v", got, wantSlugs)
	}
	if !ag.HasTechPack("bgp") || ag.HasTechPack("rip") {
		t.Errorf("HasTechPack mismatch")
	}

	wantStages := []struct {
		num            int
		name           string
		executor       Executor
		checkpoint     string
		checkpointWhen string
		minInputs      int
		minOutputs     int
	}{
		{1, "01-intent", ExecutorLLM, "", "questions.md", 5, 2},
		{2, "02-evidence", ExecutorScript, "", "", 1, 1},
		{3, "03-plan", ExecutorLLM, "always", "", 9, 2},
		{4, "04-render", ExecutorLLM, "", "", 8, 3},
		{5, "05-validate", ExecutorScript, "", "", 1, 1},
		{6, "06-review", ExecutorLLM, "", "", 9, 1},
	}

	if len(ag.Stages) != len(wantStages) {
		t.Fatalf("len(Stages) = %d, want %d", len(ag.Stages), len(wantStages))
	}

	for i, w := range wantStages {
		st := ag.Stages[i]
		if st.Number != w.num || st.Name != w.name {
			t.Errorf("stage[%d] = (%d, %q), want (%d, %q)", i, st.Number, st.Name, w.num, w.name)
		}
		if st.Meta.Executor != w.executor {
			t.Errorf("stage %s executor = %q, want %q", st.Name, st.Meta.Executor, w.executor)
		}
		if st.Meta.Checkpoint != w.checkpoint {
			t.Errorf("stage %s checkpoint = %q, want %q", st.Name, st.Meta.Checkpoint, w.checkpoint)
		}
		if st.Meta.CheckpointWhen != w.checkpointWhen {
			t.Errorf("stage %s checkpoint_when = %q, want %q", st.Name, st.Meta.CheckpointWhen, w.checkpointWhen)
		}
		if len(st.Inputs) != w.minInputs {
			t.Errorf("stage %s inputs = %d, want %d", st.Name, len(st.Inputs), w.minInputs)
		}
		if len(st.Outputs) != w.minOutputs {
			t.Errorf("stage %s outputs = %d, want %d", st.Name, len(st.Outputs), w.minOutputs)
		}
	}

	// Confere que o pipe escapado em 04-render Outputs (`<daemon>=yes\|no`) foi preservado.
	render, ok := ag.StageByName("04-render")
	if !ok {
		t.Fatal("04-render missing")
	}
	if len(render.Outputs) < 2 || render.Outputs[1].Location != "daemons" {
		t.Fatalf("04-render outputs[1] = %+v", render.Outputs)
	}
	if render.Outputs[1].Format != "Only when the plan called for it (`<daemon>=yes|no`)" {
		t.Errorf("04-render daemons Format = %q", render.Outputs[1].Format)
	}
}

func TestLoadFromDirNormalizesCRLFAndSortsNumerically(t *testing.T) {
	root := t.TempDir()
	agentDir := filepath.Join(root, "demo")
	writeFixture(t, filepath.Join(agentDir, "CONTEXT.md"), "# Demo\r\n\r\n## Tech Pack Selection\r\n\r\n| Slug | Covers |\r\n|------|--------|\r\n| `bgp` | BGP |\r\n")

	stage2 := "---\r\nname: 02-second\r\nexecutor: script\r\ndescription: Second stage.\r\n---\r\n\r\n# Second\r\n\r\n## Inputs\r\n\r\n| Source | File/Location | Section/Scope | Why |\r\n|--------|---------------|---------------|-----|\r\n| Previous stage | `../01-first/out.json` | Read by the script | Input |\r\n\r\n## Outputs\r\n\r\n| Artifact | Location | Format |\r\n|----------|----------|--------|\r\n| Out | `done.json` | JSON |\r\n"
	stage1 := "---\r\nname: 01-first\r\nexecutor: llm\r\ndescription: First stage.\r\n---\r\n\r\n# First\r\n\r\n## Inputs\r\n\r\n| Source | File/Location | Section/Scope | Why |\r\n|--------|---------------|---------------|-----|\r\n| User | Current turn | Full text | Request |\r\n\r\n## Outputs\r\n\r\n| Artifact | Location | Format |\r\n|----------|----------|--------|\r\n| Out | `out.json` | JSON |\r\n"

	writeFixture(t, filepath.Join(agentDir, "stages", "02-second", "CONTEXT.md"), stage2)
	writeFixture(t, filepath.Join(agentDir, "stages", "01-first", "CONTEXT.md"), stage1)

	ag, err := LoadFromDir(agentDir, root)
	if err != nil {
		t.Fatalf("LoadFromDir failed: %v", err)
	}
	if len(ag.Stages) != 2 || ag.Stages[0].Name != "01-first" || ag.Stages[1].Name != "02-second" {
		t.Fatalf("unexpected stage ordering: %+v", ag.Stages)
	}
}

func TestLoadFromDirRejectsInvalidContracts(t *testing.T) {
	cases := []struct {
		name     string
		contract string
		wantErr  error
	}{
		{
			name: "invalid source",
			contract: `---
name: 01-stage
executor: llm
description: Test.
---
## Inputs
| Source | File/Location | Section/Scope | Why |
|--------|---------------|---------------|-----|
| UnknownSource | file.md | Full file | Bad |

## Outputs
| Artifact | Location | Format |
|----------|----------|--------|
| Out | out.md | MD |
`,
			wantErr: ErrInvalidSource,
		},
		{
			name: "invalid scope",
			contract: `---
name: 01-stage
executor: llm
description: Test.
---
## Inputs
| Source | File/Location | Section/Scope | Why |
|--------|---------------|---------------|-----|
| Shared | file.md | Only the intro paragraph | Bad |

## Outputs
| Artifact | Location | Format |
|----------|----------|--------|
| Out | out.md | MD |
`,
			wantErr: ErrInvalidScope,
		},
		{
			name: "invalid executor",
			contract: `---
name: 01-stage
executor: bash
description: Test.
---
## Inputs
| Source | File/Location | Section/Scope | Why |
|--------|---------------|---------------|-----|
| User | Current turn | Full text | Req |

## Outputs
| Artifact | Location | Format |
|----------|----------|--------|
| Out | out.md | MD |
`,
			wantErr: ErrInvalidContract,
		},
		{
			name: "read by script on llm stage",
			contract: `---
name: 01-stage
executor: llm
description: Test.
---
## Inputs
| Source | File/Location | Section/Scope | Why |
|--------|---------------|---------------|-----|
| Previous stage | ../00-prev/a.json | Read by the script | Bad |

## Outputs
| Artifact | Location | Format |
|----------|----------|--------|
| Out | out.md | MD |
`,
			wantErr: ErrInvalidContract,
		},
		{
			name: "user source with non full-text scope",
			contract: `---
name: 01-stage
executor: llm
description: Test.
---
## Inputs
| Source | File/Location | Section/Scope | Why |
|--------|---------------|---------------|-----|
| User | Current turn | Full file | Bad |

## Outputs
| Artifact | Location | Format |
|----------|----------|--------|
| Out | out.md | MD |
`,
			wantErr: ErrInvalidContract,
		},
		{
			name: "mismatched stage name",
			contract: `---
name: 99-other
executor: llm
description: Test.
---
## Inputs
| Source | File/Location | Section/Scope | Why |
|--------|---------------|---------------|-----|
| User | Current turn | Full text | Req |

## Outputs
| Artifact | Location | Format |
|----------|----------|--------|
| Out | out.md | MD |
`,
			wantErr: ErrInvalidContract,
		},
		{
			name: "output path traversal",
			contract: `---
name: 01-stage
executor: llm
description: Test.
---
## Inputs
| Source | File/Location | Section/Scope | Why |
|--------|---------------|---------------|-----|
| User | Current turn | Full text | Req |

## Outputs
| Artifact | Location | Format |
|----------|----------|--------|
| Out | ../escape.md | MD |
`,
			wantErr: ErrInvalidContract,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			agentDir := filepath.Join(root, "demo")
			writeFixture(t, filepath.Join(agentDir, "CONTEXT.md"), "# Demo\n")
			writeFixture(t, filepath.Join(agentDir, "stages", "01-stage", "CONTEXT.md"), tc.contract)

			_, err := LoadFromDir(agentDir, root)
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("LoadFromDir error = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func writeFixture(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}
