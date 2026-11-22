package agents

import (
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/Gabriel-Araujo/network_agent/internal/frr/validate"
)

// Catálogo fechado de 9 regras determinísticas do passe estático do Stage
// 05-validate. Todas emitem SeverityError.
const (
	RuleStaticPerDaemonFile    = "static.per_daemon_file"
	RuleStaticLiteralSecret    = "static.literal_secret"
	RuleStaticInlineComment    = "static.inline_comment"
	RuleStaticHeaderFRRVersion = "static.header_frr_version"
	RuleStaticDeclarationOrder = "static.declaration_order"
	RuleStaticDanglingRef      = "static.dangling_ref"
	RuleStaticConsistency      = "static.consistency"
	RuleStaticDaemonsFile      = "static.daemons_file"
	RuleStaticVtyshConf        = "static.vtysh_conf"
)

var allowedRenderArtifacts = map[string]bool{
	"frr.conf":   true,
	"daemons":    true,
	"vtysh.conf": true,
}

var (
	mustachePlaceholderRE = regexp.MustCompile(`\{\{[^}]+\}\}`)
	angleSecretRE         = regexp.MustCompile(`(?i)<(secret|password|key|key[-_ ]?string|bgp[-_ ]?secret|passphrase|auth[-_ ]?key|md5[-_ ]?key)>`)
	daemonsAssignRE       = regexp.MustCompile(`^([A-Za-z0-9_]+)=(.+)$`)
)

var knownDaemonToggleKeys = map[string]bool{
	"zebra":        true,
	"bgpd":         true,
	"ospfd":        true,
	"ospf6d":       true,
	"ripd":         true,
	"ripngd":       true,
	"isisd":        true,
	"pimd":         true,
	"pim6d":        true,
	"ldpd":         true,
	"nhrpd":        true,
	"eigrpd":       true,
	"babeld":       true,
	"sharpd":       true,
	"pbrd":         true,
	"bfdd":         true,
	"fabricd":      true,
	"vrrpd":        true,
	"pathd":        true,
	"staticd":      true,
	"mgmtd":        true,
	"watchfrr":     true,
	"vtysh_enable": true,
}

// RunStaticValidation executa o catálogo fechado de 9 regras estáticas
// determinísticas sobre todos os artefatos de 04-render/. A entrada é um mapa
// filename -> conteúdo (finais de linha normalizados internamente para LF).
func RunStaticValidation(artifacts map[string]string) []validate.Finding {
	findings := []validate.Finding{}

	names := make([]string, 0, len(artifacts))
	for name := range artifacts {
		names = append(names, name)
	}
	slices.Sort(names)

	// Regra 1: static.per_daemon_file
	for _, name := range names {
		if !allowedRenderArtifacts[name] {
			findings = append(findings, validate.Finding{
				Severity: validate.SeverityError,
				File:     name,
				Rule:     RuleStaticPerDaemonFile,
				Message:  fmt.Sprintf("arquivo %q não permitido: use apenas configuração integrada (frr.conf, e opcionalmente daemons e vtysh.conf)", name),
			})
		}
	}

	frrContent, hasFRR := artifacts["frr.conf"]
	var requiredDaemons map[string]bool
	if !hasFRR || strings.TrimSpace(frrContent) == "" {
		findings = append(findings, validate.Finding{
			Severity: validate.SeverityError,
			File:     "frr.conf",
			Rule:     RuleStaticConsistency,
			Message:  "artefato obrigatório frr.conf ausente ou vazio em 04-render/",
		})
	} else {
		frrFindings, reqDaemons := validateFRRConfStatic(normalizeLF(frrContent))
		findings = append(findings, frrFindings...)
		requiredDaemons = reqDaemons
	}

	if daemonsContent, ok := artifacts["daemons"]; ok {
		findings = append(findings, validateDaemonsFile(normalizeLF(daemonsContent), requiredDaemons)...)
	}

	if vtyshContent, ok := artifacts["vtysh.conf"]; ok {
		findings = append(findings, validateVtyshConf(normalizeLF(vtyshContent))...)
	}

	return findings
}

type objKey struct {
	kind  string
	name  string
	scope int // 0 para objetos globais; bgpBlockID para peer-group
}

type objRef struct {
	key  objKey
	line int
}

type bgpBlockInfo struct {
	id         int
	asn        uint64
	vrf        string
	line       int
	remoteAS   map[string]string // peer -> remote-as
	remoteLine map[string]int
}

