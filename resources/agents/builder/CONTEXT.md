# FRR Config Builder

Produces FRRouting configuration files for one routing technology per run.
One pipeline, one tech pack per run, six stages in numeric order.

This file is the pipeline's map and its entry point. `AGENT.md` is the fallback
system prompt for a single-turn chat when no tech pack covers the requested
technology.

## Folder Map

```
builder/
├── AGENT.md           (single-turn fallback prompt, outside the pipeline)
├── CONTEXT.md         (you are here: start here for task routing)
├── setup/             (onboarding questionnaire, defaults applied directly)
├── shared/            (cross-stage rules every LLM stage loads)
└── stages/
    ├── 01-intent/     (request into structured briefing)
    ├── 02-evidence/   (retrieve docs for the version of record)
    ├── 03-plan/       (decide config shape, human approves)
    ├── 04-render/     (emit frr.conf)
    ├── 05-validate/   (mechanical syntax and reference check)
    └── 06-review/     (checklist and operator delivery)
```

The tech packs live outside this folder, in the `frr-file-builder` skill:
`../skills/frr-file-builder/references/`.

## Triggers

| Keyword | Action |
|---------|--------|
| `setup` | Report the active onboarding defaults in `setup/questionnaire.md` |
| `status` | Show pipeline completion for every stage of the current run |

## Tech Pack Selection

Read the request and pick exactly one slug. The slug binds `{{TECH}}` for the
whole run. A request for a different technology is a new run.

| Slug | Covers |
|------|--------|
| `bgp` | eBGP/iBGP, route reflectors, policy, communities, aggregation, multihoming, BFD over BGP |
| `ospf` | OSPFv2: areas, passive and transit interfaces, authentication, area types, redistribution, graceful restart, VRF, BFD over OSPF |
| `ospf6` | OSPFv3: areas, passive and transit interfaces, authentication trailer, NSSA, ABR and ASBR summarization, redistribution, graceful restart, stub router, VRF, BFD over OSPFv3 |
| `isis` | IS-IS: levels, circuit types, passive and transit interfaces, IPv4 and IPv6, attached and overload bits, default origination, LFA, VRF, BFD over IS-IS |
| `bfd` | BFD: the `bfd` block, profiles and peers, detection timers, echo and passive modes, multihop sessions, static routes monitored by BFD |
| `evpn` | EVPN: VXLAN over iBGP, L2VNIs and L3VNIs, route targets, Type-5 export, BUM flooding, SVI addresses, route reflectors of EVPN routes, multihoming |
| `ldp` | LDP: MPLS label distribution, discovery interfaces, transport addresses, dual-stack, authenticated neighbors, timers, ordered control, GTSM |
| `nhrp` | NHRP: DMVPN over GRE, hubs and spokes, registration, shortcut tunnels and Traffic Indications, IPsec by strongSwan, dynamic NBMA addresses, holdtime |
| `babel` | Babel: double-stack wired and wireless mesh IGP, wired/wireless modes, split-horizon, radio diversity and channels, hello/update intervals, RTT-based cost, smoothing half-life, IPv4/IPv6 redistribution |

If nothing fits, return `UNROUTABLE` with one sentence saying what was missing.
Do not guess.

## Task Routing

| Task Type | Go To | Description |
|-----------|-------|-------------|
| Understand the request | `stages/01-intent/CONTEXT.md` | Briefing plus the questions that must be answered |
| Ground it in the docs | `stages/02-evidence/CONTEXT.md` | Retrieval for the version of record, script |
| Decide the shape | `stages/03-plan/CONTEXT.md` | Blocks, daemons, security posture, rollback. Human approves |
| Emit the artifact | `stages/04-render/CONTEXT.md` | frr.conf and daemons from the approved plan |
| Check it mechanically | `stages/05-validate/CONTEXT.md` | Syntax and dangling references, script |
| Check it by judgment | `stages/06-review/CONTEXT.md` | Doctrine checklist plus operator commands |

## Routing

| Task | Go To |
|------|-------|
| Any new config request | Tech Pack Selection above, then `stages/01-intent/CONTEXT.md` |
| Resume after answering questions | `stages/01-intent/CONTEXT.md` |
| Resume to revise a plan | `stages/03-plan/CONTEXT.md` |
| Resume after approving a plan | `stages/04-render/CONTEXT.md` |
| Validation failed, fix the artifact | `stages/04-render/CONTEXT.md` |

## Shared Resources

| Resource | Location | Contains |
|----------|----------|----------|
| Execution rules | `shared/execution-rules.md` | Boundaries, version of record, output register. Every LLM stage loads it |
| Tech packs | `../skills/frr-file-builder/references/CONTEXT.md` | Routing into the per-technology reference collection, owned by the `frr-file-builder` skill |
| Skill body | `../skills/frr-file-builder/SKILL.md` | Integrated header, block ordering, Shared objects, Secrets, and Warnings |
| Onboarding | `setup/questionnaire.md` | Agent-level defaults |

