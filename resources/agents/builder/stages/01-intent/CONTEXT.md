---
name: 01-intent
executor: llm
checkpoint_when: questions.md
description: Turns the request into a structured briefing and lists what must be asked.
---

# Intent

Turns an informal request into a briefing every later stage can consume
without reinterpreting natural language again.

## Inputs

| Source | File/Location | Section/Scope | Why |
|--------|--------------|---------------|-----|
| Shared | `../../shared/execution-rules.md` | Full file | Boundaries and register |
| Tech pack | `../../../skills/frr-file-builder/references/{{TECH}}/TECH.md` | Full file | Scope, daemon set, vocabulary, what may be assumed and what must be asked |
| Resume only | `brief.json` | Full file | Previous briefing to merge with the user's answers |
| Resume only | `questions.md` | Full file | Questions the user is answering |
| User | Current turn | Full text | The request itself (with prior conversation history when present), or answers on resume |

## Process

1. Read ALL user-provided context carefully — including any prior conversation
   history, the current request, and (on resume) previous `brief.json`,
   `questions.md`, and all previous answers. Extract every fact already
   supplied anywhere in the conversation before deciding whether anything is
   missing.
2. State the objective in one sentence: what the artifact must do.
3. List every device involved in `devices`, including peers the user did not
   name. For each object include `label`, `role`, `platform` (`"FRR"` by
   default for managed routers), `managed` (required boolean), and `daemons`:
   - `managed: true` — EXCLUSIVELY the FRR routers whose configurations this
     Run will generate (`platform: "FRR"`, non-empty `daemons`).
   - `managed: false` — external peers, ISPs, transits, upstreams, or neighbors
     outside the generation scope (`daemons: []`, `platform` such as
     `"external"` or the stated vendor). They appear in `sessions[]` as
     neighbors, but NEVER receive an `frr.conf`.
   - Keep every router or peer name supplied by the user verbatim as `label`.
   - Only invent a short stable placeholder (`R1`, `peer-eth1`) when no name
     was given, and reuse it for the rest of the run.
4. List every session or adjacency in `sessions`: each object carries `from`
   (device label), `to` (device label), `type`, and `interface` when stated.
   - Put ONLY a single Linux/FRR interface name (e.g., `lo`, `eth0`, `ens3`,
     `swp1`) in `interface`, or omit `interface` when unknown or unnecessary.
     Never put descriptive phrases or IP/CIDRs (such as `"Loopback 10.0.0.1/32"`)
     in `interface`.
   - Do not fabricate reverse peer-side interfaces for unmanaged external peers
     whose FRR config is not being generated.
   - Even when the user only names transit interfaces without naming remote
     routers, create placeholder peer device(s) in `devices` (with
     `managed: false`, `daemons: []`) and one entry in `sessions` per transit
     interface.
5. List `known_facts`: everything the user already stated in the current
   request, prior conversation messages, or a file that was read.
6. Cross check against the "Required Facts" section of the tech pack `TECH.md`,
   aiming for the **minimum number of questions possible**:
   - **Never re-ask a fact already provided** anywhere in the request, prior
     conversation history, previous `brief.json`, or previous answers (even if
     phrased informally, e.g. "política padrão", "sem autenticação", a peer IP,
     an ASN, a router-id, interfaces, or areas).
   - Ask ONLY items from `### Always Ask` that are genuinely absent from the
     entire conversation. When multiple devices are missing the same category
     of fact (for example, router-ids across several routers), group them into
     a **single concise question** rather than repeating one question per
     device.
   - Ask an item from `### Ask When the Request Implies It` ONLY when the user
     explicitly mentioned that specific feature AND omitted an indispensable
     value for it. If the user did NOT mention a feature (such as VRF,
     loopback/multihop/unnumbered transport, multihoming, BFD, RPKI, stub/NSSA
     areas, redistribution, or reference bandwidth), do NOT ask about it —
     record the standard default in `assumptions` (e.g., default VRF, directly
     connected physical interface, normal area, standard doctrine policy) so
     the user can simply confirm or adjust it at the `03-plan` checkpoint.
   - Never ask items under `### Warn, Never Ask`, `### Never Ask`, or
     `### May Be Filled In` (never ask for passwords, authentication, key-chain
     names, `maximum-prefix`, FRR version, object names, descriptions, or
     default timers).
   - If the user asks you to pick defaults or explicitly delegates missing
     values (e.g., "decida você mesmo", "escolha IPs de exemplo", "padrão",
     "tanto faz"), honor that delegation completely: assign consistent,
     non-overlapping values for every managed FRR device (router-ids, peering
     or loopback addresses using RFC documentation/private ranges as needed),
     and you may assign reference peering IPs/ASNs for external peers in
     `known_facts`/`assumptions` (for the managed routers' `neighbor` commands)
     while keeping those external peers at `managed: false` and `daemons: []`.
     Record every assigned value in both `known_facts` and `assumptions`, and
     do not ask about them again. Never leave partial addressing for later
     stages when multiple FRR devices are being configured.
   - Write each remaining blocking question in `questions.md` in the user's
     language, separated by a blank line, each followed by a `why:` line naming
     the later stage it unblocks. If no blocking `### Always Ask` facts are
     missing, emit an empty `questions.md`.
7. On a resume pass (when previous `brief.json` and `questions.md` are loaded
   via `Resume only`), merge every fact from the previous `brief.json`, the
   original request, and ALL user answers without dropping any prior fact. Emit
   an empty `questions.md` once no blocking must-ask facts remain.
8. Save to the stage folder.

Design nothing. Write no config. Suggest no syntax. This stage understands.

## Checkpoints

| After Step | Agent Presents | Human Decides |
|------------|----------------|---------------|
| 7 | `questions.md`, if it has any entries | The missing identity facts |

Empty `questions.md` means no pause: the run proceeds to stage 02.

## Audit

| Check | Pass Condition |
|-------|---------------|
| Managed flag | Every device in `devices[]` carries explicit boolean `managed`; at least one device has `managed: true` (`platform: "FRR"`, non-empty `daemons`), and every `managed: false` peer has `daemons: []` |
| Peer completeness | Every session or adjacency names two devices (`from`, `to`), even if one is a placeholder label |
| No invention | No identity value required by `TECH.md` "Required Facts" appears unless the user supplied it |
| Question reasons | Every entry in `questions.md` carries a `why:` line stating which later stage it unblocks |
| Label stability | Every device label used in `sessions` also appears in `devices` |

## Outputs

| Artifact | Location | Format |
|----------|----------|--------|
| Briefing | `brief.json` | JSON object with `objective`, `devices` (`label`, `role`, `platform`, `managed`, `daemons`), `sessions` (`from`, `to`, `type`, `interface`), `known_facts`, `assumptions` |
| Questions | `questions.md` | One question per missing must-ask fact (in the user's language), separated by blank lines, each with a `why:` line. Empty file if none |