func validateFRRConfStatic(content string) ([]validate.Finding, map[string]bool) {
	findings := []validate.Finding{}
	requiredDaemons := make(map[string]bool)

	decls := make(map[objKey]int)
	var refs []objRef

	addDecl := func(kind, name string, scope, line int) {
		if name == "" {
			return
		}
		k := objKey{kind: kind, name: name, scope: scope}
		if _, exists := decls[k]; !exists {
			decls[k] = line
		}
	}
	addRef := func(kind, name string, scope, line int) {
		if name == "" {
			return
		}
		refs = append(refs, objRef{
			key:  objKey{kind: kind, name: name, scope: scope},
			line: line,
		})
	}

	// Estado de contexto de bloco.
	blockKind := ""
	addrFamily := ""
	currentVRF := "default"
	currentIf := ""
	bgpBlockID := 0
	var curBGP *bgpBlockInfo

	// Estado para static.consistency.
	bgpByVRF := make(map[string]bgpBlockInfo)
	ifSeen := make(map[string]struct {
		vrf  string
		line int
	})
	ipByVRF := make(map[string]map[string]struct {
		iface string
		line  int
	})
	isisRouters := make(map[string]bool) // key: vrf + "\x00" + tag
	type isisIfRef struct {
		vrf  string
		tag  string
		line int
	}
	var isisIfRefs []isisIfRef
	ospfIfAreaByVRF := make(map[string]int)     // vrf -> first line of `ip ospf area`
	ospfNetworkByVRF := make(map[string][]int)  // vrf -> lines of `network ... area`

	lines := strings.Split(content, "\n")
	for idx, rawLine := range lines {
		lineNum := idx + 1
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" {
			continue
		}

		// Linhas de comentário `!` puras são ignoradas para regras de comando.
		if strings.HasPrefix(trimmed, "!") {
			continue
		}

		// Regra 3: static.inline_comment
		if strings.Contains(trimmed, "!") {
			findings = append(findings, validate.Finding{
				Severity: validate.SeverityError,
				File:     "frr.conf",
				Line:     lineNum,
				Rule:     RuleStaticInlineComment,
				Message:  "comentário '!' inline na mesma linha de um comando FRR; coloque o comentário '!' em linha própria acima do comando",
			})
		}

		// Regra 4: static.header_frr_version
		if trimmed == "frr version" || strings.HasPrefix(trimmed, "frr version ") {
			findings = append(findings, validate.Finding{
				Severity: validate.SeverityError,
				File:     "frr.conf",
				Line:     lineNum,
				Rule:     RuleStaticHeaderFRRVersion,
				Message:  "diretiva proibida 'frr version' no cabeçalho de frr.conf",
			})
		}

		// Regra 2: static.literal_secret (placeholders em qualquer linha não-comentário + comandos de segredo)
		if msg := checkLiteralSecretLine(trimmed, blockKind); msg != "" {
			findings = append(findings, validate.Finding{
				Severity: validate.SeverityError,
				File:     "frr.conf",
				Line:     lineNum,
				Rule:     RuleStaticLiteralSecret,
				Message:  msg,
			})
		}

		indent := len(rawLine) - len(strings.TrimLeft(rawLine, " \t"))
		fields := strings.Fields(trimmed)
		if len(fields) == 0 {
			continue
		}

		// Fechamentos explícitos de bloco.
		switch fields[0] {
		case "end":
			blockKind = ""
			addrFamily = ""
			currentVRF = "default"
			currentIf = ""
			curBGP = nil
			continue
		case "exit-address-family":
			addrFamily = ""
			continue
		case "exit-vrf":
			blockKind = ""
			currentVRF = "default"
			continue
		case "exit":
			switch blockKind {
			case "bfd-profile", "bfd-peer":
				blockKind = "bfd"
			case "key-chain-key":
				blockKind = "key-chain"
			default:
				if addrFamily != "" {
					addrFamily = ""
				} else {
					blockKind = ""
					currentVRF = "default"
					currentIf = ""
					curBGP = nil
				}
			}
			continue
		}

		// Comandos genuinamente top-level na coluna 0 fecham um bloco anterior
		// mesmo que o bloco não tenha `exit` explícito (ex.: `router bgp` seguido
		// de `interface` ou `route-map`), sem fechar blocos quando o modelo omite
		// indentação em subcomandos como `address-family ipv4 unicast`.
		if indent == 0 && blockKind != "" && isTopLevelTransition(fields, blockKind) {
			blockKind = ""
			addrFamily = ""
			currentVRF = "default"
			currentIf = ""
			curBGP = nil
		}

		// Linhas de negação (`no ...`) não criam declarações nem referências pendentes.
		if fields[0] == "no" {
			continue
		}

		// --- Tratamento top-level ---
		if blockKind == "" {
			switch fields[0] {
			case "ip":
				if len(fields) >= 3 && fields[1] == "prefix-list" {
					addDecl("ip prefix-list", fields[2], 0, lineNum)
					if errMsg := checkPrefixListCIDR(fields, false); errMsg != "" {
						findings = append(findings, consistencyError(lineNum, errMsg))
					}
				} else if len(fields) >= 3 && fields[1] == "route" {
					if errMsg := checkCIDRToken(fields[2], false, "ip route"); errMsg != "" {
						findings = append(findings, consistencyError(lineNum, errMsg))
					}
					if hasToken(fields[3:], "bfd") {
						requiredDaemons["bfdd"] = true
						if prof := tokenAfter(fields[3:], "profile"); prof != "" {
							addRef("bfd profile", prof, 0, lineNum)
						}
					}
					if vrf := tokenAfter(fields[3:], "vrf"); vrf != "" && vrf != "default" {
						addRef("vrf", vrf, 0, lineNum)
					}
				} else if len(fields) >= 5 && fields[1] == "protocol" {
					if rm := tokenAfter(fields[2:], "route-map"); rm != "" {
						addRef("route-map", rm, 0, lineNum)
					}
				}
			case "ipv6":
				if len(fields) >= 3 && fields[1] == "prefix-list" {
					addDecl("ipv6 prefix-list", fields[2], 0, lineNum)
					if errMsg := checkPrefixListCIDR(fields, true); errMsg != "" {
						findings = append(findings, consistencyError(lineNum, errMsg))
					}
				} else if len(fields) >= 3 && fields[1] == "access-list" {
					addDecl("ipv6 access-list", fields[2], 0, lineNum)
				} else if len(fields) >= 3 && fields[1] == "route" {
					if errMsg := checkCIDRToken(fields[2], true, "ipv6 route"); errMsg != "" {
						findings = append(findings, consistencyError(lineNum, errMsg))
					}
					if hasToken(fields[3:], "bfd") {
						requiredDaemons["bfdd"] = true
						if prof := tokenAfter(fields[3:], "profile"); prof != "" {
							addRef("bfd profile", prof, 0, lineNum)
						}
					}
					if vrf := tokenAfter(fields[3:], "vrf"); vrf != "" && vrf != "default" {
						addRef("vrf", vrf, 0, lineNum)
					}
				} else if len(fields) >= 5 && fields[1] == "protocol" {
					if rm := tokenAfter(fields[2:], "route-map"); rm != "" {
						addRef("route-map", rm, 0, lineNum)
					}
				}
			case "access-list":
				if len(fields) >= 2 {
					addDecl("access-list", fields[1], 0, lineNum)
				}
			case "route-map":
				if len(fields) >= 2 {
					addDecl("route-map", fields[1], 0, lineNum)
					blockKind = "route-map"
				}
			case "bgp":
				if len(fields) >= 4 && fields[1] == "as-path" && fields[2] == "access-list" {
					addDecl("bgp as-path access-list", fields[3], 0, lineNum)
				} else if len(fields) >= 3 && (fields[1] == "community-list" || fields[1] == "extcommunity-list" || fields[1] == "large-community-list") {
					kind := "bgp " + fields[1]
					name := parseCommunityListName(fields[2:])
					addDecl(kind, name, 0, lineNum)
				}
			case "key":
				if len(fields) >= 3 && fields[1] == "chain" {
					addDecl("key chain", fields[2], 0, lineNum)
					blockKind = "key-chain"
				}
			case "bfd":
				requiredDaemons["bfdd"] = true
				blockKind = "bfd"
			case "vrf":
				if len(fields) >= 2 {
					addDecl("vrf", fields[1], 0, lineNum)
					blockKind = "vrf"
					currentVRF = fields[1]
				}
			case "interface":
				if len(fields) >= 2 {
					blockKind = "interface"
					currentIf = fields[1]
					currentVRF = "default"
					if vrf := tokenAfter(fields[2:], "vrf"); vrf != "" && vrf != "default" {
						currentVRF = vrf
						addRef("vrf", vrf, 0, lineNum)
					}
					if prev, exists := ifSeen[currentIf]; exists {
						if prev.vrf != currentVRF {
							findings = append(findings, consistencyError(lineNum,
								fmt.Sprintf("interface %q declarada em múltiplas VRFs (%q na linha %d e %q na linha %d)", currentIf, prev.vrf, prev.line, currentVRF, lineNum)))
						} else {
							findings = append(findings, consistencyError(lineNum,
								fmt.Sprintf("bloco duplicado para interface %q (já declarada na linha %d)", currentIf, prev.line)))
						}
					} else {
						ifSeen[currentIf] = struct {
							vrf  string
							line int
						}{vrf: currentVRF, line: lineNum}
					}
				}
			case "router":
				if len(fields) >= 2 {
					switch fields[1] {
					case "bgp":
						requiredDaemons["bgpd"] = true
						blockKind = "router-bgp"
						bgpBlockID++
						currentVRF = "default"
						if vrf := tokenAfter(fields[2:], "vrf"); vrf != "" && vrf != "default" {
							currentVRF = vrf
							addRef("vrf", vrf, 0, lineNum)
						}
						var asn uint64
						if len(fields) >= 3 {
							parsed, ok := parseASN(fields[2])
							if !ok {
								findings = append(findings, consistencyError(lineNum, fmt.Sprintf("ASN inválido %q em 'router bgp'", fields[2])))
							} else {
								asn = parsed
							}
						}
						info := bgpBlockInfo{
							id:         bgpBlockID,
							asn:        asn,
							vrf:        currentVRF,
							line:       lineNum,
							remoteAS:   make(map[string]string),
							remoteLine: make(map[string]int),
						}
						if prev, exists := bgpByVRF[currentVRF]; exists && asn != 0 && prev.asn != 0 && prev.asn != asn {
							findings = append(findings, consistencyError(lineNum,
								fmt.Sprintf("conflito de ASN em 'router bgp' na VRF %q: AS %d (linha %d) vs AS %d (linha %d)", currentVRF, prev.asn, prev.line, asn, lineNum)))
						} else if asn != 0 {
							bgpByVRF[currentVRF] = info
						}
						curBGP = &info
					case "ospf":
						requiredDaemons["ospfd"] = true
						blockKind = "router-ospf"
						currentVRF = "default"
						if vrf := tokenAfter(fields[2:], "vrf"); vrf != "" && vrf != "default" {
							currentVRF = vrf
							addRef("vrf", vrf, 0, lineNum)
						}
					case "ospf6":
						requiredDaemons["ospf6d"] = true
						blockKind = "router-ospf6"
						currentVRF = "default"
						if vrf := tokenAfter(fields[2:], "vrf"); vrf != "" && vrf != "default" {
							currentVRF = vrf
							addRef("vrf", vrf, 0, lineNum)
						}
					case "isis":
						requiredDaemons["isisd"] = true
						blockKind = "router-isis"
						currentVRF = "default"
						tag := ""
						if len(fields) >= 3 {
							tag = fields[2]
						}
						if vrf := tokenAfter(fields[2:], "vrf"); vrf != "" && vrf != "default" {
							currentVRF = vrf
							addRef("vrf", vrf, 0, lineNum)
						}
						if tag != "" {
							isisRouters[currentVRF+"\x00"+tag] = true
						}
					case "rip":
						requiredDaemons["ripd"] = true
						blockKind = "router-other"
					case "ripng":
						requiredDaemons["ripngd"] = true
						blockKind = "router-other"
					case "pim":
						requiredDaemons["pimd"] = true
						blockKind = "router-other"
					case "eigrp":
						requiredDaemons["eigrpd"] = true
						blockKind = "router-other"
					case "babel":
						requiredDaemons["babeld"] = true
						blockKind = "router-other"
					default:
						blockKind = "router-other"
					}
				}
			case "mpls":
				if len(fields) >= 2 && fields[1] == "ldp" {
					requiredDaemons["ldpd"] = true
					blockKind = "router-other"
				}
			}
			continue
		}

		// --- Tratamento dentro de blocos ---
		switch blockKind {
		case "key-chain":
			if len(fields) >= 2 && fields[0] == "key" {
				blockKind = "key-chain-key"
			}

		case "bfd":
			if len(fields) >= 2 && fields[0] == "profile" {
				addDecl("bfd profile", fields[1], 0, lineNum)
				blockKind = "bfd-profile"
			} else if len(fields) >= 2 && fields[0] == "peer" {
				blockKind = "bfd-peer"
				if vrf := tokenAfter(fields[2:], "vrf"); vrf != "" && vrf != "default" {
					addRef("vrf", vrf, 0, lineNum)
				}
			}

		case "bfd-peer":
			if len(fields) >= 2 && fields[0] == "profile" {
				addRef("bfd profile", fields[1], 0, lineNum)
			}

		case "vrf":
			if (fields[0] == "ip" || fields[0] == "ipv6") && len(fields) >= 3 && fields[1] == "route" {
				if errMsg := checkCIDRToken(fields[2], fields[0] == "ipv6", fields[0]+" route"); errMsg != "" {
					findings = append(findings, consistencyError(lineNum, errMsg))
				}
				if hasToken(fields[3:], "bfd") {
					requiredDaemons["bfdd"] = true
					if prof := tokenAfter(fields[3:], "profile"); prof != "" {
						addRef("bfd profile", prof, 0, lineNum)
					}
				}
			}

		case "route-map":
			switch fields[0] {
			case "match":
				if len(fields) >= 5 && fields[1] == "ip" && (fields[2] == "address" || fields[2] == "next-hop") && fields[3] == "prefix-list" {
					addRef("ip prefix-list", fields[4], 0, lineNum)
				} else if len(fields) >= 4 && fields[1] == "ip" && fields[2] == "address" && fields[3] != "prefix-list" {
					addRef("access-list", fields[3], 0, lineNum)
				} else if len(fields) >= 5 && fields[1] == "ipv6" && (fields[2] == "address" || fields[2] == "next-hop") && fields[3] == "prefix-list" {
					addRef("ipv6 prefix-list", fields[4], 0, lineNum)
				} else if len(fields) >= 4 && fields[1] == "ipv6" && fields[2] == "address" && fields[3] != "prefix-list" {
					addRef("ipv6 access-list", fields[3], 0, lineNum)
				} else if len(fields) >= 3 && fields[1] == "community" {
					addRef("bgp community-list", fields[2], 0, lineNum)
				} else if len(fields) >= 3 && fields[1] == "extcommunity" {
					addRef("bgp extcommunity-list", fields[2], 0, lineNum)
				} else if len(fields) >= 3 && fields[1] == "large-community" {
					addRef("bgp large-community-list", fields[2], 0, lineNum)
				} else if len(fields) >= 3 && fields[1] == "as-path" {
					addRef("bgp as-path access-list", fields[2], 0, lineNum)
				}
			case "set":
				if len(fields) >= 3 && fields[1] == "comm-list" {
					addRef("bgp community-list", fields[2], 0, lineNum)
				} else if len(fields) >= 3 && fields[1] == "extcomm-list" {
					addRef("bgp extcommunity-list", fields[2], 0, lineNum)
				} else if len(fields) >= 3 && fields[1] == "large-comm-list" {
					addRef("bgp large-community-list", fields[2], 0, lineNum)
				}
			case "call":
				if len(fields) >= 2 {
					addRef("route-map", fields[1], 0, lineNum)
				}
			}

		case "interface":
			// IP / IPv6 address consistency + duplicate check
			if (fields[0] == "ip" || fields[0] == "ipv6") && len(fields) >= 3 && fields[1] == "address" {
				isV6 := fields[0] == "ipv6"
				if errMsg := checkCIDRToken(fields[2], isV6, fields[0]+" address"); errMsg != "" {
					findings = append(findings, consistencyError(lineNum, errMsg))
				} else if pfx, err := netip.ParsePrefix(fields[2]); err == nil {
					hostBits := 32
					if isV6 {
						hostBits = 128
					}
					// Ignora /32 e /128 (unnumbered / loopback).
					if pfx.Bits() < hostBits {
						addrKey := pfx.Addr().String()
						if ipByVRF[currentVRF] == nil {
							ipByVRF[currentVRF] = make(map[string]struct {
								iface string
								line  int
							})
						}
						if prev, dup := ipByVRF[currentVRF][addrKey]; dup && prev.iface != currentIf {
							findings = append(findings, consistencyError(lineNum,
								fmt.Sprintf("endereço IP %q atribuído em duplicidade na VRF %q: interface %q (linha %d) e interface %q (linha %d)",
									addrKey, currentVRF, prev.iface, prev.line, currentIf, lineNum)))
						} else {
							ipByVRF[currentVRF][addrKey] = struct {
								iface string
								line  int
							}{iface: currentIf, line: lineNum}
						}
					}
				}
			}
			// OSPF / OSPF6 / IS-IS daemons & bindings
			if len(fields) >= 3 && fields[0] == "ip" && fields[1] == "ospf" {
				requiredDaemons["ospfd"] = true
				if fields[2] == "area" {
					if _, exists := ospfIfAreaByVRF[currentVRF]; !exists {
						ospfIfAreaByVRF[currentVRF] = lineNum
					}
				}
				if fields[2] == "bfd" {
					requiredDaemons["bfdd"] = true
					if prof := tokenAfter(fields[3:], "profile"); prof != "" {
						addRef("bfd profile", prof, 0, lineNum)
					}
				}
			}
			if len(fields) >= 3 && fields[0] == "ipv6" && fields[1] == "ospf6" {
				requiredDaemons["ospf6d"] = true
				if fields[2] == "bfd" {
					requiredDaemons["bfdd"] = true
					if prof := tokenAfter(fields[3:], "profile"); prof != "" {
						addRef("bfd profile", prof, 0, lineNum)
					}
				}
			}
			if len(fields) >= 4 && (fields[0] == "ip" || fields[0] == "ipv6") && fields[1] == "router" && fields[2] == "isis" {
				requiredDaemons["isisd"] = true
				isisIfRefs = append(isisIfRefs, isisIfRef{vrf: currentVRF, tag: fields[3], line: lineNum})
			}
			if len(fields) >= 2 && fields[0] == "isis" {
				requiredDaemons["isisd"] = true
				if fields[1] == "bfd" {
					requiredDaemons["bfdd"] = true
					if prof := tokenAfter(fields[2:], "profile"); prof != "" {
						addRef("bfd profile", prof, 0, lineNum)
					}
				}
			}
			if kc := tokenAfter(fields, "key-chain"); kc != "" {
				addRef("key chain", kc, 0, lineNum)
			}

		case "router-bgp":
			if len(fields) >= 2 && fields[0] == "address-family" {
				addrFamily = fields[1]
				continue
			}
			if len(fields) >= 3 && fields[0] == "bgp" && fields[1] == "router-id" {
				if errMsg := checkRouterID(fields[2], "bgp router-id"); errMsg != "" {
					findings = append(findings, consistencyError(lineNum, errMsg))
				}
			}
			if fields[0] == "network" && len(fields) >= 2 {
				isV6 := addrFamily == "ipv6"
				if errMsg := checkCIDRToken(fields[1], isV6, "network"); errMsg != "" {
					findings = append(findings, consistencyError(lineNum, errMsg))
				}
			}
			if fields[0] == "neighbor" && len(fields) >= 3 {
				peer := fields[1]
				switch {
				case len(fields) == 3 && fields[2] == "peer-group":
					// Declaração: `neighbor <NAME> peer-group`
					addDecl("peer-group", peer, bgpBlockID, lineNum)
				case len(fields) >= 4 && fields[2] == "peer-group":
					// Referência: `neighbor <PEER> peer-group <GROUP>`
					addRef("peer-group", fields[3], bgpBlockID, lineNum)
				case len(fields) >= 5 && fields[2] == "interface" && fields[3] == "peer-group":
					// BGP unnumbered: `neighbor <IF> interface peer-group <GROUP>`
					addRef("peer-group", fields[4], bgpBlockID, lineNum)
				case len(fields) >= 4 && fields[2] == "remote-as":
					rawAS := fields[3]
					if rawAS != "external" && rawAS != "internal" {
						if _, ok := parseASN(rawAS); !ok {
							findings = append(findings, consistencyError(lineNum, fmt.Sprintf("remote-as inválido %q para neighbor %q", rawAS, peer)))
						}
					}
					if curBGP != nil {
						if prevAS, exists := curBGP.remoteAS[peer]; exists && prevAS != rawAS {
							findings = append(findings, consistencyError(lineNum,
								fmt.Sprintf("neighbor %q tem remote-as conflitante: %q (linha %d) vs %q (linha %d)", peer, prevAS, curBGP.remoteLine[peer], rawAS, lineNum)))
						} else {
							curBGP.remoteAS[peer] = rawAS
							curBGP.remoteLine[peer] = lineNum
						}
					}
				case len(fields) >= 5 && fields[2] == "interface" && fields[3] == "remote-as":
					rawAS := fields[4]
					if rawAS != "external" && rawAS != "internal" {
						if _, ok := parseASN(rawAS); !ok {
							findings = append(findings, consistencyError(lineNum, fmt.Sprintf("remote-as inválido %q para neighbor %q", rawAS, peer)))
						}
					}
				case fields[2] == "bfd":
					requiredDaemons["bfdd"] = true
					if prof := tokenAfter(fields[3:], "profile"); prof != "" {
						addRef("bfd profile", prof, 0, lineNum)
					}
				case len(fields) >= 4 && fields[2] == "prefix-list":
					if addrFamily == "ipv6" {
						addRef("ipv6 prefix-list", fields[3], 0, lineNum)
					} else {
						addRef("ip prefix-list", fields[3], 0, lineNum)
					}
				case len(fields) >= 4 && fields[2] == "distribute-list":
					if addrFamily == "ipv6" {
						addRef("ipv6 access-list", fields[3], 0, lineNum)
					} else {
						addRef("access-list", fields[3], 0, lineNum)
					}
				case len(fields) >= 4 && fields[2] == "filter-list":
					addRef("bgp as-path access-list", fields[3], 0, lineNum)
				case len(fields) >= 4 && fields[2] == "route-map":
					addRef("route-map", fields[3], 0, lineNum)
				case len(fields) >= 4 && fields[2] == "unsuppress-map":
					addRef("route-map", fields[3], 0, lineNum)
				case len(fields) >= 4 && fields[2] == "advertise-map":
					addRef("route-map", fields[3], 0, lineNum)
					if em := tokenAfter(fields[4:], "exist-map"); em != "" {
						addRef("route-map", em, 0, lineNum)
					}
					if nem := tokenAfter(fields[4:], "non-exist-map"); nem != "" {
						addRef("route-map", nem, 0, lineNum)
					}
				case fields[2] == "default-originate":
					if rm := tokenAfter(fields[3:], "route-map"); rm != "" {
						addRef("route-map", rm, 0, lineNum)
					}
				}
			}
			// Outras referências de route-map / VRF dentro de router bgp.
			if fields[0] == "table-map" && len(fields) >= 2 {
				addRef("route-map", fields[1], 0, lineNum)
			}
			if fields[0] == "import" && len(fields) >= 3 && fields[1] == "vrf" {
				if fields[2] == "route-map" && len(fields) >= 4 {
					addRef("route-map", fields[3], 0, lineNum)
				} else if fields[2] != "route-map" && fields[2] != "default" {
					addRef("vrf", fields[2], 0, lineNum)
				}
			}
			if fields[0] == "network" || fields[0] == "aggregate-address" || fields[0] == "redistribute" {
				if rm := tokenAfter(fields[1:], "route-map"); rm != "" {
					addRef("route-map", rm, 0, lineNum)
				}
				if sm := tokenAfter(fields[1:], "suppress-map"); sm != "" {
					addRef("route-map", sm, 0, lineNum)
				}
			}

		case "router-ospf":
			if len(fields) >= 3 && fields[0] == "ospf" && fields[1] == "router-id" {
				if errMsg := checkRouterID(fields[2], "ospf router-id"); errMsg != "" {
					findings = append(findings, consistencyError(lineNum, errMsg))
				}
			}
			if len(fields) >= 4 && fields[0] == "network" && hasToken(fields[2:], "area") {
				if errMsg := checkCIDRToken(fields[1], false, "router ospf network"); errMsg != "" {
					findings = append(findings, consistencyError(lineNum, errMsg))
				}
				ospfNetworkByVRF[currentVRF] = append(ospfNetworkByVRF[currentVRF], lineNum)
			}
			if fields[0] == "distribute-list" && len(fields) >= 3 {
				if fields[1] == "prefix" {
					addRef("ip prefix-list", fields[2], 0, lineNum)
				} else {
					addRef("access-list", fields[1], 0, lineNum)
				}
			}
			if rm := tokenAfter(fields[1:], "route-map"); rm != "" {
				addRef("route-map", rm, 0, lineNum)
			}

		case "router-ospf6", "router-isis", "router-other":
			if fields[0] == "distribute-list" && len(fields) >= 3 {
				if fields[1] == "prefix" {
					addRef("ip prefix-list", fields[2], 0, lineNum)
				} else {
					addRef("access-list", fields[1], 0, lineNum)
				}
			}
			if rm := tokenAfter(fields[1:], "route-map"); rm != "" {
				addRef("route-map", rm, 0, lineNum)
			}
		}
	}

	// Regras 5 e 6: static.declaration_order e static.dangling_ref
	for _, ref := range refs {
		declLine, exists := decls[ref.key]
		if !exists {
			findings = append(findings, validate.Finding{
				Severity: validate.SeverityError,
				File:     "frr.conf",
				Line:     ref.line,
				Rule:     RuleStaticDanglingRef,
				Message:  fmt.Sprintf("%s %q referenciado mas não definido em frr.conf", ref.key.kind, ref.key.name),
			})
			continue
		}
		if declLine > ref.line {
			findings = append(findings, validate.Finding{
				Severity: validate.SeverityError,
				File:     "frr.conf",
				Line:     ref.line,
				Rule:     RuleStaticDeclarationOrder,
				Message:  fmt.Sprintf("%s %q referenciado na linha %d antes da sua declaração na linha %d", ref.key.kind, ref.key.name, ref.line, declLine),
			})
		}
	}

	// Regra 7 (cont.): consistência IS-IS (interface referencia instância sem bloco `router isis`)
	for _, ref := range isisIfRefs {
		if !isisRouters[ref.vrf+"\x00"+ref.tag] {
			findings = append(findings, consistencyError(ref.line,
				fmt.Sprintf("instância IS-IS %q referenciada na interface (VRF %q) sem bloco 'router isis %s' correspondente", ref.tag, ref.vrf, ref.tag)))
		}
	}

	// Regra 7 (cont.): consistência OSPF (`ip ospf area` misturado com `network ... area`)
	for vrf, netLines := range ospfNetworkByVRF {
		if ifLine, hasIfArea := ospfIfAreaByVRF[vrf]; hasIfArea {
			for _, nl := range netLines {
				findings = append(findings, consistencyError(nl,
					fmt.Sprintf("conflito OSPF na VRF %q: 'network ... area' não pode coexistir com 'ip ospf area' (linha %d)", vrf, ifLine)))
			}
		}
	}

	return findings, requiredDaemons
}

