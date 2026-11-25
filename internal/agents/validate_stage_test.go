package agents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Gabriel-Araujo/network_agent/internal/frr/container"
	"github.com/Gabriel-Araujo/network_agent/internal/frr/validate"
)

const validIntegratedFRRConf = `frr defaults traditional
hostname R1-EDGE
log syslog informational
!
access-list ACL-MGMT seq 5 permit 10.0.0.0/8
ip prefix-list PL-OUT seq 5 permit 203.0.113.0/24
ip prefix-list PL-OUT seq 10 deny any
ip prefix-list PL-IN seq 5 permit 0.0.0.0/0
ipv6 prefix-list PL6-IN seq 5 permit ::/0
ipv6 access-list ACL6-IN seq 5 permit 2001:db8::/32
bgp community-list standard CL-CUST permit 65100:100
bgp extcommunity-list standard ECL-RT permit rt 65100:100
bgp large-community-list standard LCL-CUST permit 65100:1:100
bgp as-path access-list AS-CUST permit ^65200$
!
route-map RM-BASE permit 10
 match ip address ACL-MGMT
exit
route-map RM-IN permit 10
 match ip address prefix-list PL-IN
 match community CL-CUST
 match extcommunity ECL-RT
 match large-community LCL-CUST
 match as-path AS-CUST
 call RM-BASE
exit
route-map RM6-IN permit 10
 match ipv6 address prefix-list PL6-IN
 match ipv6 address ACL6-IN
exit
!
key chain OSPF-AUTH
 key 1
  cryptographic-algorithm hmac-sha-256
  ! WARNING: key 1 of OSPF-AUTH has no key-string; set it on the router, never in this file
 exit
exit
!
bfd
 profile FAST
  ! peer detects down in 3 x 300ms = 900ms
  detect-multiplier 3
  receive-interval 300
  transmit-interval 300
 exit
 peer 198.51.100.2
  profile FAST
 exit
exit
!
ip route 192.0.2.0/24 198.51.100.2 bfd profile FAST
!
vrf CUST-A
exit-vrf
!
interface lo
 ip address 10.255.0.1/32
 ip ospf area 0.0.0.0
 ip router isis CORE
 isis passive
exit
!
interface eth1
 ip address 198.51.100.1/30
 ip ospf area 0.0.0.0
 ip ospf network point-to-point
 no ip ospf passive
 ip ospf authentication key-chain OSPF-AUTH
 ip ospf bfd
 ip ospf bfd profile FAST
 ip router isis CORE
 isis bfd
 isis bfd profile FAST
exit
!
interface eth2 vrf CUST-A
 ip address 198.51.100.5/30
exit
!
router ospf
 ospf router-id 10.255.0.1
 passive-interface default
exit
!
router isis CORE
 net 49.0001.0102.5500.0001.00
 is-type level-2-only
exit
!
router bgp 65100
 bgp router-id 10.255.0.1
 no bgp default ipv4-unicast
 neighbor UPSTREAM peer-group
 neighbor UPSTREAM remote-as 65200
 neighbor UPSTREAM bfd
 neighbor UPSTREAM bfd profile FAST
 neighbor 198.51.100.2 peer-group UPSTREAM
 ! WARNING: neighbor 198.51.100.2 password is left out; add it on the router, never in this file
 address-family ipv4 unicast
  neighbor UPSTREAM activate
  neighbor UPSTREAM route-map RM-IN in
  neighbor UPSTREAM prefix-list PL-OUT out
  neighbor UPSTREAM filter-list AS-CUST in
  network 203.0.113.0/24
 exit-address-family
 address-family ipv6 unicast
  neighbor UPSTREAM route-map RM6-IN in
  neighbor UPSTREAM prefix-list PL6-IN in
 exit-address-family
exit
!
router bgp 65101 vrf CUST-A
 bgp router-id 10.255.0.2
 neighbor 198.51.100.6 remote-as 65300
exit
!
`

func TestRunStaticValidationCleanConfig(t *testing.T) {
	artifacts := map[string]string{
		"frr.conf": validIntegratedFRRConf,
		"daemons": strings.Join([]string{
			"# FRR daemons",
			"zebra=yes",
			"bgpd=yes",
			"ospfd=yes",
			"isisd=yes",
			"bfdd=yes",
			"ripd=no",
		}, "\n") + "\n",
		"vtysh.conf": "service integrated-vtysh-config\n",
	}

	findings := RunStaticValidation(artifacts)
	if len(findings) != 0 {
		t.Fatalf("esperava 0 achados em configuração válida, recebeu %d:\n%#v", len(findings), findings)
	}
}

func TestStaticRulePerDaemonFile(t *testing.T) {
	findings := RunStaticValidation(map[string]string{
		"frr.conf":   "frr defaults traditional\nhostname R1\n",
		"bgpd.conf":  "router bgp 65100\nexit\n",
		"ospfd.conf": "router ospf\nexit\n",
	})
	assertHasRule(t, findings, RuleStaticPerDaemonFile, "bgpd.conf")
	assertHasRule(t, findings, RuleStaticPerDaemonFile, "ospfd.conf")
}

