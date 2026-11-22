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
order. Write the prose under each heading in the user's language while keeping
the seven headings verbatim in English:

1. `## Files touched`: `frr.conf` always, `daemons` or `vtysh.conf` only if
   daemon enablement changes. Say which and why.
2. `## Daemons`: which stay enabled. Every daemon beyond the pack's minimum
   gets a one-line justification.
3. `## Blocks`: enumerate what stage 04 will emit, in declaration order. One
   item per block, no FRR commands or syntax. Stage 04 does not read
   `brief.json`, so every identity value from `brief.json` (hostname, local AS,
   router-id, peer address, peer AS, exact prefixes and match rules, interfaces,
   areas, NET, key-chain names, VRFs) must appear verbatim here.
4. `## Security posture`: walk `doctrine.md` item by item. Declare each as met,
   not applicable with a reason, or a regression. If any item is a regression,
   include a `SECURITY WARNING` banner here.
5. `## Performance posture`: every timer, limit, or threshold gets a numeric
   value and its expected effect.
6. `## Rollback`: differentiated by artifact. `frr.conf` only: restore the file
   and hot reload, no restart. `daemons` or `vtysh.conf`: restore and restart
   the daemon, which drops every session or adjacency on it. Flag the second as
   high impact here, not only at delivery.
7. `## Version notes`: each version-gated feature the plan uses, with the
   evidence that confirms it, or `ASSUMPTION: FRR version unknown` when
   evidence is degraded or version is unknown.
8. Canonical shape (`example.md`): line 1 is only the bare filename from the
   `examples/` title list (no `/` or `..`), or `none` if nothing fits; line 2
   is `why: <one-line justification>`.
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
