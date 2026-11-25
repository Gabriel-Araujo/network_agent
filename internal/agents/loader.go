package agents

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/Gabriel-Araujo/network_agent/internal/config"
)

var (
	// ErrPathEscape indica tentativa de escapar da raiz permitida (Agent root /
	// resources/agents para Layer 3 ou Run tree para Layer 4).
	ErrPathEscape = errors.New("agents: caminho escapa da raiz permitida")

	stageDirRe      = regexp.MustCompile(`^(\d{2,})-[a-z0-9][a-z0-9-]*$`)
	slugRe          = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	deviceDirRe     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	nonSlugCharsRe  = regexp.MustCompile(`[^a-z0-9]+`)
	winReservedDirs = map[string]bool{
		"con": true, "prn": true, "aux": true, "nul": true,
		"com1": true, "com2": true, "com3": true, "com4": true, "com5": true,
		"com6": true, "com7": true, "com8": true, "com9": true,
		"lpt1": true, "lpt2": true, "lpt3": true, "lpt4": true, "lpt5": true,
		"lpt6": true, "lpt7": true, "lpt8": true, "lpt9": true,
	}
)

// Load carrega o Agent nomeado (ex.: "builder") a partir do espelho do material
// em config.MaterialFile("resources/agents").
func Load(name string) (*Agent, error) {
	if err := validateSlug(name); err != nil {
		return nil, fmt.Errorf("agents: nome de agente inválido %q: %w", name, err)
	}
	agentsRoot, err := config.MaterialFile("resources/agents")
	if err != nil {
		return nil, fmt.Errorf("agents: resolvendo raiz do material: %w", err)
	}
	return LoadFromDir(filepath.Join(agentsRoot, name), agentsRoot)
}

// LoadFromDir carrega e valida um Agent a partir de agentRoot no disco.
// agentsRoot define a raiz de contenção da Layer 3 (por padrão, o diretório
// pai de agentRoot, equivalente a resources/agents/). É a costura de teste para
// carregar fixtures em diretórios temporários sem depender de config.Dir().
func LoadFromDir(agentRoot, agentsRoot string) (*Agent, error) {
	absAgent, err := filepath.Abs(agentRoot)
	if err != nil {
		return nil, fmt.Errorf("agents: caminho absoluto de %s: %w", agentRoot, err)
	}
	if agentsRoot == "" {
		agentsRoot = filepath.Dir(absAgent)
	}
	absAgents, err := filepath.Abs(agentsRoot)
	if err != nil {
		return nil, fmt.Errorf("agents: caminho absoluto de %s: %w", agentsRoot, err)
	}
	if err := ensureContained(absAgent, absAgents); err != nil {
		return nil, fmt.Errorf("agents: %s fora de %s: %w", absAgent, absAgents, err)
	}

	ctxPath := filepath.Join(absAgent, "CONTEXT.md")
	rawCtx, err := os.ReadFile(ctxPath)
	if err != nil {
		return nil, fmt.Errorf("agents: lendo %s: %w", ctxPath, err)
	}
	normCtx := normalizeLF(string(rawCtx))

	techPacks, err := parseTechPackSelection(normCtx, ctxPath)
	if err != nil {
		return nil, err
	}

	stagesDir := filepath.Join(absAgent, "stages")
	entries, err := os.ReadDir(stagesDir)
	if err != nil {
		return nil, fmt.Errorf("agents: lendo diretório de stages %s: %w", stagesDir, err)
	}

	var stages []Stage
	seenNum := make(map[int]string)

	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		m := stageDirRe.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		num, err := strconv.Atoi(m[1])
		if err != nil {
			return nil, fmt.Errorf("%w: número de stage inválido em %q", ErrInvalidContract, e.Name())
		}
		if prev, dup := seenNum[num]; dup {
			return nil, fmt.Errorf("%w: número de stage %02d duplicado (%q e %q)", ErrInvalidContract, num, prev, e.Name())
		}
		seenNum[num] = e.Name()

		stageContractPath := filepath.Join(stagesDir, e.Name(), "CONTEXT.md")
		stage, err := ParseStageContract(stageContractPath, e.Name(), num)
		if err != nil {
			return nil, err
		}
		stages = append(stages, stage)
	}

	if len(stages) == 0 {
		return nil, fmt.Errorf("%w: nenhum stage NN-* encontrado em %s", ErrInvalidContract, stagesDir)
	}

	slices.SortFunc(stages, func(a, b Stage) int {
		if a.Number != b.Number {
			return a.Number - b.Number
		}
		return strings.Compare(a.Name, b.Name)
	})

	return &Agent{
		Name:       filepath.Base(absAgent),
		Root:       absAgent,
		AgentsRoot: absAgents,
		Context:    normCtx,
		TechPacks:  techPacks,
		Stages:     stages,
	}, nil
}

func validateSlug(s string) error {
	if !slugRe.MatchString(s) {
		return fmt.Errorf("deve conter apenas letras minúsculas, dígitos e hífens")
	}
	return nil
}

