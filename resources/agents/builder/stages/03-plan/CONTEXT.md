---
name: 03-plan
executor: llm
checkpoint: always
description: Decides the shape of the configuration and submits it for human approval.
---

# Plan

Decides what the configuration will contain. No line of `frr.conf` comes out
of here: the plan names blocks, not commands.

## Inputs

| Source | File/Location | Section/Scope | Why |
|--------|--------------|---------------|-----|
| Shared | `../../shared/execution-rules.md` | Full file | Boundaries and register |
| Tech pack | `../../../skills/frr-file-builder/references/{{TECH}}/TECH.md` | "Daemons" and "Vocabulary" | Which daemons are defensible |
| Tech pack | `../../../skills/frr-file-builder/references/{{TECH}}/doctrine.md` | Full file | The posture the plan must declare against |
| Tech pack | `../../../skills/frr-file-builder/references/{{TECH}}/examples/` | Titles only | The canonical shapes available to name |
| Previous stage | `../01-intent/brief.json` | Full file | What the user asked for |
| Previous stage | `../02-evidence/evidence.json` | Full file | What the version of record supports |
| Resume only | `plan.md` | Full file | Previous plan to revise on user feedback |
| Resume only | `example.md` | Full file | Previous example selection to keep or revise |
| User | Current turn | Full text | Revision feedback on resume |

## Process

Write `plan.md` with these exact seven English `##` headings in this exact
order (do NOT add an 8th `## Canonical shape` heading inside `plan.md` — that
belongs only in `example.md`). Write the prose under each heading in the user's
language while keeping the seven headings verbatim in English:

1. `## Files touched`:
   - Count topology **exclusively** over devices with `managed: true` in
     `brief.json` (never include `managed: false` external peers).
   - List **exclusively** the FRR configuration artifacts that stage `04-render`
     will emit — one bullet per file, starting with the relative path in
     backticks: `` - `<path>` — <reason> ``.
   - **Do NOT list `README.md`** (or `review.md`) here — `README.md` is
     generated later by stage `06-review` at delivery time.
   - **Single managed FRR device** (`len(managed) == 1`, regardless of how many
     `managed: false` peers exist): flat root layout:
     - `` - `frr.conf` — <reason> `` (mandatory)
     - `` - `daemons` — <reason> `` and/or `` - `vtysh.conf` — <reason> `` ONLY
       when daemon enablement changes.
   - **Multi-device topology** (`len(managed) >= 2`): every artifact MUST live
     under `<slug>/` where `<slug>` is the canonical lowercase `[a-z0-9-]` slug
     derived from each `managed: true` device's `label` (e.g. `rr1`, `leaf1`,
     `edge-01`; no uppercase, `_`, or `.`):
     - `` - `<slug>/frr.conf` — <reason> `` (mandatory for every managed device)
     - `` - `<slug>/daemons` — <reason> `` and/or `` - `<slug>/vtysh.conf` — <reason> ``
       ONLY on devices where daemon enablement changes.
     - NEVER mix root `frr.conf`/`daemons`/`vtysh.conf` with `<slug>/...`, and
       NEVER combine multiple routers inside one `frr.conf`.
2. `## Daemons`: which stay enabled (per device role when multi-device). Every
   daemon beyond the pack's minimum gets a one-line justification.
3. `## Blocks`: enumerate what stage 04 will emit, in declaration order. One
   item per block, no FRR commands or syntax.
   - When multi-device (`len(managed) >= 2`), group the planned blocks per
     managed device using **exact** `### <slug>/frr.conf` subheadings — one per
     `<slug>` listed in `## Files touched` (optional shared intro notes before
     the first `###` are allowed; do not create `### <slug>/daemons` or
     `### <slug>/vtysh.conf`).
   - Stage 04 does not read `brief.json`, so every identity value from
     `brief.json` — including BOTH `known_facts` and `assumptions` (hostname,
     local AS, router-id, every peer's bare IP address, local loopback/interface
     IP addresses, peer AS, exact prefixes and match rules, interfaces, areas,
     NET, key-chain names, VRFs) — must appear verbatim here for each device
     that uses it. Never list a BGP/BFD peer by device label alone without its
     exact bare peer IP address.
4. `## Security posture`: walk `doctrine.md` item by item. Declare each as met,
   not applicable with a reason, or a regression. Include a `SECURITY WARNING`
   banner ONLY when at least one item is an actual regression (do not write a
   standalone `Security Regression:` heading when there are no regressions).
5. `## Performance posture`: every timer, limit, or threshold gets a numeric
   value and its expected effect.
6. `## Rollback`: differentiated by artifact. `frr.conf` (or `<slug>/frr.conf`)
   only: restore the file and hot reload, no restart. `daemons` or `vtysh.conf`:
   restore and restart the daemon, which drops every session or adjacency on it.
   Flag the second as high impact here, not only at delivery.
7. `## Version notes`: each version-gated feature the plan uses, with the
   evidence that confirms it, or `ASSUMPTION: FRR version unknown` when
   evidence is degraded or version is unknown.
8. Canonical shape (`example.md`, separate artifact — never inside `plan.md`):
   line 1 is only the bare filename from the `examples/` title list (no `/` or
   `..`), or `none` if nothing fits; line 2 is `why: <one-line justification>`.
9. On a resume pass (`revise`), update the previous `plan.md` and `example.md`
   to apply the user's feedback while preserving unchanged decisions. Save to
   the stage folder.

## Checkpoints

| After Step | Agent Presents | Human Decides |
|------------|----------------|---------------|
| 9 | `plan.md` in full (with any `SECURITY WARNING` banner from `## Security posture`), plus `example.md` | Approve, request revision, or edit either file directly |

The run always stops at step 9. Stage 04 consumes whatever is on disk at
resume, so a human edit becomes the plan. A name in `example.md` that no file
in `examples/` matches stops the run at resume and lists the valid names.

## Audit

| Check | Pass Condition |
|-------|---------------|
| Exact headings | `plan.md` has the exact seven English `##` headings in order |
| Parseable files touched | `## Files touched` lists only `04-render` FRR artifacts as `` - `<path>` — <reason> `` bullets (no `README.md`), matching `managed: true` devices 1-to-1 with `[a-z0-9-]` slugs |
| Multi-device blocks | In multi-device mode, `## Blocks` carries exactly one `### <slug>/frr.conf` subheading per device listed in `## Files touched` |
| Identity preservation | Every identity value from `brief.json` appears verbatim in `## Blocks` |
| Doctrine coverage | Every item in `doctrine.md` has a verdict, none skipped |
| No syntax | No FRR command appears anywhere in `plan.md` |
| Numbers justified | Every timer or threshold states its effect and why that value |
| Rollback impact | The rollback section names session or adjacency loss explicitly when daemons change |
| Example justified | `example.md` carries a bare filename (or `none`) on line 1 and a `why:` line |

## Outputs

| Artifact | Location | Format |
|----------|----------|--------|
| Plan | `plan.md` | The seven exact English `##` sections above, in order |
| Shape | `example.md` | Line 1 bare filename from `examples/` (or `none`), line 2 `why: <justification>` |
