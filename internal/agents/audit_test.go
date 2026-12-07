package agents

import (
	"slices"
	"strings"
	"testing"

	"github.com/Gabriel-Araujo/network_agent/internal/config"
)

func TestAuditIntentStage(t *testing.T) {
	validBrief := `{
		"objective": "Configure eBGP on R1-EDGE with ISP",
		"devices": [
			{"label": "R1-EDGE", "role": "edge", "platform": "FRR", "managed": true, "daemons": ["zebra", "bgpd"]},
			{"label": "ISP", "role": "upstream", "platform": "external", "managed": false, "daemons": []}
		],
		"sessions": [{"from": "R1-EDGE", "to": "ISP", "type": "eBGP"}],
		"known_facts": ["Local AS: 65100"],
		"assumptions": []
	}`

	t.Run("válido com perguntas e why:", func(t *testing.T) {
		errs := auditIntentStage(map[string]string{
			"brief.json":   validBrief,
			"questions.md": "Qual o AS do ISP? E qual o IP do peer?\nwhy: necessário em 04-render para neighbor e remote-as.\n\nQual o router-id?\nwhy: necessário em 04-render para bgp router-id.",
		})
		if len(errs) != 0 {
			t.Fatalf("unexpected errs: %v", errs)
		}
	})

	t.Run("rejeita label de session ausente em devices", func(t *testing.T) {
		bad := strings.ReplaceAll(validBrief, `"to": "ISP"`, `"to": "GHOST"`)
		errs := auditIntentStage(map[string]string{"brief.json": bad, "questions.md": ""})
		if !containsSubstring(errs, "GHOST") {
			t.Fatalf("esperava erro de label GHOST, obteve %v", errs)
		}
	})

	t.Run("rejeita pergunta sem why:", func(t *testing.T) {
		errs := auditIntentStage(map[string]string{
			"brief.json":   validBrief,
			"questions.md": "Qual o AS do ISP?\n\nQual o router-id?\nwhy: necessário em 04-render.",
		})
		if !containsSubstring(errs, "why:") {
			t.Fatalf("esperava erro de why: ausente, obteve %v", errs)
		}
	})

	t.Run("rejeita objective ausente", func(t *testing.T) {
		bad := `{"objective":"","devices":[{"label":"R1","platform":"FRR","managed":true,"daemons":["zebra"]}],"sessions":[],"known_facts":[],"assumptions":[]}`
		errs := auditIntentStage(map[string]string{"brief.json": bad, "questions.md": ""})
		if !containsSubstring(errs, "objective") {
			t.Fatalf("esperava erro de objective, obteve %v", errs)
		}
	})

	t.Run("rejeita campo managed ausente ou não booleano", func(t *testing.T) {
		missingManaged := `{
			"objective": "Configure eBGP",
			"devices": [{"label": "R1", "role": "edge", "platform": "FRR", "daemons": ["zebra", "bgpd"]}],
			"sessions": [], "known_facts": [], "assumptions": []
		}`
		errs := auditIntentStage(map[string]string{"brief.json": missingManaged, "questions.md": ""})
		if !containsSubstring(errs, "'managed'") {
			t.Fatalf("esperava erro de campo managed ausente, obteve %v", errs)
		}

		stringManaged := `{
			"objective": "Configure eBGP",
			"devices": [{"label": "R1", "role": "edge", "platform": "FRR", "managed": "true", "daemons": ["zebra"]}],
			"sessions": [], "known_facts": [], "assumptions": []
		}`
		errs = auditIntentStage(map[string]string{"brief.json": stringManaged, "questions.md": ""})
		if !containsSubstring(errs, "'managed'") {
			t.Fatalf("esperava erro de campo managed não booleano, obteve %v", errs)
		}
	})

	t.Run("rejeita zero dispositivos gerenciados e incoerências de managed/platform/daemons", func(t *testing.T) {
		zeroManaged := `{
			"objective": "BGP",
			"devices": [{"label": "ISP", "role": "upstream", "platform": "external", "managed": false, "daemons": []}],
			"sessions": [], "known_facts": [], "assumptions": []
		}`
		if errs := auditIntentStage(map[string]string{"brief.json": zeroManaged, "questions.md": ""}); !containsSubstring(errs, "pelo menos 1 dispositivo com managed=true") {
			t.Fatalf("esperava erro de zero gerenciados, obteve %v", errs)
		}

		badManaged := `{
			"objective": "BGP",
			"devices": [
				{"label": "R1", "role": "edge", "platform": "Cisco", "managed": true, "daemons": []},
				{"label": "ISP", "role": "upstream", "platform": "external", "managed": false, "daemons": ["bgpd"]}
			],
			"sessions": [], "known_facts": [], "assumptions": []
		}`
		errs := auditIntentStage(map[string]string{"brief.json": badManaged, "questions.md": ""})
		for _, want := range []string{`platform="FRR"`, "'daemons' não vazio", "daemons=[]"} {
			if !containsSubstring(errs, want) {
				t.Errorf("esperava erro contendo %q, obteve %v", want, errs)
			}
		}
	})

	t.Run("rejeita colisão de slug e nome reservado do Windows em dispositivos gerenciados", func(t *testing.T) {
		collision := `{
			"objective": "BGP",
			"devices": [
				{"label": "R1_EDGE", "role": "edge", "platform": "FRR", "managed": true, "daemons": ["zebra", "bgpd"]},
				{"label": "r1-edge", "role": "edge", "platform": "FRR", "managed": true, "daemons": ["zebra", "bgpd"]}
			],
			"sessions": [], "known_facts": [], "assumptions": []
		}`
		if errs := auditIntentStage(map[string]string{"brief.json": collision, "questions.md": ""}); !containsSubstring(errs, "colisão de slug") {
			t.Fatalf("esperava erro de colisão de slug, obteve %v", errs)
		}

		reserved := `{
			"objective": "BGP",
			"devices": [
				{"label": "CON", "role": "edge", "platform": "FRR", "managed": true, "daemons": ["zebra", "bgpd"]}
			],
			"sessions": [], "known_facts": [], "assumptions": []
		}`
		if errs := auditIntentStage(map[string]string{"brief.json": reserved, "questions.md": ""}); !containsSubstring(errs, "slug canônico válido") {
			t.Fatalf("esperava erro de nome reservado CON, obteve %v", errs)
		}
	})

	t.Run("rejeita perguntas proibidas (FRR version, autenticação, maximum-prefix)", func(t *testing.T) {
		errs := auditIntentStage(map[string]string{
			"brief.json": validBrief,
			"questions.md": "Qual a versão do FRR usada?\nwhy: compatibilidade.\n\n" +
				"Qual a senha MD5 ou autenticação TCP-AO do peer?\nwhy: segurança.\n\n" +
				"Qual o limite maximum-prefix para a sessão?\nwhy: proteção.",
		})
		if !containsSubstring(errs, "versão do FRR") {
			t.Errorf("esperava erro de versão do FRR, obteve %v", errs)
		}
		if !containsSubstring(errs, "autenticação") {
			t.Errorf("esperava erro de autenticação, obteve %v", errs)
		}
		if !containsSubstring(errs, "maximum-prefix") {
			t.Errorf("esperava erro de maximum-prefix, obteve %v", errs)
		}
	})

	t.Run("rejeita perguntas redundantes sobre fatos já em known_facts", func(t *testing.T) {
		briefWithFacts := `{
			"objective": "Configure eBGP on R1-EDGE with ISP",
			"devices": [
				{"label": "R1-EDGE", "role": "edge", "platform": "FRR", "managed": true, "daemons": ["zebra", "bgpd"]},
				{"label": "ISP", "role": "upstream", "platform": "external", "managed": false, "daemons": []}
			],
			"sessions": [{"from": "R1-EDGE", "to": "ISP", "type": "eBGP"}],
			"known_facts": ["Hostname: R1-EDGE", "Local AS: 65100", "Router-ID: 10.255.0.1"],
			"assumptions": []
		}`
		errs := auditIntentStage(map[string]string{
			"brief.json": briefWithFacts,
			"questions.md": "Qual o router-id do roteador?\nwhy: necessário em 04-render.\n\n" +
				"Qual o AS local deste roteador?\nwhy: necessário em 04-render.\n\n" +
				"Qual o hostname do equipamento?\nwhy: cabeçalho.",
		})
		if !containsSubstring(errs, "router-id") {
			t.Errorf("esperava erro de router-id redundante, obteve %v", errs)
		}
		if !containsSubstring(errs, "Local AS") {
			t.Errorf("esperava erro de Local AS redundante, obteve %v", errs)
		}
		if !containsSubstring(errs, "hostname") {
			t.Errorf("esperava erro de hostname redundante, obteve %v", errs)
		}
	})

	t.Run("não gera falso positivo ao perguntar Peer AS nem quando termo aparece só em why:", func(t *testing.T) {
		briefWithLocal := `{
			"objective": "Configure eBGP on R1-EDGE with ISP",
			"devices": [
				{"label": "R1-EDGE", "role": "edge", "platform": "FRR", "managed": true, "daemons": ["zebra", "bgpd"]},
				{"label": "ISP", "role": "upstream", "platform": "external", "managed": false, "daemons": []}
			],
			"sessions": [{"from": "R1-EDGE", "to": "ISP", "type": "eBGP"}],
			"known_facts": ["Local AS: 65100", "Router-ID: 10.255.0.1"],
			"assumptions": []
		}`
		errs := auditIntentStage(map[string]string{
			"brief.json":   briefWithLocal,
			"questions.md": "Qual é o AS do peer ISP e qual o endereço IP do vizinho?\nwhy: necessário em 04-render para neighbor remote-as (independente de autenticação ou FRR version).",
		})
		if len(errs) != 0 {
			t.Fatalf("não esperava falso positivo, obteve %v", errs)
		}
	})
}