func validateDaemonsFile(content string, requiredDaemons map[string]bool) []validate.Finding {
	findings := []validate.Finding{}
	values := make(map[string]string)

	for idx, rawLine := range strings.Split(content, "\n") {
		lineNum := idx + 1
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}

		// Regra 2: placeholders de segredo também não podem aparecer em daemons.
		if mustachePlaceholderRE.MatchString(trimmed) || angleSecretRE.MatchString(trimmed) {
			findings = append(findings, validate.Finding{
				Severity: validate.SeverityError,
				File:     "daemons",
				Line:     lineNum,
				Rule:     RuleStaticLiteralSecret,
				Message:  "placeholder proibido encontrado em daemons",
			})
		}

		m := daemonsAssignRE.FindStringSubmatch(trimmed)
		if m == nil {
			findings = append(findings, validate.Finding{
				Severity: validate.SeverityError,
				File:     "daemons",
				Line:     lineNum,
				Rule:     RuleStaticDaemonsFile,
				Message:  fmt.Sprintf("linha inválida em daemons %q: use o formato '<daemon>=yes|no' (ex.: bgpd=yes)", trimmed),
			})
			continue
		}

		key, val := m[1], strings.TrimSpace(m[2])
		values[key] = val
		if knownDaemonToggleKeys[key] && val != "yes" && val != "no" {
			findings = append(findings, validate.Finding{
				Severity: validate.SeverityError,
				File:     "daemons",
				Line:     lineNum,
				Rule:     RuleStaticDaemonsFile,
				Message:  fmt.Sprintf("valor inválido para %s=%q em daemons (esperado 'yes' ou 'no')", key, val),
			})
		}
	}

	if len(values) == 0 {
		findings = append(findings, validate.Finding{
			Severity: validate.SeverityError,
			File:     "daemons",
			Rule:     RuleStaticDaemonsFile,
			Message:  "arquivo daemons vazio: declare ao menos os daemons habilitados no formato '<daemon>=yes'",
		})
		return findings
	}

	if values["zebra"] == "no" {
		findings = append(findings, validate.Finding{
			Severity: validate.SeverityError,
			File:     "daemons",
			Rule:     RuleStaticDaemonsFile,
			Message:  "zebra=no em daemons: zebra é obrigatório para operação do FRR",
		})
	}

	reqList := make([]string, 0, len(requiredDaemons))
	for d := range requiredDaemons {
		reqList = append(reqList, d)
	}
	slices.Sort(reqList)

	for _, d := range reqList {
		if values[d] != "yes" {
			findings = append(findings, validate.Finding{
				Severity: validate.SeverityError,
				File:     "daemons",
				Rule:     RuleStaticDaemonsFile,
				Message:  fmt.Sprintf("daemon %q exigido por frr.conf não está habilitado com '%s=yes' em daemons", d, d),
			})
		}
	}

	return findings
}

