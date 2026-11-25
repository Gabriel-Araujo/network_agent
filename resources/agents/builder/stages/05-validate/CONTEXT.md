---
name: 05-validate
executor: script
description: Mechanical validation of the rendered artifacts, syntax and references.
---

# Validate

Deterministic checks only. Says whether the file is valid, not whether it is
good. Judgment belongs to stage 06.

Implementation: `internal/frr/validate`.

## Inputs

| Source | File/Location | Section/Scope | Why |
|--------|--------------|---------------|-----|
| Previous stage | `../04-render/` | Read by the script | The artifacts under test |

## Process

1. Check syntax against the version of record (`validate.ModeDaemon`,
   `Strict: false`) when the container runtime and FRR image are available.
2. Run the deterministic static pass: per-daemon files, literal secrets or
   placeholders, inline `!` comments, `frr version`, declaration order,
   dangling references, IP/ASN/VRF consistency, and `daemons`/`vtysh.conf`
   format when emitted.
3. Combine and deduplicate findings, and write `report.json`.

## Outputs

| Artifact | Location | Format |
|----------|----------|--------|
| Report | `report.json` | `pass` bool, `mode` (`daemon` or `static`), `degraded` bool, `reason`, `round_trip`, `findings[]` with `severity`, `file`, `line`, `rule`, `message` |

## Degradation

When the container runtime or FRR image is unavailable, run the static pass
only and write `mode: "static"`, `degraded: true`, and `reason`. Never mask
static errors and never attempt `ModeGrammar` without a container runtime.

## Loop

`pass: false` returns the run to stage 04 with the report added to its Inputs.
Cap of two round trips. On the third, the run stops and hands the report to
the user: a persistent failure means the plan is wrong, not the render, and
the place to fix that is stage 03.
