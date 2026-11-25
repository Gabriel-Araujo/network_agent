package agents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/Gabriel-Araujo/network_agent/internal/frr/container"
	"github.com/Gabriel-Araujo/network_agent/internal/frr/validate"
)

const (
	// ValidateModeDaemon indica validação completa (Carga em daemon + passe estático).
	ValidateModeDaemon = string(validate.ModeDaemon)
	// ValidateModeStatic indica validação degradada (passe estático apenas,
	// sem container runtime ou imagem FRR disponível).
	ValidateModeStatic = "static"
)

// ValidationReport é o artefato 05-validate/report.json gravado na Run tree.
type ValidationReport struct {
	Pass      bool               `json:"pass"`
	Mode      string             `json:"mode"`
	Degraded  bool               `json:"degraded"`
	Reason    string             `json:"reason"`
	RoundTrip int                `json:"round_trip"`
	Findings  []validate.Finding `json:"findings"`
}

// DaemonValidatorFunc executa a Carga em daemon (validate.ModeDaemon) sobre
// frr.conf. Costura injetável para testes unitários offline.
type DaemonValidatorFunc func(ctx context.Context, configText string, opts validate.Options) (*validate.Report, error)

// ValidateOptions configura a execução do Stage 05-validate.
type ValidateOptions struct {
	RoundTrip       int
	DaemonValidator DaemonValidatorFunc
	Runtime         container.Options
	Timeout         time.Duration
}

// ValidateOutcome resume a execução do Stage 05-validate.
type ValidateOutcome struct {
	Report       ValidationReport
	ArtifactPath string
	Warning      string
}

var (
	daemonMissingRouteMapRE = regexp.MustCompile(`The route-map '([^']+)' does not exist`)
	staticMissingRouteMapRE = regexp.MustCompile(`^route-map "([^"]+)" `)
	staticPeerDeclErrRE     = regexp.MustCompile(`'neighbor\s+(\S+)\s+(?:interface\s+(?:v6only\s+)?)?(?:remote-as|peer-group)\s+[^<][^']*'`)
	daemonPeerDeclSyntaxRE  = regexp.MustCompile(`Unknown command(?:\[\d+\])?:\s*neighbor\s+(\S+)\s+(?:interface\s+(?:v6only\s+)?)?(?:remote-as|peer-group)\b`)
	daemonSpecifyRemoteASRE = regexp.MustCompile(`Specify remote-as or peer-group commands first \(neighbor\s+(\S+)\b`)
)

// RunValidateStage executa o Stage 05-validate (`executor: script`): lê todos
// os artefatos de 04-render/, executa o passe estático de 9 regras e a Carga em
// daemon (`validate.ModeDaemon`, `Strict: false`), degrada explicitamente para
// passe estático apenas quando container runtime/imagem estão indisponíveis
// (nunca tentando ModeGrammar), deduplica sobreposições conhecidas e grava
// 05-validate/report.json.
func RunValidateStage(ctx context.Context, run *RunStore, opts ValidateOptions) (*ValidateOutcome, error) {
	if run == nil {
		return nil, fmt.Errorf("agents: RunStore obrigatório para %s", StageValidate)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	names, err := run.ListArtifacts(StageRender)
	if err != nil {
		return nil, fmt.Errorf("agents: %s listando artefatos de %s: %w", StageValidate, StageRender, err)
	}

	artifacts := make(map[string]string, len(names))
	for _, name := range names {
		text, rErr := run.ReadArtifactText(StageRender, name)
		if rErr != nil {
			return nil, fmt.Errorf("agents: %s lendo %s/%s: %w", StageValidate, StageRender, name, rErr)
		}
		artifacts[name] = text
	}

	staticFindings := RunStaticValidation(artifacts)

	mode := ValidateModeDaemon
	degraded := false
	reason := ""
	warning := ""
	var daemonFindings []validate.Finding

	var frrPaths []string
	for _, name := range names {
		_, base, err := splitArtifactPath(name)
		if err == nil && base == "frr.conf" && strings.TrimSpace(artifacts[name]) != "" {
			frrPaths = append(frrPaths, name)
		}
	}

	if len(frrPaths) > 0 {
		validatorFn := opts.DaemonValidator
		if validatorFn == nil {
			validatorFn = validate.Check
		}

		for _, frrPath := range frrPaths {
			rep, vErr := validatorFn(ctx, artifacts[frrPath], validate.Options{
				Mode:    validate.ModeDaemon,
				Strict:  false,
				File:    frrPath,
				Runtime: opts.Runtime,
				Timeout: opts.Timeout,
			})
			if vErr != nil {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				if errors.Is(vErr, container.ErrRuntimeUnavailable) || errors.Is(vErr, container.ErrImageMissing) {
					mode = ValidateModeStatic
					degraded = true
					reason = vErr.Error()
					warning = fmt.Sprintf("Stage %s degradado para passe estático apenas (%s): Carga em daemon FRR não foi executada.", StageValidate, reason)
					break
				}
				return nil, fmt.Errorf("agents: %s falha operacional na Carga em daemon (%s): %w", StageValidate, frrPath, vErr)
			}
			if rep != nil {
				for _, f := range rep.Findings {
					if strings.TrimSpace(f.File) == "" {
						f.File = frrPath
					}
					daemonFindings = append(daemonFindings, f)
				}
			}
		}
	} else {
		// Sem frr.conf não há como carregar no daemon; o passe estático já
		// emitiu SeverityError em static.consistency.
		mode = ValidateModeStatic
	}

	combined := CombineValidationFindings(staticFindings, daemonFindings)
	pass := validate.ComputePass(combined, false)

	report := ValidationReport{
		Pass:      pass,
		Mode:      mode,
		Degraded:  degraded,
		Reason:    reason,
		RoundTrip: opts.RoundTrip,
		Findings:  combined,
	}

	payload, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("agents: serializando report.json: %w", err)
	}
	payload = append(payload, '\n')

	artifactPath, err := run.WriteArtifact(StageValidate, "report.json", payload)
	if err != nil {
		return nil, fmt.Errorf("agents: gravando %s/report.json: %w", StageValidate, err)
	}

	return &ValidateOutcome{
		Report:       report,
		ArtifactPath: artifactPath,
		Warning:      warning,
	}, nil
}