func TestStaticRuleLiteralSecret(t *testing.T) {
	badCases := []struct {
		name string
		cfg  string
	}{
		{"key-string", "key chain K\n key 1\n  key-string s3cr3t\n exit\nexit\n"},
		{"bgp password", "router bgp 65100\n neighbor 10.0.0.2 remote-as 65200\n neighbor 10.0.0.2 password supersecret\nexit\n"},
		{"ospf auth key", "interface eth1\n ip ospf authentication-key plainpass\nexit\n"},
		{"ospf md5 key", "interface eth1\n ip ospf message-digest-key 1 md5 secretmd5\nexit\n"},
		{"isis password", "interface eth1\n isis password md5 secret\nexit\n"},
		{"area-password", "router isis CORE\n area-password md5 secret\nexit\n"},
		{"domain-password", "router isis CORE\n domain-password clear secret\nexit\n"},
		{"top-level password", "password zebra\n"},
		{"enable password", "enable password zebra\n"},
		{"mustache placeholder", "router bgp 65100\n neighbor 10.0.0.2 description {{BGP_SECRET}}\nexit\n"},
		{"angle secret placeholder", "router bgp 65100\n neighbor 10.0.0.2 description <SECRET>\nexit\n"},
	}

	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			findings := RunStaticValidation(map[string]string{"frr.conf": tc.cfg})
			assertHasRule(t, findings, RuleStaticLiteralSecret, "frr.conf")
		})
	}

	t.Run("warnings de segredo omitido são aceitos", func(t *testing.T) {
		cfg := strings.Join([]string{
			"frr defaults traditional",
			"key chain AUTH",
			" key 1",
			"  cryptographic-algorithm hmac-sha-256",
			"  ! WARNING: key 1 of AUTH has no key-string; set it on the router, never in this file",
			" exit",
			"exit",
			"router bgp 65100",
			" neighbor 10.0.0.2 remote-as 65200",
			" ! WARNING: neighbor 10.0.0.2 password is left out; add it on the router, never in this file",
			"exit",
		}, "\n") + "\n"
		findings := RunStaticValidation(map[string]string{"frr.conf": cfg})
		assertNoRule(t, findings, RuleStaticLiteralSecret)
	})
}

func TestStaticRuleInlineComment(t *testing.T) {
	cfg := "frr defaults traditional\nrouter bgp 65100\n neighbor 10.0.0.2 timers 3 9 ! fast keepalive\nexit\n"
	findings := RunStaticValidation(map[string]string{"frr.conf": cfg})
	assertHasRule(t, findings, RuleStaticInlineComment, "frr.conf")
}

func TestStaticRuleHeaderFRRVersion(t *testing.T) {
	cfg := "frr version 10.5.0\nfrr defaults traditional\n"
	findings := RunStaticValidation(map[string]string{"frr.conf": cfg})
	assertHasRule(t, findings, RuleStaticHeaderFRRVersion, "frr.conf")
}

func TestStaticRuleDeclarationOrder(t *testing.T) {
	cfg := strings.Join([]string{
		"router bgp 65100",
		" neighbor 10.0.0.2 remote-as 65200",
		" address-family ipv4 unicast",
		"  neighbor 10.0.0.2 route-map RM-LATE in",
		"  neighbor 10.0.0.2 prefix-list PL-LATE out",
		" exit-address-family",
		"exit",
		"ip prefix-list PL-LATE seq 5 permit 203.0.113.0/24",
		"route-map RM-LATE permit 10",
		"exit",
	}, "\n") + "\n"

	findings := RunStaticValidation(map[string]string{"frr.conf": cfg})
	assertHasRule(t, findings, RuleStaticDeclarationOrder, "frr.conf")
	assertNoRule(t, findings, RuleStaticDanglingRef)
}

