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
			{"label": "R1-EDGE", "role": "edge", "platform": "FRR", "daemons": ["zebra", "bgpd"]},
			{"label": "ISP", "role": "upstream", "platform": "unknown", "daemons": []}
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
		bad := `{"objective":"","devices":[{"label":"R1"}],"sessions":[],"known_facts":[],"assumptions":[]}`
		errs := auditIntentStage(map[string]string{"brief.json": bad, "questions.md": ""})
		if !containsSubstring(errs, "objective") {
			t.Fatalf("esperava erro de objective, obteve %v", errs)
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
		"devices": [{"label": "R1-EDGE", "role": "edge", "platform": "FRR", "daemons": ["zebra", "bgpd"]}, {"label": "ISP", "role": "peer", "platform": "unknown", "daemons": []}],
		"sessions": [{"from": "R1-EDGE", "to": "ISP", "type": "eBGP", "interface": "eth0"}],
		"known_facts": ["Local AS: 65100", "Peer AS: 65200", "Peer IP: 198.51.100.2", "Prefix: 203.0.113.0/24", "Router-ID: 10.255.0.1"],
		"assumptions": []
	}`))

	validPlan := `## Files touched
Apenas frr.conf.

## Daemons
zebra e bgpd.

## Blocks
- Cabeçalho do roteador R1-EDGE com router-id 10.255.0.1 na interface eth0.
- Lista de prefixos anunciando 203.0.113.0/24.
- Bloco BGP para AS local 65100 e vizinho 198.51.100.2 no AS 65200.

## Security posture
Sem regressão de doutrina.

## Performance posture
Timers padrão.

## Rollback
Restaurar frr.conf e recarregar sem reiniciar daemon.

## Version notes
ASSUMPTION: FRR version unknown.
`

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
}

func TestExtractBriefIdentityLiteralsAvoidsEnglishAsFalsePositive(t *testing.T) {
	b := Brief{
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

func TestAuditRenderStage(t *testing.T) {
	cleanFRR := "frr defaults traditional\nhostname R1\n!\nrouter bgp 65100\n bgp router-id 10.0.0.1\nexit\n"

	if errs := auditRenderStage(map[string]string{"frr.conf": cleanFRR}); len(errs) != 0 {
		t.Fatalf("clean frr.conf unexpected errs: %v", errs)
	}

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
	_, _ = run.WriteArtifact(StageIntent, "brief.json", []byte(`{"objective":"bgp","devices":[],"sessions":[],"known_facts":[],"assumptions":["FRR version unknown"]}`))
	_, _ = run.WriteArtifact(StageEvidence, "evidence.json", []byte(`{"chunks":[],"degraded":true,"reason":"db offline"}`))
	_, _ = run.WriteArtifact(StageValidate, "report.json", []byte(`{"pass":true,"mode":"static","degraded":true,"reason":"no podman","round_trip":0,"findings":[]}`))

	validReview := "## Checklist\n1. OK\n\n## Comandos\nfrr-reload.py --test /etc/frr/frr.conf\nfrr-reload.py --reload /etc/frr/frr.conf\n\n### ASSUMPTIONS:\n- FRR version unknown\n\n**RISKS:**\n- 02-evidence degradado\n- 05-validate degradado\n"
	if errs := auditReviewStage(run, map[string]string{"review.md": validReview}); len(errs) != 0 {
		t.Fatalf("valid review unexpected errs: %v", errs)
	}

	missingAll := auditReviewStage(run, map[string]string{"review.md": "Tudo certo."})
	for _, want := range []string{"frr-reload.py --test", "frr-reload.py --reload", "ASSUMPTIONS:", "RISKS:"} {
		if !containsSubstring(missingAll, want) {
			t.Errorf("esperava erro contendo %q em %v", want, missingAll)
		}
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