func validateVtyshConf(content string) []validate.Finding {
	findings := []validate.Finding{}
	hasIntegrated := false

	for idx, rawLine := range strings.Split(content, "\n") {
		lineNum := idx + 1
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" || strings.HasPrefix(trimmed, "!") {
			continue
		}
		if strings.Contains(trimmed, "!") {
			findings = append(findings, validate.Finding{
				Severity: validate.SeverityError,
				File:     "vtysh.conf",
				Line:     lineNum,
				Rule:     RuleStaticInlineComment,
				Message:  "comentário '!' inline na mesma linha em vtysh.conf",
			})
		}
		if mustachePlaceholderRE.MatchString(trimmed) || angleSecretRE.MatchString(trimmed) {
			findings = append(findings, validate.Finding{
				Severity: validate.SeverityError,
				File:     "vtysh.conf",
				Line:     lineNum,
				Rule:     RuleStaticLiteralSecret,
				Message:  "placeholder proibido encontrado em vtysh.conf",
			})
		}
		switch trimmed {
		case "service integrated-vtysh-config":
			hasIntegrated = true
		case "no service integrated-vtysh-config":
			findings = append(findings, validate.Finding{
				Severity: validate.SeverityError,
				File:     "vtysh.conf",
				Line:     lineNum,
				Rule:     RuleStaticVtyshConf,
				Message:  "vtysh.conf desabilita 'service integrated-vtysh-config'",
			})
		}
	}

	if !hasIntegrated {
		findings = append(findings, validate.Finding{
			Severity: validate.SeverityError,
			File:     "vtysh.conf",
			Rule:     RuleStaticVtyshConf,
			Message:  "vtysh.conf deve declarar 'service integrated-vtysh-config'",
		})
	}
	return findings
}