func TestStaticRuleDanglingRefAllObjectTypes(t *testing.T) {
	cases := []struct {
		name     string
		cfg      string
		wantKind string
	}{
		{
			name:     "ip prefix-list",
			cfg:      "route-map RM permit 10\n match ip address prefix-list PL-MISS\nexit\n",
			wantKind: "ip prefix-list",
		},
		{
			name:     "ipv6 prefix-list",
			cfg:      "router bgp 65100\n neighbor 2001:db8::2 remote-as 65200\n address-family ipv6 unicast\n  neighbor 2001:db8::2 prefix-list PL6-MISS in\n exit-address-family\nexit\n",
			wantKind: "ipv6 prefix-list",
		},
		{
			name:     "access-list",
			cfg:      "route-map RM permit 10\n match ip address ACL-MISS\nexit\n",
			wantKind: "access-list",
		},
		{
			name:     "route-map",
			cfg:      "router bgp 65100\n neighbor 10.0.0.2 remote-as 65200\n address-family ipv4 unicast\n  neighbor 10.0.0.2 route-map RM-MISS out\n exit-address-family\nexit\n",
			wantKind: "route-map",
		},
		{
			name:     "bgp community-list",
			cfg:      "route-map RM permit 10\n match community CL-MISS\nexit\n",
			wantKind: "bgp community-list",
		},
		{
			name:     "bgp extcommunity-list",
			cfg:      "route-map RM permit 10\n match extcommunity ECL-MISS\nexit\n",
			wantKind: "bgp extcommunity-list",
		},
		{
			name:     "bgp large-community-list",
			cfg:      "route-map RM permit 10\n match large-community LCL-MISS\nexit\n",
			wantKind: "bgp large-community-list",
		},
		{
			name:     "bgp as-path access-list",
			cfg:      "route-map RM permit 10\n match as-path AS-MISS\nexit\n",
			wantKind: "bgp as-path access-list",
		},
		{
			name:     "key chain",
			cfg:      "interface eth1\n ip ospf authentication key-chain KC-MISS\nexit\n",
			wantKind: "key chain",
		},
		{
			name:     "bfd profile",
			cfg:      "interface eth1\n ip ospf bfd\n ip ospf bfd profile PROF-MISS\nexit\n",
			wantKind: "bfd profile",
		},
		{
			name:     "peer-group regular",
			cfg:      "router bgp 65100\n neighbor 10.0.0.2 peer-group PG-MISS\nexit\n",
			wantKind: "peer-group",
		},
		{
			name:     "peer-group unnumbered",
			cfg:      "router bgp 65100\n neighbor eth0 interface peer-group PG-MISS\nexit\n",
			wantKind: "peer-group",
		},
		{
			name:     "vrf",
			cfg:      "interface eth1 vrf VRF-MISS\nexit\n",
			wantKind: "vrf",
		},
		{
			name:     "ip prefix-list sob address-family sem indentação",
			cfg:      "router bgp 65100\n neighbor 10.0.0.2 remote-as 65200\naddress-family ipv4 unicast\n  neighbor 10.0.0.2 prefix-list PL-UNINDENTED-MISS in\n exit-address-family\n",
			wantKind: "ip prefix-list",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := RunStaticValidation(map[string]string{"frr.conf": tc.cfg})
			found := false
			for _, f := range findings {
				if f.Rule == RuleStaticDanglingRef && strings.Contains(f.Message, tc.wantKind) {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("esperava %s mencionando %q, got %#v", RuleStaticDanglingRef, tc.wantKind, findings)
			}
		})
	}
}

func TestStaticRuleConsistency(t *testing.T) {
	cases := []struct {
		name string
		arts map[string]string
	}{
		{
			name: "frr.conf ausente",
			arts: map[string]string{"vtysh.conf": "service integrated-vtysh-config\n"},
		},
		{
			name: "CIDR inválido em ip address",
			arts: map[string]string{"frr.conf": "interface eth1\n ip address 10.0.0.999/24\nexit\n"},
		},
		{
			name: "router-id 0.0.0.0 inválido",
			arts: map[string]string{"frr.conf": "router bgp 65100\n bgp router-id 0.0.0.0\nexit\n"},
		},
		{
			name: "ASN conflitante na mesma VRF",
			arts: map[string]string{"frr.conf": "router bgp 65100\nexit\nrouter bgp 65200\nexit\n"},
		},
		{
			name: "interface duplicada",
			arts: map[string]string{"frr.conf": "interface eth1\nexit\ninterface eth1\nexit\n"},
		},
		{
			name: "IP duplicado em interfaces diferentes",
			arts: map[string]string{"frr.conf": "interface eth1\n ip address 10.0.0.1/24\nexit\ninterface eth2\n ip address 10.0.0.1/24\nexit\n"},
		},
		{
			name: "instância IS-IS sem bloco router isis",
			arts: map[string]string{"frr.conf": "interface eth1\n ip router isis MISSING\nexit\n"},
		},
		{
			name: "conflito OSPF ip ospf area + network area",
			arts: map[string]string{"frr.conf": "interface eth1\n ip ospf area 0.0.0.0\nexit\nrouter ospf\n network 10.0.0.0/24 area 0.0.0.0\nexit\n"},
		},
		{
			name: "remote-as conflitante para mesmo peer",
			arts: map[string]string{"frr.conf": "router bgp 65100\n neighbor 10.0.0.2 remote-as 65200\n neighbor 10.0.0.2 remote-as 65300\nexit\n"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := RunStaticValidation(tc.arts)
			assertHasRule(t, findings, RuleStaticConsistency, "frr.conf")
		})
	}
}

