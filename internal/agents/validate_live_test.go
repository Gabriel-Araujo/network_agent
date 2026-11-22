package agents

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Gabriel-Araujo/network_agent/internal/frr/container"
	"github.com/Gabriel-Araujo/network_agent/internal/frr/validate"
)

func requireLiveContainerRuntime(t *testing.T) *container.Runtime {
	t.Helper()
	if os.Getenv(container.EnvLive) != "1" {
		t.Skipf("teste ao vivo FRR: defina %s=1 para rodar contra o Podman/Docker local", container.EnvLive)
	}
	rt, err := container.Resolve(container.Options{})
	if err != nil {
		t.Fatalf("%s=1 definido, mas falha ao resolver container runtime: %v", container.EnvLive, err)
	}
	if err := rt.Check(context.Background()); err != nil {
		t.Fatalf("%s=1 definido, mas verificação de runtime/imagem falhou: %v", container.EnvLive, err)
	}
	return rt
}

func TestLiveValidateStageWithPodman(t *testing.T) {
	rt := requireLiveContainerRuntime(t)

	t.Run("frr.conf válido passa em Carga em daemon sem achados", func(t *testing.T) {
		run := NewRunStore(filepath.Join(t.TempDir(), "runs", "builder"))
		cfg := strings.Join([]string{
			"frr defaults traditional",
			"hostname R1-LIVE",
			"log syslog informational",
			"!",
			"ip prefix-list PL-OUT seq 5 permit 203.0.113.0/24",
			"ip prefix-list PL-OUT seq 10 deny any",
			"ip prefix-list PL-IN seq 5 permit 0.0.0.0/0",
			"!",
			"router bgp 65100",
			" bgp router-id 10.255.0.1",
			" no bgp default ipv4-unicast",
			" neighbor 198.51.100.2 remote-as 65200",
			" neighbor 198.51.100.2 description Upstream ISP",
			" address-family ipv4 unicast",
			"  neighbor 198.51.100.2 activate",
			"  neighbor 198.51.100.2 prefix-list PL-IN in",
			"  neighbor 198.51.100.2 prefix-list PL-OUT out",
			"  network 203.0.113.0/24",
			" exit-address-family",
			"exit",
			"!",
		}, "\n") + "\n"

		if _, err := run.WriteArtifact(StageRender, "frr.conf", []byte(cfg)); err != nil {
			t.Fatal(err)
		}
		if _, err := run.WriteArtifact(StageRender, "daemons", []byte("zebra=yes\nbgpd=yes\n")); err != nil {
			t.Fatal(err)
		}
		if _, err := run.WriteArtifact(StageRender, "vtysh.conf", []byte("service integrated-vtysh-config\n")); err != nil {
			t.Fatal(err)
		}

		outcome, err := RunValidateStage(context.Background(), run, ValidateOptions{})
		if err != nil {
			t.Fatalf("RunValidateStage() error = %v", err)
		}
		if !outcome.Report.Pass {
			t.Fatalf("esperava Pass=true, recebeu findings=%#v", outcome.Report.Findings)
		}
		if outcome.Report.Mode != ValidateModeDaemon || outcome.Report.Degraded {
			t.Errorf("esperava mode=daemon degraded=false, got %+v", outcome.Report)
		}
		if len(outcome.Report.Findings) != 0 {
			t.Errorf("esperava 0 findings, got %#v", outcome.Report.Findings)
		}
	})

	t.Run("defeito semântico é rejeitado pelo daemon bgpd", func(t *testing.T) {
		run := NewRunStore(filepath.Join(t.TempDir(), "runs", "builder"))
		cfg := strings.Join([]string{
			"frr defaults traditional",
			"router bgp 65100",
			" neighbor 10.0.0.2 description peer-sem-remote-as",
			"exit",
		}, "\n") + "\n"

		if _, err := run.WriteArtifact(StageRender, "frr.conf", []byte(cfg)); err != nil {
			t.Fatal(err)
		}

		outcome, err := RunValidateStage(context.Background(), run, ValidateOptions{})
		if err != nil {
			t.Fatalf("RunValidateStage() error = %v", err)
		}
		if outcome.Report.Pass {
			t.Fatalf("esperava Pass=false para defeito semântico, got %+v", outcome.Report)
		}
		if outcome.Report.Mode != ValidateModeDaemon || outcome.Report.Degraded {
			t.Errorf("esperava mode=daemon degraded=false, got %+v", outcome.Report)
		}
		assertHasRule(t, outcome.Report.Findings, validate.RuleDaemonReject, "frr.conf")
	})

	t.Run("sobreposição missing-route-map é deduplicada em favor de static.dangling_ref", func(t *testing.T) {
		run := NewRunStore(filepath.Join(t.TempDir(), "runs", "builder"))
		cfg := strings.Join([]string{
			"frr defaults traditional",
			"router bgp 65100",
			" neighbor 10.0.0.2 remote-as 65200",
			" address-family ipv4 unicast",
			"  neighbor 10.0.0.2 route-map RM-MISSING out",
			" exit-address-family",
			"exit",
		}, "\n") + "\n"

		if _, err := run.WriteArtifact(StageRender, "frr.conf", []byte(cfg)); err != nil {
			t.Fatal(err)
		}

		outcome, err := RunValidateStage(context.Background(), run, ValidateOptions{})
		if err != nil {
			t.Fatalf("RunValidateStage() error = %v", err)
		}
		if outcome.Report.Pass {
			t.Fatalf("esperava Pass=false para route-map pendente, got %+v", outcome.Report)
		}
		assertHasRule(t, outcome.Report.Findings, RuleStaticDanglingRef, "frr.conf")
		assertNoRule(t, outcome.Report.Findings, validate.RuleMissingRouteMap)
	})

	// Confirma ausência de containers órfãos encerrados (status=exited evita
	// falso positivo com containers ativos de ./internal/frr/... quando go test
	// executa pacotes em paralelo).
	res, err := rt.Exec(context.Background(), "ps", "-a", "--filter", "label="+container.LabelManaged+"=true", "--filter", "status=exited", "--format", "{{.ID}}")
	if err != nil {
		t.Fatalf("falha ao verificar containers órfãos: %v (%s)", err, res.Stderr)
	}
	if orphans := strings.TrimSpace(res.Stdout); orphans != "" {
		t.Fatalf("containers órfãos encontrados após 05-validate ao vivo: %s", orphans)
	}
}