func validateBareFilename(name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("nome vazio")
	}
	if name == "." || name == ".." {
		return fmt.Errorf("nome reservado %q", name)
	}
	if strings.ContainsAny(name, `/\`) || strings.Contains(name, "..") || filepath.IsAbs(name) {
		return fmt.Errorf("deve ser um nome de arquivo simples sem separadores de diretório")
	}
	if filepath.VolumeName(name) != "" {
		return fmt.Errorf("não pode conter prefixo de volume")
	}
	return nil
}

// CanonicalDeviceSlug normaliza um label humano de roteador para o slug
// canônico de diretório `<slug>/` (`^[a-z0-9][a-z0-9-]*$`, sem nomes reservados
// do Windows).
func CanonicalDeviceSlug(label string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(label))
	s = nonSlugCharsRe.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if err := validateDeviceDir(s); err != nil {
		return "", fmt.Errorf("label %q não produz slug válido: %w", label, err)
	}
	return s, nil
}

func validateDeviceDir(dir string) error {
	dir = strings.TrimSpace(dir)
	if dir == "" || dir == "." || dir == ".." {
		return fmt.Errorf("nome de diretório de dispositivo inválido %q", dir)
	}
	if strings.ContainsAny(dir, `/\`) || strings.Contains(dir, "..") || filepath.VolumeName(dir) != "" {
		return fmt.Errorf("diretório de dispositivo não pode conter separadores ou '..': %q", dir)
	}
	if !deviceDirRe.MatchString(dir) {
		return fmt.Errorf("diretório de dispositivo %q deve iniciar com letra minúscula ou dígito e conter apenas [a-z0-9-]", dir)
	}
	if winReservedDirs[strings.ToLower(dir)] {
		return fmt.Errorf("diretório de dispositivo %q é nome reservado no Windows", dir)
	}
	return nil
}

// splitArtifactPath valida e separa o caminho relativo de um artefato de Stage:
//   - `<file>` -> ("", <file>, nil)
//   - `<device>/<file>` -> (<device>, <file>, nil)
//
// Bloqueia caminhos vazios, absolutos, com `\`, com `..` ou profundidade > 1.
func splitArtifactPath(relPath string) (string, string, error) {
	relPath = strings.TrimSpace(relPath)
	if relPath == "" {
		return "", "", fmt.Errorf("caminho vazio")
	}
	if strings.Contains(relPath, `\`) || strings.HasPrefix(relPath, "/") || filepath.IsAbs(relPath) || filepath.VolumeName(relPath) != "" {
		return "", "", fmt.Errorf("caminho deve ser relativo com separador '/'")
	}
	parts := strings.Split(relPath, "/")
	switch len(parts) {
	case 1:
		if err := validateBareFilename(parts[0]); err != nil {
			return "", "", err
		}
		return "", parts[0], nil
	case 2:
		if err := validateDeviceDir(parts[0]); err != nil {
			return "", "", err
		}
		if err := validateBareFilename(parts[1]); err != nil {
			return "", "", err
		}
		return parts[0], parts[1], nil
	default:
		return "", "", fmt.Errorf("no máximo um nível de subdiretório '<device>/<arquivo>' é permitido")
	}
}

func validateArtifactPath(relPath string) error {
	_, _, err := splitArtifactPath(relPath)
	return err
}

// resolveContained resolve relPath relativo a baseDir e garante que o destino
// permaneça dentro de containRoot (inclusive após resolver symlinks quando o
// destino existir).
func resolveContained(baseDir, relPath, containRoot string) (string, error) {
	relPath = strings.TrimSpace(relPath)
	if relPath == "" {
		return "", fmt.Errorf("%w: caminho vazio", ErrPathEscape)
	}
	if strings.HasPrefix(relPath, "/") || strings.HasPrefix(relPath, `\`) || filepath.IsAbs(relPath) || filepath.VolumeName(relPath) != "" {
		return "", fmt.Errorf("%w: caminho absoluto não permitido (%q)", ErrPathEscape, relPath)
	}

	absRoot, err := filepath.Abs(containRoot)
	if err != nil {
		return "", fmt.Errorf("resolvendo raiz %s: %w", containRoot, err)
	}
	absBase, err := filepath.Abs(baseDir)
	if err != nil {
		return "", fmt.Errorf("resolvendo base %s: %w", baseDir, err)
	}

	target := filepath.Clean(filepath.Join(absBase, filepath.FromSlash(relPath)))
	if err := ensureContained(target, absRoot); err != nil {
		return "", err
	}

	// Se ambos existirem no disco, verifica novamente após EvalSymlinks para
	// barrar links simbólicos que escapem de containRoot.
	if evalRoot, errR := filepath.EvalSymlinks(absRoot); errR == nil {
		if evalTarget, errT := filepath.EvalSymlinks(target); errT == nil {
			if err := ensureContained(evalTarget, evalRoot); err != nil {
				return "", err
			}
		}
	}

	return target, nil
}

func ensureContained(target, root string) error {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrPathEscape, err)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return fmt.Errorf("%w: %s fora de %s", ErrPathEscape, target, root)
	}
	return nil
}