// CombineValidationFindings combina os achados do passe estático e da Carga em
// daemon, deduplicando sobreposições conhecidas:
//   - validate.RuleMissingRouteMap é descartado quando static.dangling_ref ou
//     static.declaration_order já acusa o mesmo route-map (mantendo o erro
//     estático mais forte).
//   - validate.RuleDaemonReject em cascata ("% Specify remote-as or peer-group
//     commands first (neighbor <peer> ...)") é descartado quando a declaração
//     de `neighbor <peer> remote-as/peer-group` no mesmo arquivo já falhou em
//     static.consistency ou vtysh syntax, mantendo apenas a causa-raiz.
//   - duplicatas exatas (severity, file, line, rule, message) são eliminadas.
func CombineValidationFindings(staticFindings, daemonFindings []validate.Finding) []validate.Finding {
	out := make([]validate.Finding, 0, len(staticFindings)+len(daemonFindings))
	seen := make(map[string]bool, len(staticFindings)+len(daemonFindings))
	coveredRouteMaps := make(map[string]bool)
	failedPeerDecls := make(map[string]bool)

	add := func(f validate.Finding) {
		key := fmt.Sprintf("%s|%s|%d|%s|%s", f.Severity, f.File, f.Line, f.Rule, f.Message)
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, f)
	}

	for _, f := range staticFindings {
		add(f)
		if f.Rule == RuleStaticDanglingRef || f.Rule == RuleStaticDeclarationOrder {
			if m := staticMissingRouteMapRE.FindStringSubmatch(f.Message); m != nil {
				coveredRouteMaps[m[1]] = true
			}
		}
		if f.Rule == RuleStaticConsistency {
			if m := staticPeerDeclErrRE.FindStringSubmatch(f.Message); m != nil {
				failedPeerDecls[f.File+"\x00"+m[1]] = true
			}
		}
	}

	// Primeira passada nos achados do daemon para registrar declarações de
	// neighbor que falharam em vtysh syntax (antes de filtrar cascatas do bgpd).
	for _, f := range daemonFindings {
		if f.Rule == validate.RuleSyntax {
			if m := daemonPeerDeclSyntaxRE.FindStringSubmatch(f.Message); m != nil {
				failedPeerDecls[f.File+"\x00"+m[1]] = true
			}
		}
	}

	for _, f := range daemonFindings {
		if f.Rule == validate.RuleMissingRouteMap {
			if m := daemonMissingRouteMapRE.FindStringSubmatch(f.Message); m != nil && coveredRouteMaps[m[1]] {
				continue
			}
		}
		if f.Rule == validate.RuleDaemonReject {
			if m := daemonSpecifyRemoteASRE.FindStringSubmatch(f.Message); m != nil && failedPeerDecls[f.File+"\x00"+m[1]] {
				continue
			}
		}
		add(f)
	}

	return out
}