func checkLiteralSecretLine(trimmed, blockKind string) string {
	if mustachePlaceholderRE.MatchString(trimmed) || angleSecretRE.MatchString(trimmed) {
		return "segredo ou placeholder proibido ({{...}} ou <SECRET>) em frr.conf; omita a linha e escreva '! WARNING:'"
	}

	fields := strings.Fields(trimmed)
	if len(fields) == 0 || fields[0] == "no" {
		return ""
	}

	switch {
	case fields[0] == "key-string" && len(fields) >= 2:
		return "segredo literal 'key-string' proibido em frr.conf; omita key-string e escreva '! WARNING:'"
	case fields[0] == "neighbor" && len(fields) >= 4 && fields[2] == "password":
		return "segredo literal 'neighbor ... password' proibido em frr.conf; omita a linha e escreva '! WARNING:'"
	case fields[0] == "ip" && len(fields) >= 4 && fields[1] == "ospf" && (fields[2] == "authentication-key" || fields[2] == "message-digest-key"):
		return fmt.Sprintf("segredo literal 'ip ospf %s' proibido em frr.conf; omita a linha e escreva '! WARNING:'", fields[2])
	case fields[0] == "isis" && len(fields) >= 3 && fields[1] == "password":
		return "segredo literal 'isis password' proibido em frr.conf; omita a linha e escreva '! WARNING:'"
	case (fields[0] == "area-password" || fields[0] == "domain-password") && len(fields) >= 2:
		return fmt.Sprintf("segredo literal '%s' proibido em frr.conf; omita a linha e escreva '! WARNING:'", fields[0])
	case fields[0] == "password" && len(fields) >= 2 && blockKind == "":
		return "segredo literal 'password' proibido em frr.conf; omita a linha e escreva '! WARNING:'"
	case fields[0] == "enable" && len(fields) >= 3 && fields[1] == "password" && blockKind == "":
		return "segredo literal 'enable password' proibido em frr.conf; omita a linha e escreva '! WARNING:'"
	}
	return ""
}

