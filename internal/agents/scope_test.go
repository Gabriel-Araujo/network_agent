package agents

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestParseSource(t *testing.T) {
	valid := map[string]struct {
		want  Source
		layer int
	}{
		"Shared":         {SourceShared, 3},
		"Tech pack":      {SourceTechPack, 3},
		"Reference":      {SourceReference, 3},
		"Previous stage": {SourcePreviousStage, 4},
		"Retry only":     {SourceRetryOnly, 4},
		"Resume only":    {SourceResumeOnly, 4},
		"User":           {SourceUser, 4},
		"  Shared  ":     {SourceShared, 3},
	}
	for raw, tc := range valid {
		got, err := ParseSource(raw)
		if err != nil {
			t.Errorf("ParseSource(%q) unexpected error: %v", raw, err)
			continue
		}
		if got != tc.want || got.Layer() != tc.layer {
			t.Errorf("ParseSource(%q) = (%q, layer %d), want (%q, layer %d)", raw, got, got.Layer(), tc.want, tc.layer)
		}
	}

	invalid := []string{"", "shared", "TECH PACK", "Workspace", "Agent", "Previous", "Retry", "Resume", "System"}
	for _, raw := range invalid {
		if _, err := ParseSource(raw); !errors.Is(err, ErrInvalidSource) {
			t.Errorf("ParseSource(%q) error = %v, want ErrInvalidSource", raw, err)
		}
	}
}

func TestParseScope(t *testing.T) {
	t.Run("valid", func(t *testing.T) {
		cases := []struct {
			raw      string
			kind     ScopeKind
			headings []string
			field    string
			refPath  string
		}{
			{raw: "Full file", kind: ScopeFullFile},
			{raw: "Full text", kind: ScopeFullText},
			{raw: "All files", kind: ScopeAllFiles},
			{raw: "Titles only", kind: ScopeTitlesOnly},
			{raw: "Read by the script", kind: ScopeReadByScript},
			{raw: "Named in ../03-plan/example.md", kind: ScopeNamedIn, refPath: "../03-plan/example.md"},
			{raw: "Named in `../03-plan/example.md`", kind: ScopeNamedIn, refPath: "../03-plan/example.md"},
			{raw: `"Verification Commands"`, kind: ScopeHeadings, headings: []string{"Verification Commands"}},
			{raw: `"Daemons" and "Vocabulary"`, kind: ScopeHeadings, headings: []string{"Daemons", "Vocabulary"}},
			{raw: `"Rules for every configuration" and "Shared objects" and "Warnings"`, kind: ScopeHeadings, headings: []string{"Rules for every configuration", "Shared objects", "Warnings"}},
			{raw: `"A", "B" and "C"`, kind: ScopeHeadings, headings: []string{"A", "B", "C"}},
			{raw: `"A", "B", and "C"`, kind: ScopeHeadings, headings: []string{"A", "B", "C"}},
			{raw: "`assumptions`", kind: ScopeJSONField, field: "assumptions"},
			{raw: "`findings[]`", kind: ScopeJSONField, field: "findings"},
			{raw: "`degraded`", kind: ScopeJSONField, field: "degraded"},
		}
		for _, tc := range cases {
			got, err := ParseScope(tc.raw)
			if err != nil {
				t.Errorf("ParseScope(%q) unexpected error: %v", tc.raw, err)
				continue
			}
			if got.Kind != tc.kind {
				t.Errorf("ParseScope(%q).Kind = %q, want %q", tc.raw, got.Kind, tc.kind)
			}
			if !slices.Equal(got.Headings, tc.headings) {
				t.Errorf("ParseScope(%q).Headings = %v, want %v", tc.raw, got.Headings, tc.headings)
			}
			if got.Field != tc.field {
				t.Errorf("ParseScope(%q).Field = %q, want %q", tc.raw, got.Field, tc.field)
			}
			if got.RefPath != tc.refPath {
				t.Errorf("ParseScope(%q).RefPath = %q, want %q", tc.raw, got.RefPath, tc.refPath)
			}
		}
	})

	t.Run("invalid", func(t *testing.T) {
		bad := []string{
			"",
			"   ",
			"full file",
			"Some prose scope",
			"Named in",
			"Named in ",
			"Named in ``",
			"Named in `../a.md",
			"Named in ../a.md extra",
			`""`,
			`"A" or "B"`,
			`"A" and`,
			`"Unclosed`,
			`"A" "B"`,
			"``",
			"`[]`",
			"`bad field`",
			"`a` and `b`",
			"findings[]",
		}
		for _, raw := range bad {
			if got, err := ParseScope(raw); !errors.Is(err, ErrInvalidScope) {
				t.Errorf("ParseScope(%q) = (%+v, %v), want ErrInvalidScope", raw, got, err)
			}
		}
	})
}