func TestAuditPlanStage(t *testing.T) {
	restore := config.SetDir(t.TempDir())
	defer restore()

	ag, err := Load("builder")
	if err != nil {
		t.Fatalf("Load(builder): %v", err)
	}
	planStage, _ := ag.StageByName(StagePlan)
	run := NewRunStore(t.TempDir())
	_, _ = run.WriteArtifact(StageIntent, "brief.json", []byte(`{
		"objective": "Configure eBGP on R1-EDGE",
		"devices": [
			{"label": "R1-EDGE", "role": "edge", "platform": "FRR", "managed": true, "daemons": ["zebra", "bgpd"]},
			{"label": "ISP", "role": "peer", "platform": "external", "managed": false, "daemons": []}
		],
		"sessions": [{"from": "R1-EDGE", "to": "ISP", "type": "eBGP", "interface": "eth0"}],
		"known_facts": ["Local AS: 65100", "Peer AS: 65200", "Peer IP: 198.51.100.2", "Prefix: 203.0.113.0/24", "Router-ID: 10.255.0.1"],
		"assumptions": []
	}`))

	validPlan := "## Files touched\n" +
		"- `frr.conf` — configuração integrada do roteador R1-EDGE.\n\n" +
		"## Daemons\nzebra e bgpd.\n\n" +
		"## Blocks\n" +
		"- Cabeçalho do roteador R1-EDGE com router-id 10.255.0.1 na interface eth0.\n" +
		"- Lista de prefixos anunciando 203.0.113.0/24.\n" +
		"- Bloco BGP para AS local 65100 e vizinho 198.51.100.2 no AS 65200.\n\n" +
		"## Security posture\nSem regressão de doutrina.\n\n" +
		"## Performance posture\nTimers padrão.\n\n" +
		"## Rollback\nRestaurar frr.conf e recarregar sem reiniciar daemon.\n\n" +
		"## Version notes\nASSUMPTION: FRR version unknown.\n"

	t.Run("plano válido com exemplo existente", func(t *testing.T) {
		errs := AuditStageArtifacts(ag, *planStage, "bgp", run, map[string]string{
			"plan.md":    validPlan,
			"example.md": "ebgp-peer.md\nwhy: sessão eBGP única com upstream",
		})
		if len(errs) != 0 {
			t.Fatalf("unexpected errs: %v", errs)
		}
	})

	t.Run("rejeita heading traduzido ou fora de ordem", func(t *testing.T) {
		bad := strings.ReplaceAll(validPlan, "## Rollback", "## Reversão")
		errs := AuditStageArtifacts(ag, *planStage, "bgp", run, map[string]string{
			"plan.md":    bad,
			"example.md": "none\nwhy: nenhum exemplo se aplica",
		})
		if !containsSubstring(errs, "## Rollback") {
			t.Fatalf("esperava erro de ## Rollback, obteve %v", errs)
		}
	})

	t.Run("rejeita sintaxe FRR no plano", func(t *testing.T) {
		bad := validPlan + "\nrouter bgp 65100\n"
		errs := AuditStageArtifacts(ag, *planStage, "bgp", run, map[string]string{
			"plan.md":    bad,
			"example.md": "none\nwhy: nenhum",
		})
		if !containsSubstring(errs, "router bgp") {
			t.Fatalf("esperava erro de sintaxe FRR, obteve %v", errs)
		}
	})

	t.Run("rejeita omissão de valor de identidade de brief.json", func(t *testing.T) {
		bad := strings.ReplaceAll(validPlan, "198.51.100.2", "IP-DO-PEER")
		errs := AuditStageArtifacts(ag, *planStage, "bgp", run, map[string]string{
			"plan.md":    bad,
			"example.md": "ebgp-peer.md\nwhy: ok",
		})
		if !containsSubstring(errs, "198.51.100.2") {
			t.Fatalf("esperava erro pela omissão de 198.51.100.2, obteve %v", errs)
		}
	})

	t.Run("rejeita example.md inexistente listando nomes válidos", func(t *testing.T) {
		errs := AuditStageArtifacts(ag, *planStage, "bgp", run, map[string]string{
			"plan.md":    validPlan,
			"example.md": "nao-existe.md\nwhy: tentativa inválida",
		})
		if !containsSubstring(errs, "ebgp-peer.md") {
			t.Fatalf("esperava lista de nomes válidos contendo ebgp-peer.md, obteve %v", errs)
		}
	})

	t.Run("rejeita single-device usando subdiretório no plano", func(t *testing.T) {
		multiOnSingle := "## Files touched\n" +
			"- `r1-edge/frr.conf` — errado em single-device.\n\n" +
			"## Daemons\nzebra e bgpd.\n\n" +
			"## Blocks\n### r1-edge/frr.conf\n- 10.255.0.1 eth0 203.0.113.0/24 65100 198.51.100.2 65200\n\n" +
			"## Security posture\nSem regressão.\n\n" +
			"## Performance posture\nPadrão.\n\n" +
			"## Rollback\nRestaurar.\n\n" +
			"## Version notes\nASSUMPTION: unknown.\n"
		errs := AuditStageArtifacts(ag, *planStage, "bgp", run, map[string]string{
			"plan.md":    multiOnSingle,
			"example.md": "ebgp-peer.md\nwhy: ok",
		})
		if !containsSubstring(errs, "layout plano na raiz") {
			t.Fatalf("esperava erro de layout plano na raiz, obteve %v", errs)
		}
	})

	t.Run("multi-device exige 1-para-1 com managed=true, rejeita peer managed=false e exige ### <slug>/frr.conf", func(t *testing.T) {
		mrun := NewRunStore(t.TempDir())
		_, _ = mrun.WriteArtifact(StageIntent, "brief.json", []byte(`{
			"objective": "iBGP + eBGP multi-router",
			"devices": [
				{"label": "RR1", "role": "rr", "platform": "FRR", "managed": true, "daemons": ["zebra", "bgpd", "bfdd"]},
				{"label": "LEAF1", "role": "leaf", "platform": "FRR", "managed": true, "daemons": ["zebra", "bgpd"]},
				{"label": "Transit-A", "role": "upstream", "platform": "external", "managed": false, "daemons": []}
			],
			"sessions": [{"from": "RR1", "to": "Transit-A", "type": "eBGP"}],
			"known_facts": ["Local AS: 65001"],
			"assumptions": []
		}`))

		validMulti := "## Files touched\n" +
			"- `rr1/frr.conf` — RR1 config\n" +
			"- `rr1/daemons` — habilita bfdd\n" +
			"- `leaf1/frr.conf` — LEAF1 config\n\n" +
			"## Daemons\nRR1: zebra, bgpd, bfdd. LEAF1: zebra, bgpd.\n\n" +
			"## Blocks\nPolítica compartilhada AS 65001.\n\n### rr1/frr.conf\n- Bloco RR1.\n\n### leaf1/frr.conf\n- Bloco LEAF1.\n\n" +
			"## Security posture\nSem regressão.\n\n" +
			"## Performance posture\nBFD.\n\n" +
			"## Rollback\nRestaurar.\n\n" +
			"## Version notes\nASSUMPTION: unknown.\n"
		if errs := AuditStageArtifacts(ag, *planStage, "bgp", mrun, map[string]string{
			"plan.md":    validMulti,
			"example.md": "ebgp-peer.md\nwhy: ok",
		}); len(errs) != 0 {
			t.Fatalf("multi-device válido falhou: %v", errs)
		}

		// Peer externo incluído em ## Files touched
		withPeer := strings.Replace(validMulti, "- `leaf1/frr.conf` — LEAF1 config\n", "- `leaf1/frr.conf` — LEAF1 config\n- `transit-a/frr.conf` — peer externo\n", 1)
		withPeer = strings.Replace(withPeer, "### leaf1/frr.conf\n- Bloco LEAF1.\n", "### leaf1/frr.conf\n- Bloco LEAF1.\n\n### transit-a/frr.conf\n- Peer.\n", 1)
		errs := AuditStageArtifacts(ag, *planStage, "bgp", mrun, map[string]string{
			"plan.md":    withPeer,
			"example.md": "ebgp-peer.md\nwhy: ok",
		})
		if !containsSubstring(errs, "managed=false") {
			t.Fatalf("esperava rejeição de peer managed=false, obteve %v", errs)
		}

		// Falta ### leaf1/frr.conf em ## Blocks
		missingBlock := strings.Replace(validMulti, "### leaf1/frr.conf\n- Bloco LEAF1.", "", 1)
		errs = AuditStageArtifacts(ag, *planStage, "bgp", mrun, map[string]string{
			"plan.md":    missingBlock,
			"example.md": "ebgp-peer.md\nwhy: ok",
		})
		if !containsSubstring(errs, "### leaf1/frr.conf") {
			t.Fatalf("esperava erro de subheading ### leaf1/frr.conf ausente, obteve %v", errs)
		}
	})
}

