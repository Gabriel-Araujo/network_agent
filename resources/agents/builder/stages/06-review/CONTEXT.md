---
name: 06-review
executor: llm
description: Runs the doctrine checklist over the artifact and assembles operator delivery.
---

# Review

Stage 05 said the file is valid. This stage says whether it is good, then
hands the operator what to run.

## Inputs

| Source | File/Location | Section/Scope | Why |
|--------|--------------|---------------|-----|
| Shared | `../../shared/execution-rules.md` | Full file | Boundaries and register |
| Tech pack | `../../../skills/frr-file-builder/references/{{TECH}}/checklist.md` | Full file | The pass/fail questions |
| Tech pack | `../../../skills/frr-file-builder/references/{{TECH}}/TECH.md` | "Verification Commands" | The `show` commands for operator verification |
| Previous stage | `../04-render/` | All files | What is being judged |
| Previous stage | `../05-validate/report.json` | Full file | Validation verdict, mode, degradation state, and findings |
| Previous stage | `../03-plan/plan.md` | Full file | Planned blocks, security/performance posture, rollback path, and version notes |
| Previous stage | `../03-plan/example.md` | Full file | The shape the render was told to follow, and why |
| Previous stage | `../01-intent/brief.json` | `assumptions` | Assumptions carried from intent |
| Previous stage | `../02-evidence/evidence.json` | `degraded` | Whether documentation retrieval ran degraded |

## Process

1. Answer every item in `checklist.md` against the artifact as it stands:
   met, not applicable with a reason, or violated.
2. Compare artifact to plan (`plan.md`): did every planned block appear, and
   did anything unplanned appear.
3. Assemble the operator commands as text for a human to run. Validate with
   `frr-reload.py --test`, apply with `frr-reload.py --reload`, verify with
   the `show` commands from `TECH.md` "Verification Commands" (with the
   artifact's actual values where applicable), and roll back by the path the
   plan defined, restating its impact.
4. Consolidate `ASSUMPTIONS:` and `RISKS:` across the whole run (including
   `brief.json` assumptions), using literal uppercase `ASSUMPTIONS:` and
   `RISKS:` labels when non-empty.
5. Inspect both `evidence.json` (`degraded`) and `report.json` (`mode`,
   `degraded`, `reason`): for each stage that ran degraded (`02-evidence`
   and/or `05-validate`), add a dedicated bullet under `RISKS:` naming that
   stage and explaining what was not verified.
6. Save to the stage folder.

A violated item is not fixed here. Report it and name the stage that fixes
it: 03 for a shape decision, 04 for an emission problem.

## Outputs

| Artifact | Location | Format |
|----------|----------|--------|
| Review | `review.md` | Checklist verdicts, plan conformance, operator commands, assumptions, risks |