func TestExtractMarkdownSections(t *testing.T) {
	doc := "# Top\r\n\r\nIntro.\r\n\r\n## Shared objects\r\n\r\nBody of shared.\r\n\r\n```sh\r\n## Fake heading inside fence\r\n```\r\n\r\n### Secrets\r\n\r\nNever write secrets.\r\n\r\n## Warnings\r\n\r\nEmit ! WARNING: lines.\r\n"

	got, err := ExtractMarkdownSections(doc, []string{"Shared objects", "Warnings"})
	if err != nil {
		t.Fatalf("ExtractMarkdownSections error: %v", err)
	}
	if !strings.Contains(got, "### Secrets\n\nNever write secrets.") {
		t.Errorf("expected subheading ### Secrets inside Shared objects:\n%s", got)
	}
	if !strings.Contains(got, "## Fake heading inside fence") {
		t.Errorf("expected fenced block content preserved:\n%s", got)
	}
	if !strings.Contains(got, "## Warnings\n\nEmit ! WARNING: lines.") {
		t.Errorf("expected Warnings section:\n%s", got)
	}
	if strings.Contains(got, "# Top") {
		t.Errorf("unexpected content outside requested sections:\n%s", got)
	}

	if _, err := ExtractMarkdownSections(doc, []string{"Shared objects", "Does Not Exist"}); !errors.Is(err, ErrHeadingNotFound) {
		t.Errorf("missing heading error = %v, want ErrHeadingNotFound", err)
	}
	if _, err := ExtractMarkdownSections(doc, []string{"Fake heading inside fence"}); !errors.Is(err, ErrHeadingNotFound) {
		t.Errorf("heading inside fence should not match: err = %v", err)
	}
}

func TestExtractJSONField(t *testing.T) {
	raw := []byte(`{"degraded": true, "findings": [{"rule": "r1"}], "reason": "no podman"}`)

	got, err := ExtractJSONField(raw, "degraded")
	if err != nil {
		t.Fatalf("ExtractJSONField(degraded) error: %v", err)
	}
	if !strings.Contains(got, `"degraded": true`) {
		t.Errorf("expected named JSON object, got:\n%s", got)
	}

	gotArr, err := ExtractJSONField(raw, "findings")
	if err != nil {
		t.Fatalf("ExtractJSONField(findings) error: %v", err)
	}
	if !strings.Contains(gotArr, `"findings": [`) {
		t.Errorf("expected named findings array, got:\n%s", gotArr)
	}

	if _, err := ExtractJSONField(raw, "missing"); !errors.Is(err, ErrJSONFieldNotFound) {
		t.Errorf("missing field error = %v, want ErrJSONFieldNotFound", err)
	}
	if _, err := ExtractJSONField([]byte(`[1, 2, 3]`), "degraded"); err == nil {
		t.Errorf("expected error for non-object JSON")
	}
}

func TestParseNamedArtifact(t *testing.T) {
	cases := []struct {
		in   string
		name string
		ok   bool
	}{
		{"ebgp-peer.md\nwhy: matches eBGP edge\n", "ebgp-peer.md", true},
		{"\r\n`ospf-p2p-core.md`\r\nwhy: p2p core\r\n", "ospf-p2p-core.md", true},
		{"none\nwhy: nothing fits\n", "", false},
		{"NONE\nwhy: custom shape\n", "", false},
		{"why: no example fits\n", "", false},
		{"   \n\t\n", "", false},
		{"", "", false},
	}
	for _, tc := range cases {
		got, ok := ParseNamedArtifact(tc.in)
		if got != tc.name || ok != tc.ok {
			t.Errorf("ParseNamedArtifact(%q) = (%q, %v), want (%q, %v)", tc.in, got, ok, tc.name, tc.ok)
		}
	}
}