func TestParsePlanRenderTargetsAndHumanEdit(t *testing.T) {
	t.Run("single-device ordena frr.conf -> daemons -> vtysh.conf", func(t *testing.T) {
		plan := "## Files touched\n- `vtysh.conf` — vtysh\n- `daemons` — bfd\n- `frr.conf` — config\n"
		spec, err := ParsePlanRenderTargets(plan)
		if err != nil {
			t.Fatalf("ParsePlanRenderTargets: %v", err)
		}
		if spec.IsMulti || len(spec.Targets) != 1 || spec.Targets[0].Slug != "" {
			t.Fatalf("spec inesperado: %+v", spec)
		}
		wantFiles := []string{"frr.conf", "daemons", "vtysh.conf"}
		if !slices.Equal(spec.Targets[0].Files, wantFiles) {
			t.Fatalf("Files = %v, want %v", spec.Targets[0].Files, wantFiles)
		}
	})

	t.Run("multi-device preserva ordem de aparição dos dispositivos", func(t *testing.T) {
		plan := "## Files touched\n- `rr2/daemons` — bfd\n- `rr2/frr.conf` — rr2\n- `leaf1/frr.conf` — leaf1\n- `rr1/frr.conf` — rr1\n"
		spec, err := ParsePlanRenderTargets(plan)
		if err != nil {
			t.Fatalf("ParsePlanRenderTargets: %v", err)
		}
		wantExpected := []string{"rr2/frr.conf", "rr2/daemons", "leaf1/frr.conf", "rr1/frr.conf"}
		if !slices.Equal(spec.ExpectedPaths(), wantExpected) {
			t.Fatalf("ExpectedPaths = %v, want %v", spec.ExpectedPaths(), wantExpected)
		}
	})

	t.Run("rejeita README.md, mistura raiz/subdir, daemons sem frr.conf e duplicata", func(t *testing.T) {
		cases := []struct {
			name string
			plan string
			want string
		}{
			{"README.md", "## Files touched\n- `frr.conf` — ok\n- `README.md` — guia\n", "README.md"},
			{"mistura", "## Files touched\n- `frr.conf` — ok\n- `rr1/frr.conf` — rr1\n", "mistura"},
			{"daemons sem frr.conf", "## Files touched\n- `rr1/daemons` — só daemons\n", "rr1/frr.conf"},
			{"duplicata", "## Files touched\n- `frr.conf` — 1\n- `frr.conf` — 2\n", "duplicado"},
			{"slug maiúsculo", "## Files touched\n- `RR1/frr.conf` — rr1\n", "inválido"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if _, err := ParsePlanRenderTargets(tc.plan); err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("esperava erro contendo %q, obteve %v", tc.want, err)
				}
			})
		}
	})

	t.Run("ValidatePlanStructureForRender aceita edição manual consistente mas rejeita inconsistência interna", func(t *testing.T) {
		editedValid := "## Files touched\n- `edge-custom/frr.conf` — editado pelo humano\n- `edge-b/frr.conf` — segundo\n\n## Blocks\n### edge-custom/frr.conf\n- ok\n\n### edge-b/frr.conf\n- ok\n"
		spec, err := ValidatePlanStructureForRender(editedValid)
		if err != nil || !spec.IsMulti || len(spec.Targets) != 2 {
			t.Fatalf("esperava edição humana válida, obteve spec=%+v err=%v", spec, err)
		}

		editedBroken := "## Files touched\n- `edge-custom/frr.conf` — editado\n- `edge-b/frr.conf` — segundo\n\n## Blocks\n### edge-custom/frr.conf\n- ok\n"
		if _, err := ValidatePlanStructureForRender(editedBroken); err == nil || !strings.Contains(err.Error(), "edge-b/frr.conf") {
			t.Fatalf("esperava erro de bloco ausente para edge-b/frr.conf, obteve %v", err)
		}
	})
}