func TestStaticRuleDaemonsFile(t *testing.T) {
	ospfFRR := "interface eth1\n ip ospf area 0.0.0.0\n ip ospf bfd\nexit\nrouter ospf\n ospf router-id 10.0.0.1\nexit\n"

	t.Run("rejeita sintaxe enable", func(t *testing.T) {
		findings := RunStaticValidation(map[string]string{
			"frr.conf": ospfFRR,
			"daemons":  "enable zebra\nenable ospfd\nenable bfdd\n",
		})
		assertHasRule(t, findings, RuleStaticDaemonsFile, "daemons")
	})

	t.Run("rejeita daemon obrigatório desabilitado", func(t *testing.T) {
		findings := RunStaticValidation(map[string]string{
			"frr.conf": ospfFRR,
			"daemons":  "zebra=yes\nospfd=yes\nbfdd=no\n",
		})
		assertHasRule(t, findings, RuleStaticDaemonsFile, "daemons")
	})

	t.Run("rejeita valor diferente de yes|no", func(t *testing.T) {
		findings := RunStaticValidation(map[string]string{
			"frr.conf": ospfFRR,
			"daemons":  "zebra=true\nospfd=yes\nbfdd=yes\n",
		})
		assertHasRule(t, findings, RuleStaticDaemonsFile, "daemons")
	})

	t.Run("aceita daemons válidos", func(t *testing.T) {
		findings := RunStaticValidation(map[string]string{
			"frr.conf": ospfFRR,
			"daemons":  "zebra=yes\nospfd=yes\nbfdd=yes\nbgpd=no\n",
		})
		assertNoRule(t, findings, RuleStaticDaemonsFile)
	})
}

func TestStaticRuleVtyshConf(t *testing.T) {
	frr := "frr defaults traditional\nhostname R1\n"

	t.Run("rejeita ausência de service integrated-vtysh-config", func(t *testing.T) {
		findings := RunStaticValidation(map[string]string{
			"frr.conf":   frr,
			"vtysh.conf": "hostname R1\n",
		})
		assertHasRule(t, findings, RuleStaticVtyshConf, "vtysh.conf")
	})

	t.Run("rejeita no service integrated-vtysh-config", func(t *testing.T) {
		findings := RunStaticValidation(map[string]string{
			"frr.conf":   frr,
			"vtysh.conf": "no service integrated-vtysh-config\n",
		})
		assertHasRule(t, findings, RuleStaticVtyshConf, "vtysh.conf")
	})

	t.Run("aceita service integrated-vtysh-config", func(t *testing.T) {
		findings := RunStaticValidation(map[string]string{
			"frr.conf":   frr,
			"vtysh.conf": "service integrated-vtysh-config\n",
		})
		assertNoRule(t, findings, RuleStaticVtyshConf)
	})
}