func parseCommunityListName(rest []string) string {
	if len(rest) == 0 {
		return ""
	}
	if (rest[0] == "standard" || rest[0] == "expanded") && len(rest) >= 2 {
		return rest[1]
	}
	return rest[0]
}

func parseASN(s string) (uint64, bool) {
	v, err := strconv.ParseUint(s, 10, 32)
	if err != nil || v == 0 {
		return 0, false
	}
	return v, true
}

func checkRouterID(s, cmd string) string {
	addr, err := netip.ParseAddr(s)
	if err != nil || !addr.Is4() || addr.IsUnspecified() {
		return fmt.Sprintf("router-id inválido %q em '%s' (esperado endereço IPv4 válido diferente de 0.0.0.0)", s, cmd)
	}
	return ""
}

func checkCIDRToken(s string, ipv6 bool, ctxCmd string) string {
	if s == "any" {
		return ""
	}
	pfx, err := netip.ParsePrefix(s)
	if err != nil {
		return fmt.Sprintf("prefixo/CIDR inválido %q em '%s'", s, ctxCmd)
	}
	if ipv6 && !pfx.Addr().Is6() {
		return fmt.Sprintf("esperado prefixo IPv6 em '%s', recebeu %q", ctxCmd, s)
	}
	if !ipv6 && !pfx.Addr().Is4() {
		return fmt.Sprintf("esperado prefixo IPv4 em '%s', recebeu %q", ctxCmd, s)
	}
	return ""
}