func TestExtractBriefIdentityLiteralsAvoidsEnglishAsFalsePositive(t *testing.T) {
	b := Brief{
		Devices:  []BriefDevice{{Label: "R1", Platform: "FRR", Managed: true, Daemons: []string{"zebra", "ospfd"}}},
		Sessions: []BriefSession{{From: "R1", To: "R2", Type: "OSPF", Interface: "eth1"}},
		KnownFacts: StringList{
			"Local AS: 65100",
			"Hold timer configured as 30 seconds",
			"Area 0.0.0.0",
			"Router-ID: 10.0.0.2",
			"Key-chain: OSPF-AUTH",
		},
	}
	lits := ExtractBriefIdentityLiterals(b)
	for _, want := range []string{"10.0.0.2", "65100", "OSPF-AUTH", "eth1"} {
		if !slices.Contains(lits, want) {
			t.Errorf("esperava %q em %v", want, lits)
		}
	}
	if slices.Contains(lits, "30") {
		t.Errorf("não deveria extrair '30' da preposição 'as 30 seconds': %v", lits)
	}
	if slices.Contains(lits, "0.0.0.0") {
		t.Errorf("não deveria exigir 0.0.0.0 nu (OSPF area 0): %v", lits)
	}
}

func TestExtractBriefIdentityLiteralsIgnoresUnmanagedPeersAndProseInterfaces(t *testing.T) {
	b := Brief{
		Devices: []BriefDevice{
			{Label: "RR1", Role: "Route Reflector", Platform: "FRR", Managed: true, Daemons: []string{"zebra", "bgpd"}},
			{Label: "Transit-A", Role: "eBGP Peer", Platform: "External", Managed: false, Daemons: nil},
		},
		Sessions: []BriefSession{
			{From: "RR1", To: "Transit-A", Type: "eBGP", Interface: "eth0"},
			{From: "RR1", To: "RR2", Type: "iBGP", Interface: "Loopback 10.0.0.1/32"},
			{From: "RR1", To: "LEAF1", Type: "iBGP", Interface: "loopback"},
			{From: "Transit-A", To: "RR1", Type: "eBGP", Interface: "Loopback 198.51.100.1/32"},
		},
		KnownFacts: StringList{
			"local_as: 65001",
			"ebgp_transit_a_peer_ip_network: 198.51.100.1/30",
		},
		Assumptions: StringList{
			"interfaces_and_ips: RR1_lo=10.1.1.1/32, RR2_lo=10.1.1.2/32",
		},
	}

	lits := ExtractBriefIdentityLiterals(b)
	for _, want := range []string{"eth0", "10.0.0.1", "198.51.100.1/30", "10.1.1.1/32", "10.1.1.2/32"} {
		if !slices.Contains(lits, want) {
			t.Errorf("esperava %q em %v", want, lits)
		}
	}
	for _, forbidden := range []string{"Loopback 10.0.0.1/32", "Loopback 198.51.100.1/32", "198.51.100.1/32", "loopback"} {
		if slices.Contains(lits, forbidden) {
			t.Errorf("não deveria exigir %q em plan.md: %v", forbidden, lits)
		}
	}

	// planContainsIdentityLiteral aceita IP nu para /32 e host-em-subrede (/30),
	// mas exige CIDR completo para prefixo de rede (/24).
	plan := "peer rr2 at 10.1.1.2, transit-a at 198.51.100.1, own prefix 203.0.113.0"
	if !planContainsIdentityLiteral(plan, "10.1.1.2/32") {
		t.Errorf("esperava 10.1.1.2/32 casar com IP nu 10.1.1.2")
	}
	if !planContainsIdentityLiteral(plan, "198.51.100.1/30") {
		t.Errorf("esperava 198.51.100.1/30 casar com IP de host 198.51.100.1")
	}
	if planContainsIdentityLiteral(plan, "203.0.113.0/24") {
		t.Errorf("prefixo de rede 203.0.113.0/24 não deveria casar sem /24")
	}
}