func TestRunValidateStageCombinesAndDeduplicatesWithDaemonReport(t *testing.T) {
	run := NewRunStore(filepath.Join(t.TempDir(), "runs", "builder"))
	frrWithMissingRM := strings.Join([]string{
		"router bgp 65100",
		" neighbor 10.0.0.2 remote-as 65200",
		" address-family ipv4 unicast",
		"  neighbor 10.0.0.2 route-map RM-MISSING out",
		" exit-address-family",
		"exit",
	}, "\n") + "\n"

	if _, err := run.WriteArtifact(StageRender, "frr.conf", []byte(frrWithMissingRM)); err != nil {
		t.Fatal(err)
	}

	var gotMode validate.Mode
	var gotStrict bool

	outcome, err := RunValidateStage(context.Background(), run, ValidateOptions{
		RoundTrip: 1,
		DaemonValidator: func(ctx context.Context, configText string, opts validate.Options) (*validate.Report, error) {
			gotMode = opts.Mode
			gotStrict = opts.Strict
			return &validate.Report{
				Pass: true,
				Mode: validate.ModeDaemon,
				Findings: []validate.Finding{
					{
						Severity: validate.SeverityWarning,
						File:     "frr.conf",
						Rule:     validate.RuleMissingRouteMap,
						Message:  "The route-map 'RM-MISSING' does not exist.",
					},
					{
						Severity: validate.SeverityWarning,
						File:     "frr.conf",
						Rule:     validate.RuleMissingRouteMap,
						Message:  "The route-map 'RM-OTHER' does not exist.",
					},
					{
						Severity: validate.SeverityInfo,
						File:     "frr.conf",
						Rule:     validate.RuleDaemonNotice,
						Message:  "Graceful Restart configuration changed",
					},
				},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("RunValidateStage() error = %v", err)
	}
	if gotMode != validate.ModeDaemon {
		t.Errorf("DaemonValidator mode = %q, want %q", gotMode, validate.ModeDaemon)
	}
	if gotStrict {
		t.Error("DaemonValidator Strict = true, want false")
	}
	if outcome.Report.Pass {
		t.Fatal("esperava Pass=false por causa do static.dangling_ref")
	}
	if outcome.Report.Mode != ValidateModeDaemon || outcome.Report.Degraded {
		t.Errorf("esperava mode=daemon, degraded=false; got %+v", outcome.Report)
	}
	if outcome.Report.RoundTrip != 1 {
		t.Errorf("RoundTrip = %d, want 1", outcome.Report.RoundTrip)
	}
	if outcome.Warning != "" {
		t.Errorf("Warning inesperado sem degradação: %q", outcome.Warning)
	}

	// RM-MISSING deve aparecer apenas como static.dangling_ref (deduplicado);
	// RM-OTHER (não coberto pelo passe estático) continua presente.
	var rules []string
	for _, f := range outcome.Report.Findings {
		rules = append(rules, f.Rule+":"+f.Message)
		if f.Rule == validate.RuleMissingRouteMap && strings.Contains(f.Message, "RM-MISSING") {
			t.Errorf("validate.RuleMissingRouteMap para RM-MISSING deveria ter sido deduplicado: %+v", f)
		}
	}
	assertHasRule(t, outcome.Report.Findings, RuleStaticDanglingRef, "frr.conf")
	assertHasRule(t, outcome.Report.Findings, validate.RuleMissingRouteMap, "frr.conf")
	assertHasRule(t, outcome.Report.Findings, validate.RuleDaemonNotice, "frr.conf")

	// Confirma serialização de report.json e compatibilidade com ExtractJSONField(`findings`).
	raw, err := run.ReadArtifact(StageValidate, "report.json")
	if err != nil {
		t.Fatalf("ReadArtifact report.json: %v", err)
	}
	var disk ValidationReport
	if err := json.Unmarshal(raw, &disk); err != nil {
		t.Fatalf("report.json inválido: %v", err)
	}
	if disk.Pass || disk.Mode != ValidateModeDaemon || disk.RoundTrip != 1 {
		t.Errorf("report.json em disco inesperado: %+v", disk)
	}
	extracted, err := ExtractJSONField(raw, "findings")
	if err != nil {
		t.Fatalf("ExtractJSONField(findings) falhou: %v", err)
	}
	if !strings.Contains(extracted, RuleStaticDanglingRef) {
		t.Errorf("findings extraído não contém %s: %s", RuleStaticDanglingRef, extracted)
	}
	_ = rules
}

func TestRunValidateStageDaemonWarningsDoNotFailPass(t *testing.T) {
	run := NewRunStore(filepath.Join(t.TempDir(), "runs", "builder"))
	if _, err := run.WriteArtifact(StageRender, "frr.conf", []byte("frr defaults traditional\nhostname R1\n")); err != nil {
		t.Fatal(err)
	}

	outcome, err := RunValidateStage(context.Background(), run, ValidateOptions{
		DaemonValidator: func(ctx context.Context, configText string, opts validate.Options) (*validate.Report, error) {
			return &validate.Report{
				Pass: true,
				Mode: validate.ModeDaemon,
				Findings: []validate.Finding{
					{Severity: validate.SeverityWarning, File: "frr.conf", Rule: validate.RuleDeprecatedCommand, Message: "deprecated"},
				},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("RunValidateStage() error = %v", err)
	}
	if !outcome.Report.Pass {
		t.Fatalf("warnings não devem reprovar Pass com Strict=false: %+v", outcome.Report)
	}
}

func TestRunValidateStageDegradesWhenContainerUnavailable(t *testing.T) {
	cases := []struct {
		name     string
		frrConf  string
		injErr   error
		wantPass bool
	}{
		{
			name:     "runtime indisponível com config estática limpa",
			frrConf:  "frr defaults traditional\nhostname R1\n",
			injErr:   fmt.Errorf("%w: podman not found", container.ErrRuntimeUnavailable),
			wantPass: true,
		},
		{
			name:     "imagem ausente não mascara erro estático",
			frrConf:  "frr version 10.5.0\nfrr defaults traditional\n",
			injErr:   fmt.Errorf("%w: quay.io/frrouting/frr:10.5.0", container.ErrImageMissing),
			wantPass: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			run := NewRunStore(filepath.Join(t.TempDir(), "runs", "builder"))
			if _, err := run.WriteArtifact(StageRender, "frr.conf", []byte(tc.frrConf)); err != nil {
				t.Fatal(err)
			}

			calls := 0
			outcome, err := RunValidateStage(context.Background(), run, ValidateOptions{
				DaemonValidator: func(ctx context.Context, configText string, opts validate.Options) (*validate.Report, error) {
					calls++
					if opts.Mode != validate.ModeDaemon {
						t.Errorf("nunca deve tentar ModeGrammar: got mode=%q", opts.Mode)
					}
					return nil, tc.injErr
				},
			})
			if err != nil {
				t.Fatalf("degradação não deve retornar erro: %v", err)
			}
			if calls != 1 {
				t.Errorf("DaemonValidator deveria ser chamado 1 vez (sem retry em ModeGrammar), foi chamado %d", calls)
			}
			if outcome.Report.Pass != tc.wantPass {
				t.Errorf("Pass = %v, want %v (findings=%#v)", outcome.Report.Pass, tc.wantPass, outcome.Report.Findings)
			}
			if outcome.Report.Mode != ValidateModeStatic || !outcome.Report.Degraded || outcome.Report.Reason == "" {
				t.Errorf("esperava mode=static, degraded=true, reason preenchido; got %+v", outcome.Report)
			}
			if outcome.Warning == "" {
				t.Error("esperava Warning não vazio na degradação")
			}
		})
	}
}

func TestRunValidateStageHonorsContextCancel(t *testing.T) {
	run := NewRunStore(filepath.Join(t.TempDir(), "runs", "builder"))
	if _, err := run.WriteArtifact(StageRender, "frr.conf", []byte("frr defaults traditional\n")); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := RunValidateStage(ctx, run, ValidateOptions{
		DaemonValidator: func(ctx context.Context, configText string, opts validate.Options) (*validate.Report, error) {
			t.Fatal("não deveria invocar DaemonValidator com contexto já cancelado")
			return nil, nil
		},
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("esperava context.Canceled, got %v", err)
	}
}

func assertHasRule(t *testing.T, findings []validate.Finding, rule, file string) {
	t.Helper()
	for _, f := range findings {
		if f.Rule == rule && (file == "" || f.File == file) {
			if f.Severity != validate.SeverityError && strings.HasPrefix(rule, "static.") {
				t.Errorf("regra estática %s deveria ter SeverityError, got %q", rule, f.Severity)
			}
			return
		}
	}
	var got []string
	for _, f := range findings {
		got = append(got, fmt.Sprintf("%s(%s:%d)", f.Rule, f.File, f.Line))
	}
	slices.Sort(got)
	t.Fatalf("regra esperada %q (file=%q) não encontrada em %v", rule, file, got)
}

func assertNoRule(t *testing.T, findings []validate.Finding, rule string) {
	t.Helper()
	for _, f := range findings {
		if f.Rule == rule {
			t.Fatalf("regra inesperada %q encontrada: %#v", rule, f)
		}
	}
}

func TestStaticGeneralFRRStructuralChecks(t *testing.T) {
	cases := []struct {
		name     string
		cfg      string
		wantSub  string
		wantPass bool
	}{
		{
			name:    "duplicata de router bgp na mesma VRF (default)",
			cfg:     "frr defaults traditional\nhostname r1\n!\nrouter bgp 65001\n bgp router-id 10.0.0.1\nexit\n!\nrouter bgp 65001\n bgp router-id 10.0.0.2\nexit\n",
			wantSub: "bloco 'router bgp' duplicado",
		},
		{
			name:     "router bgp em VRFs distintas é permitido",
			cfg:      "frr defaults traditional\nhostname r1\nvrf RED\nexit-vrf\n!\nrouter bgp 65001\n bgp router-id 10.0.0.1\nexit\n!\nrouter bgp 65001 vrf RED\n bgp router-id 10.0.0.2\nexit\n",
			wantPass: true,
		},
		{
			name:    "address-family duplicada no mesmo router bgp",
			cfg:     "frr defaults traditional\nhostname r1\nrouter bgp 65001\n bgp router-id 10.0.0.1\n address-family ipv4 unicast\n exit-address-family\n address-family ipv4 unicast\n exit-address-family\nexit\n",
			wantSub: "bloco 'address-family ipv4 unicast' duplicado",
		},
		{
			name:    "description solta em router bgp",
			cfg:     "frr defaults traditional\nhostname r1\nrouter bgp 65001\n description invalida\nexit\n",
			wantSub: "'description' solto",
		},
		{
			name:    "network fora de address-family",
			cfg:     "frr defaults traditional\nhostname r1\nrouter bgp 65001\n bgp router-id 10.0.0.1\n network 10.1.0.0/24\nexit\n",
			wantSub: "fora de 'address-family'",
		},
		{
			name:    "neighbor route-reflector-client fora de address-family",
			cfg:     "frr defaults traditional\nhostname rr\nrouter bgp 65001\n bgp router-id 10.0.0.1\n neighbor 10.0.0.2 remote-as 65001\n neighbor 10.0.0.2 route-reflector-client\nexit\n",
			wantSub: "deve ficar dentro de 'address-family",
		},
		{
			name:    "neighbor remote-as dentro de address-family",
			cfg:     "frr defaults traditional\nhostname leaf1\nrouter bgp 65001\n bgp router-id 10.255.0.11\n address-family ipv4 unicast\n  neighbor 10.255.0.1 remote-as 65001\n  neighbor 10.255.0.1 activate\n exit-address-family\nexit\n",
			wantSub: "deve ficar no nível global de 'router bgp', ANTES de 'address-family ipv4 unicast'",
		},
		{
			name:    "neighbor configurado antes de remote-as ou peer-group",
			cfg:     "frr defaults traditional\nhostname rr\nrouter bgp 65001\n bgp router-id 10.0.0.1\n neighbor 10.0.0.2 update-source lo\n neighbor 10.0.0.2 remote-as 65001\nexit\n",
			wantSub: "antes de declarar 'neighbor 10.0.0.2 remote-as",
		},
		{
			name:     "neighbor com peer-group declarado antes de update-source é permitido",
			cfg:      "frr defaults traditional\nhostname rr\nrouter bgp 65001\n bgp router-id 10.0.0.1\n neighbor CLIENTS peer-group\n neighbor CLIENTS remote-as 65001\n neighbor 10.0.0.2 peer-group CLIENTS\n neighbor 10.0.0.2 update-source lo\nexit\n",
			wantPass: true,
		},
		{
			name:    "neighbor com hostname em remote-as é rejeitado",
			cfg:     "frr defaults traditional\nhostname rr1\nrouter bgp 65001\n bgp router-id 1.1.1.1\n neighbor rr2 remote-as 65001\nexit\n",
			wantSub: "não é um endereço IPv4/IPv6 válido nem um peer-group declarado",
		},
		{
			name:    "neighbor com CIDR com barra em remote-as é rejeitado",
			cfg:     "frr defaults traditional\nhostname rr1\nrouter bgp 65001\n bgp router-id 1.1.1.1\n neighbor 198.51.100.1/30 remote-as 64500\nexit\n",
			wantSub: "não é um endereço IPv4/IPv6 válido nem um peer-group declarado",
		},
		{
			name:    "neighbor com hostname em peer-group <GROUP> é rejeitado",
			cfg:     "frr defaults traditional\nhostname rr1\nrouter bgp 65001\n bgp router-id 1.1.1.1\n neighbor CLIENTS peer-group\n neighbor leaf1 peer-group CLIENTS\nexit\n",
			wantSub: "deve ser um endereço IPv4/IPv6 válido",
		},
		{
			name:     "BGP unnumbered com interface remote-as é permitido",
			cfg:      "frr defaults traditional\nhostname leaf1\nrouter bgp 65001\n bgp router-id 10.0.0.1\n neighbor eth0 interface remote-as external\nexit\n",
			wantPass: true,
		},
		{
			name:    "neighbor remote-as encadeado com description na mesma linha é rejeitado",
			cfg:     "frr defaults traditional\nhostname rr1\nrouter bgp 65001\n bgp router-id 10.0.0.1\n neighbor 10.0.0.2 remote-as 65001 description iBGP Peer RR2\nexit\n",
			wantSub: "não aceita argumentos extras na mesma linha",
		},
		{
			name:    "neighbor peer-group encadeado com description na mesma linha é rejeitado",
			cfg:     "frr defaults traditional\nhostname rr1\nrouter bgp 65001\n bgp router-id 10.0.0.1\n neighbor CLIENTS peer-group\n neighbor 10.0.1.1 peer-group CLIENTS description Leaf1\nexit\n",
			wantSub: "não aceita argumentos extras na mesma linha",
		},
		{
			name:    "neighbor activate encadeado com route-reflector-client na mesma linha é rejeitado",
			cfg:     "frr defaults traditional\nhostname rr1\nrouter bgp 65001\n bgp router-id 10.0.0.1\n neighbor 10.0.1.1 remote-as 65001\n address-family ipv4 unicast\n  neighbor 10.0.1.1 activate route-reflector-client\n exit-address-family\nexit\n",
			wantSub: "não aceita argumentos extras na mesma linha",
		},
		{
			name:    "neighbor update-source encadeado com bfd na mesma linha é rejeitado",
			cfg:     "frr defaults traditional\nhostname rr1\nrouter bgp 65001\n bgp router-id 10.0.0.1\n neighbor 10.0.0.2 remote-as 65001\n neighbor 10.0.0.2 update-source lo bfd\nexit\n",
			wantSub: "não aceita argumentos extras na mesma linha",
		},
		{
			name:     "neighbor remote-as e description em linhas separadas são aceitos",
			cfg:      "frr defaults traditional\nhostname rr1\nrouter bgp 65001\n bgp router-id 10.0.0.1\n neighbor 10.0.0.2 remote-as 65001\n neighbor 10.0.0.2 description iBGP Peer RR2\n neighbor 10.0.0.2 update-source lo\n address-family ipv4 unicast\n  neighbor 10.0.0.2 activate\n  neighbor 10.0.0.2 route-reflector-client\n exit-address-family\nexit\n",
			wantPass: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := RunStaticValidation(map[string]string{"frr.conf": tc.cfg})
			if tc.wantPass {
				assertNoRule(t, findings, RuleStaticConsistency)
				return
			}
			matched := false
			for _, f := range findings {
				if f.Rule == RuleStaticConsistency && strings.Contains(f.Message, tc.wantSub) {
					matched = true
					break
				}
			}
			if !matched {
				t.Fatalf("esperava %s contendo %q, obteve %#v", RuleStaticConsistency, tc.wantSub, findings)
			}
		})
	}
}

func TestRunValidateStageMultiDevice(t *testing.T) {
	run := NewRunStore(filepath.Join(t.TempDir(), "runs", "builder"))
	err := run.ReplaceStageArtifacts(StageRender, map[string][]byte{
		"rr/frr.conf": []byte("frr defaults traditional\nhostname rr\nservice integrated-vtysh-config\n!\nrouter bgp 65001\n bgp router-id 10.0.0.1\n neighbor 10.0.0.2 remote-as 65001\n address-family ipv4 unicast\n  neighbor 10.0.0.2 activate\n  neighbor 10.0.0.2 route-reflector-client\n exit-address-family\nexit\n!\n"),
		"c1/frr.conf": []byte("frr defaults traditional\nhostname c1\nservice integrated-vtysh-config\n!\nrouter bgp 65001\n bgp router-id 10.0.0.2\n neighbor 10.0.0.1 remote-as 65001\n address-family ipv4 unicast\n  neighbor 10.0.0.1 activate\n exit-address-family\nexit\n!\n"),
	})
	if err != nil {
		t.Fatalf("ReplaceStageArtifacts: %v", err)
	}

	var validatedHosts []string
	outcome, err := RunValidateStage(context.Background(), run, ValidateOptions{
		DaemonValidator: func(_ context.Context, cfg string, opts validate.Options) (*validate.Report, error) {
			switch {
			case strings.Contains(cfg, "hostname c1"):
				validatedHosts = append(validatedHosts, "c1")
				return &validate.Report{
					Mode: validate.ModeDaemon,
					Findings: []validate.Finding{{
						Severity: validate.SeverityError,
						Daemon:   "bgpd",
						Line:     7,
						Rule:     "daemon.bgpd",
						Message:  "simulated error on c1",
					}},
				}, nil
			case strings.Contains(cfg, "hostname rr"):
				validatedHosts = append(validatedHosts, "rr")
				return &validate.Report{Mode: validate.ModeDaemon}, nil
			default:
				return nil, fmt.Errorf("unexpected config")
			}
		},
	})
	if err != nil {
		t.Fatalf("RunValidateStage multi-device: %v", err)
	}
	if !slices.Equal(validatedHosts, []string{"c1", "rr"}) {
		t.Errorf("validatedHosts = %v, want [c1 rr]", validatedHosts)
	}
	if outcome.Report.Pass {
		t.Fatalf("esperava Pass=false quando c1/frr.conf falhou no daemon")
	}
	assertHasRule(t, outcome.Report.Findings, "daemon.bgpd", "c1/frr.conf")
}

func TestCombineValidationFindingsSuppressesCascadingPeerErrors(t *testing.T) {
	staticFindings := RunStaticValidation(map[string]string{
		"rr1/frr.conf": strings.Join([]string{
			"frr defaults traditional",
			"hostname rr1",
			"router bgp 65001",
			" bgp router-id 10.0.0.1",
			" neighbor 198.51.100.1 remote-as 64500 description Peer A",
			" address-family ipv4 unicast",
			"  neighbor 198.51.100.1 activate",
			" exit-address-family",
			"exit",
		}, "\n") + "\n",
	})

	daemonFindings := []validate.Finding{
		{
			Severity: validate.SeverityError,
			File:     "rr1/frr.conf",
			Line:     5,
			Daemon:   "vtysh",
			Rule:     validate.RuleSyntax,
			Message:  "Unknown command[28]:  neighbor 198.51.100.1 remote-as 64500 description Peer A",
		},
		{
			Severity: validate.SeverityError,
			File:     "rr1/frr.conf",
			Line:     7,
			Daemon:   "bgpd",
			Rule:     validate.RuleDaemonReject,
			Message:  "% Specify remote-as or peer-group commands first (neighbor 198.51.100.1 activate)",
		},
		{
			// Peer diferente que realmente não tem declaração deve ser preservado.
			Severity: validate.SeverityError,
			File:     "rr1/frr.conf",
			Line:     8,
			Daemon:   "bgpd",
			Rule:     validate.RuleDaemonReject,
			Message:  "% Specify remote-as or peer-group commands first (neighbor 10.0.0.99 activate)",
		},
		{
			// Mesmo IP em outro arquivo sem falha de declaração deve ser preservado.
			Severity: validate.SeverityError,
			File:     "rr2/frr.conf",
			Line:     8,
			Daemon:   "bgpd",
			Rule:     validate.RuleDaemonReject,
			Message:  "% Specify remote-as or peer-group commands first (neighbor 198.51.100.1 activate)",
		},
	}

	combined := CombineValidationFindings(staticFindings, daemonFindings)

	assertHasRule(t, combined, RuleStaticConsistency, "rr1/frr.conf")
	assertHasRule(t, combined, validate.RuleSyntax, "rr1/frr.conf")

	var preservedOtherPeer, preservedOtherFile bool
	for _, f := range combined {
		if f.Rule == validate.RuleDaemonReject && f.File == "rr1/frr.conf" && strings.Contains(f.Message, "198.51.100.1") {
			t.Errorf("erro em cascata do bgpd para 198.51.100.1 em rr1/frr.conf deveria ter sido suprimido: %+v", f)
		}
		if f.Rule == validate.RuleDaemonReject && f.File == "rr1/frr.conf" && strings.Contains(f.Message, "10.0.0.99") {
			preservedOtherPeer = true
		}
		if f.Rule == validate.RuleDaemonReject && f.File == "rr2/frr.conf" && strings.Contains(f.Message, "198.51.100.1") {
			preservedOtherFile = true
		}
	}
	if !preservedOtherPeer {
		t.Errorf("erro legítimo de peer sem remote-as em rr1/frr.conf não foi preservado: %#v", combined)
	}
	if !preservedOtherFile {
		t.Errorf("erro legítimo em rr2/frr.conf não foi preservado: %#v", combined)
	}
}