## What to Load

Every token of irrelevant context is a token of diluted attention. Load the
minimum. Each stage CONTEXT.md declares its own Inputs table, and that table
is authoritative.

| Stage | Load These | Do NOT Load |
|-------|-----------|-------------|
| 01-intent | `shared/execution-rules.md`, tech pack `TECH.md` | syntax, examples, checklist: this stage writes no config |
| 02-evidence | nothing, script stage | anything, no model runs here |
| 03-plan | `shared/execution-rules.md`, tech pack `TECH.md` and `doctrine.md`, the `examples/` title list | syntax, example bodies: the plan names blocks and one shape, not commands |
| 04-render | `shared/execution-rules.md`, `frr-file-builder/SKILL.md` rules, tech pack `syntax.md`, the one example named by stage 03 | doctrine, questionnaire, every other example: those were settled in stage 03 |
| 05-validate | nothing, script stage | anything, no model runs here |
| 06-review | `shared/execution-rules.md`, tech pack `checklist.md`, tech pack `TECH.md` `"Verification Commands"` | syntax, examples: the checklist is self-contained |

## Context Rule

No stage reads everything. A stage loads only what the Inputs table of its own
CONTEXT.md declares. Reading on your own initiative is not allowed.

## Placeholders

`{{TECH}}` in a stage Inputs table resolves to the tech pack slug chosen at
the start of the run, for example `bgp`, turning
`../../../skills/frr-file-builder/references/{{TECH}}/` into
`../../../skills/frr-file-builder/references/bgp/`.

## Stage Handoffs

Each stage writes its artifacts to its own folder in the Run tree. The
next stage reads them from there. If a human edits an artifact, the next stage
picks up the edit.

Definition and execution live in different trees. This folder is the
definition: versioned, read only. Artifacts go to
`~/.network_agent/runs/builder/<stage>/` (under `config.Dir()`), so a contract
naming `../01-intent/brief.json` resolves to
`~/.network_agent/runs/builder/01-intent/brief.json`, and an Outputs row naming
`plan.md` is written to `~/.network_agent/runs/builder/03-plan/plan.md`.

One Run tree per agent, one active run at a time. A new request reuses
the same folders, so check `status` first if the previous run still
matters.

## Input Sources

The Source column of a stage Inputs table declares which layer the row belongs
to. The walker reads that column to decide what becomes system prompt and what
becomes the turn.

Every file path in a stage Inputs table resolves relative to that stage's
folder, choosing the tree by layer: Layer 3 resolves under
`<agent-root>/stages/<stage>/` (contained within `resources/agents/`), and
Layer 4 resolves under `~/.network_agent/runs/builder/<stage>/` (contained
within the Run tree).

| Source | Layer | Resolves against | Goes into |
|--------|-------|------------------|-----------|
| `Shared` | 3 | `<agent-root>/stages/<stage>/` | system prompt |
| `Tech pack` | 3 | `<agent-root>/stages/<stage>/`, with `{{TECH}}` bound | system prompt |
| `Reference` | 3 | `<agent-root>/stages/<stage>/` | system prompt |
| `Previous stage` | 4 | `~/.network_agent/runs/builder/<stage>/` | the turn |
| `Retry only` | 4 | `~/.network_agent/runs/builder/<stage>/`, only on a retry pass | the turn |
| `Resume only` | 4 | `~/.network_agent/runs/builder/<stage>/`, only on checkpoint resume | the turn |
| `User` | 4 | the current message | the turn |

Layer 3 is stable across runs and belongs in the system prompt, where it reads
as constraint. Layer 4 changes every run and belongs in the turn, where it
reads as material to work on.

## Input Scopes

The Section/Scope column is a closed vocabulary. The walker rejects an
unrecognized value when it loads the agent, so a typo or a scope written
as prose fails before any model call instead of silently dropping an input.

| Scope | Target | Means |
|-------|--------|-------|
| `Full file` | a file | the whole file |
| `Full text` | not a file | the live user turn |
| `All files` | a directory | every file in it |
| `Titles only` | a directory | `- <filename>: <first heading>` for each markdown file, sorted by name |
| `Named in <path>` | a directory | the one file named on line 1 of an artifact in the Run tree (`<path>` may be wrapped in backticks) |
| `"A"` / `"A" and "B"` | markdown | one or more named headings, in double quotes |
| `` `field` `` / `` `field[]` `` | JSON | the named field in backticks, serialized as `{"<field>": <value>}` |
| `Read by the script` | anything | a script stage reads it, nothing is assembled |

Double quotes mean markdown headings, backticks mean a JSON field. Nothing
else parses.

A `Named in` scope resolves `<path>` relative to `~/.network_agent/runs/builder/<stage>/`
and looks up the basename on line 1 inside the directory on its own row. A
value that escapes that directory, or names a file that is not there, stops
the run and lists the valid names. A missing artifact, an empty file, or
`none` counts as no selection, and the run continues without that input.