func checkPrefixListCIDR(fields []string, ipv6 bool) string {
	for i := 3; i < len(fields)-1; i++ {
		if fields[i] == "permit" || fields[i] == "deny" {
			return checkCIDRToken(fields[i+1], ipv6, fields[0]+" prefix-list")
		}
	}
	return ""
}

func consistencyError(line int, msg string) validate.Finding {
	return validate.Finding{
		Severity: validate.SeverityError,
		File:     "frr.conf",
		Line:     line,
		Rule:     RuleStaticConsistency,
		Message:  msg,
	}
}

func tokenAfter(tokens []string, key string) string {
	for i := 0; i < len(tokens)-1; i++ {
		if tokens[i] == key {
			return tokens[i+1]
		}
	}
	return ""
}

func hasToken(tokens []string, key string) bool {
	return slices.Contains(tokens, key)
}

func isTopLevelTransition(fields []string, blockKind string) bool {
	if len(fields) == 0 {
		return false
	}
	switch fields[0] {
	case "frr", "hostname", "log", "service", "access-list", "route-map", "bfd", "vrf", "interface", "router", "mpls", "rpki":
		return true
	case "key":
		return len(fields) >= 2 && fields[1] == "chain"
	case "bgp":
		return len(fields) >= 2 && (fields[1] == "community-list" || fields[1] == "extcommunity-list" || fields[1] == "large-community-list" || fields[1] == "as-path")
	case "ip":
		if len(fields) < 2 {
			return false
		}
		if fields[1] == "prefix-list" || fields[1] == "protocol" {
			return true
		}
		return fields[1] == "route" && blockKind != "vrf"
	case "ipv6":
		if len(fields) < 2 {
			return false
		}
		if fields[1] == "prefix-list" || fields[1] == "access-list" || fields[1] == "protocol" {
			return true
		}
		return fields[1] == "route" && blockKind != "vrf"
	default:
		return false
	}
}