func TestHasSecurityRegression(t *testing.T) {
	cases := []struct {
		name string
		plan string
		want bool
	}{
		{
			name: "sem regressão",
			plan: "## Security posture\nTodos os itens da doutrina atendidos; nenhuma regressão.\n## Performance posture\nok",
			want: false,
		},
		{
			name: "com SECURITY WARNING explícito",
			plan: "## Security posture\nSECURITY WARNING: autenticação BGP desabilitada.\n## Performance posture\nok",
			want: true,
		},
		{
			name: "regressão declarada sem banner",
			plan: "## Security posture\n- Autenticação: regressão assumida a pedido do usuário.\n## Performance posture\nok",
			want: true,
		},
		{
			name: "no regression negado em inglês",
			plan: "## Security posture\nNo regression against doctrine.md.\n## Performance posture\nok",
			want: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := HasSecurityRegression(tc.plan); got != tc.want {
				t.Errorf("HasSecurityRegression() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestAuditRenderStageAndSpec(t *testing.T) {
	cleanFRR := "frr defaults traditional\nhostname R1\n!\nrouter bgp 65100\n bgp router-id 10.0.0.1\nexit\n"

	if errs := auditRenderStage(map[string]string{"frr.conf": cleanFRR}); len(errs) != 0 {
		t.Fatalf("clean frr.conf unexpected errs: %v", errs)
	}

	t.Run("auditRenderSpec exige correspondência 1-para-1 em multi-device e valida conteúdo", func(t *testing.T) {
		spec := PlanRenderSpec{
			IsMulti: true,
			Targets: []DeviceRenderTarget{
				{Slug: "rr1", Files: []string{"frr.conf", "daemons"}},
				{Slug: "leaf1", Files: []string{"frr.conf"}},
			},
		}
		if errs := auditRenderSpec(spec, map[string]string{
			"rr1/frr.conf":   cleanFRR,
			"rr1/daemons":    "zebra=yes\nbgpd=yes\n",
			"leaf1/frr.conf": cleanFRR,
		}); len(errs) != 0 {
			t.Fatalf("esperava aprovação 1-para-1, obteve %v", errs)
		}

		errs := auditRenderSpec(spec, map[string]string{
			"rr1/frr.conf":   cleanFRR,
			"rr1/vtysh.conf": "service integrated-vtysh-config\n",
			"leaf1/frr.conf": cleanFRR,
		})
		if !containsSubstring(errs, `"rr1/daemons"`) || !containsSubstring(errs, `"rr1/vtysh.conf"`) {
			t.Fatalf("esperava erros de ausente e extra, obteve %v", errs)
		}

		lineNumSpec := PlanRenderSpec{
			IsMulti: true,
			Targets: []DeviceRenderTarget{{Slug: "rr1", Files: []string{"frr.conf", "daemons", "vtysh.conf"}}},
		}
		errsLineNums := auditRenderSpec(lineNumSpec, map[string]string{
			"rr1/frr.conf":   "   1 | frr defaults traditional\n",
			"rr1/daemons":    "   1 | zebra=yes\n",
			"rr1/vtysh.conf": "   1 | service integrated-vtysh-config\n",
		})
		if len(errsLineNums) < 3 {
			t.Fatalf("esperava rejeição de numeração de linha nos 3 arquivos, obteve %v", errsLineNums)
		}
	})

	t.Run("rejeita frr version, segredo literal, placeholder e ! inline", func(t *testing.T) {
		bad := "frr version 10.5.0\nfrr defaults traditional\nrouter bgp 65100\n neighbor 198.51.100.2 password SuperSecret\n neighbor 198.51.100.3 description {{PEER_SECRET}}\n timers bgp 3 9 ! inline\nexit\n"
		errs := auditRenderStage(map[string]string{"frr.conf": bad})
		for _, want := range []string{"frr version", "password", "{{...}}", "inline"} {
			if !containsSubstring(errs, want) {
				t.Errorf("esperava erro contendo %q em %v", want, errs)
			}
		}
	})

	t.Run("valida formato daemons e vtysh.conf quando emitidos", func(t *testing.T) {
		errs := auditRenderStage(map[string]string{
			"frr.conf":   cleanFRR,
			"daemons":    "enable bgpd\n",
			"vtysh.conf": "hostname R1\n",
		})
		if !containsSubstring(errs, "daemons") || !containsSubstring(errs, "service integrated-vtysh-config") {
			t.Fatalf("esperava erros em daemons e vtysh.conf, obteve %v", errs)
		}
	})
}

func TestAuditReviewStage(t *testing.T) {
	run := NewRunStore(t.TempDir())
	_, _ = run.WriteArtifact(StageIntent, "brief.json", []byte(`{
		"objective": "bgp",
		"devices": [
			{"label": "RR1", "role": "rr", "platform": "FRR", "managed": true, "daemons": ["zebra", "bgpd"]},
			{"label": "LEAF1", "role": "leaf", "platform": "FRR", "managed": true, "daemons": ["zebra", "bgpd"]},
			{"label": "Transit-A", "role": "upstream", "platform": "external", "managed": false, "daemons": []}
		],
		"sessions": [],
		"known_facts": [],
		"assumptions": ["FRR version unknown"]
	}`))
	_, _ = run.WriteArtifact(StagePlan, "plan.md", []byte("## Files touched\n- `rr1/frr.conf` — rr1\n- `rr1/daemons` — bfd\n- `leaf1/frr.conf` — leaf1\n"))
	_, _ = run.WriteArtifact(StageEvidence, "evidence.json", []byte(`{"chunks":[],"degraded":true,"reason":"db offline"}`))
	_, _ = run.WriteArtifact(StageValidate, "report.json", []byte(`{"pass":true,"mode":"static","degraded":true,"reason":"no podman","round_trip":0,"findings":[]}`))

	validReview := "## Checklist\n1. OK\n\n## Comandos\nfrr-reload.py --test /etc/frr/frr.conf\nfrr-reload.py --reload /etc/frr/frr.conf\n\n### ASSUMPTIONS:\n- FRR version unknown\n\n**RISKS:**\n- 02-evidence degradado\n- 05-validate degradado\n"
	validReadme := "# Guia de uso\n\nArquivos gerados:\n- `rr1/frr.conf` e `rr1/daemons`\n- `leaf1/frr.conf`\n\nPeer externo: Transit-A (sem configuração gerada).\n\nNota de degradação: 02-evidence e 05-validate executaram em modo degradado.\n\n```bash\nfrr-reload.py --test /etc/frr/frr.conf\nfrr-reload.py --reload /etc/frr/frr.conf\n```\n"
	if errs := auditReviewStage(run, map[string]string{"review.md": validReview, "README.md": validReadme}); len(errs) != 0 {
		t.Fatalf("valid review unexpected errs: %v", errs)
	}

	missingAll := auditReviewStage(run, map[string]string{"review.md": "Tudo certo."})
	for _, want := range []string{"frr-reload.py --test", "frr-reload.py --reload", "README.md", "ASSUMPTIONS:", "RISKS:"} {
		if !containsSubstring(missingAll, want) {
			t.Errorf("esperava erro contendo %q em %v", want, missingAll)
		}
	}

	badReadme := "# Guia\n\nArquivos:\n- `rr1/frr.conf`\n- `transit-a/frr.conf`\n- `review.md`\n\nfrr-reload.py --test /etc/frr/frr.conf\nfrr-reload.py --reload /etc/frr/frr.conf\n"
	errs := auditReviewStage(run, map[string]string{"review.md": validReview, "README.md": badReadme})
	for _, want := range []string{"rr1/daemons", "leaf1/frr.conf", "transit-a/frr.conf", "review.md", "02-evidence", "05-validate"} {
		if !containsSubstring(errs, want) {
			t.Errorf("esperava erro em README.md contendo %q, obteve %v", want, errs)
		}
	}

	// Variantes válidas de Markdown para ASSUMPTIONS e RISKS não devem causar falso negativo.
	variants := []struct {
		name        string
		assumptions string
		risks       string
	}{
		{"bold colon outside", "**ASSUMPTIONS**:", "**RISKS**:"},
		{"h4 heading with colon", "#### ASSUMPTIONS:", "#### RISKS:"},
		{"h2 heading without colon", "## ASSUMPTIONS", "## RISKS"},
		{"numbered heading", "## 4. ASSUMPTIONS", "## 5. RISKS"},
		{"bullet bold", "- **ASSUMPTIONS:**", "- **RISKS:**"},
	}
	for _, v := range variants {
		rev := "## Checklist\n1. OK\nfrr-reload.py --test /etc/frr/frr.conf\nfrr-reload.py --reload /etc/frr/frr.conf\n\n" +
			v.assumptions + "\n- FRR version unknown\n\n" +
			v.risks + "\n- 02-evidence degradado\n- 05-validate degradado\n"
		if vErrs := auditReviewStage(run, map[string]string{"review.md": rev, "README.md": validReadme}); len(vErrs) != 0 {
			t.Errorf("variante %q rejeitada indevidamente: %v", v.name, vErrs)
		}
	}

	// Menção solta em prosa não substitui bloco ASSUMPTIONS/RISKS.
	proseOnly := "## Checklist\nfrr-reload.py --test /etc/frr/frr.conf\nfrr-reload.py --reload /etc/frr/frr.conf\nThere are assumptions and risks in this config (02-evidence and 05-validate).\n"
	proseErrs := auditReviewStage(run, map[string]string{"review.md": proseOnly, "README.md": validReadme})
	if !containsSubstring(proseErrs, "ASSUMPTIONS:") || !containsSubstring(proseErrs, "RISKS:") {
		t.Errorf("prosa sem bloco deveria falhar na auditoria de ASSUMPTIONS/RISKS, obteve %v", proseErrs)
	}
}

func containsSubstring(list []string, sub string) bool {
	for _, s := range list {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

func TestAuditNewGeneralGuards(t *testing.T) {
	t.Run("HasSecurityRegression ignora cabeçalhos de rótulo e frases negadas no plural", func(t *testing.T) {
		cleanPlans := []string{
			"## Security posture\n**Security Regression:**\n* Como esta é uma nova configuração, não há regressões de segurança.\n",
			"## Security posture\n- **Security Regression:** None.\n",
			"## Security posture\n- Regressões de segurança: nenhuma.\n",
			"## Security posture\n- No security regressions introduced.\n",
		}
		for i, plan := range cleanPlans {
			if HasSecurityRegression(plan) {
				t.Errorf("caso %d gerou falso positivo de regressão:\n%s", i, plan)
			}
		}

		realRegression := "## Security posture\n**Security Regression:**\n- TCP MD5 desabilitado a pedido do usuário (regressão explícita).\n"
		if !HasSecurityRegression(realRegression) {
			t.Errorf("esperava HasSecurityRegression=true para regressão real")
		}
	})

	t.Run("auditPlanStage rejeita ## Canonical shape dentro de plan.md", func(t *testing.T) {
		planWithCanonical := strings.Join([]string{
			"## Files touched\n- `frr.conf` — config",
			"## Daemons\n- zebra\n- bgpd",
			"## Blocks\n- BGP process",
			"## Security posture\n- None.",
			"## Performance posture\n- Defaults.",
			"## Rollback\n- Restore backup.",
			"## Version notes\n- Conservative.",
			"## Canonical shape\n- Should not be here.",
		}, "\n\n")
		errs := auditPlanStage(nil, Stage{Name: StagePlan}, "bgp", nil, map[string]string{
			"plan.md":    planWithCanonical,
			"example.md": "ebgp-peer.md\nwhy: test\n",
		})
		if !containsSubstring(errs, "Canonical shape") {
			t.Errorf("esperava erro rejeitando '## Canonical shape', obteve %v", errs)
		}
	})

	t.Run("auditRenderStage aceita multi-device e rejeita prefixo de número de linha do retry", func(t *testing.T) {
		cleanRR := "frr defaults traditional\nhostname rr\nservice integrated-vtysh-config\n!\nrouter bgp 65001\n bgp router-id 10.0.0.1\nexit\n"
		cleanC1 := "frr defaults traditional\nhostname c1\nservice integrated-vtysh-config\n!\nrouter bgp 65001\n bgp router-id 10.0.0.2\nexit\n"
		if errs := auditRenderStage(map[string]string{
			"rr/frr.conf": cleanRR,
			"rr/daemons":  "zebra=yes\nbgpd=yes\n",
			"c1/frr.conf": cleanC1,
		}); len(errs) != 0 {
			t.Fatalf("multi-device limpo falhou: %v", errs)
		}

		withLineNums := "   1 | frr defaults traditional\n   2 | hostname rr\n"
		errs := auditRenderStage(map[string]string{"rr/frr.conf": withLineNums})
		if !containsSubstring(errs, "prefixo de numeração de linha") {
			t.Errorf("esperava rejeição de prefixo de numeração de linha, obteve %v", errs)
		}
	})
}
