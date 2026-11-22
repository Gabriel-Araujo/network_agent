---
name: 04-render
executor: llm
description: Emits frr.conf and daemons from the approved plan.
---

# Render

Turns the approved plan into artifacts. The plan already passed a human
checkpoint, so this stage executes it rather than reconsidering it.

## Inputs

| Source | File/Location | Section/Scope | Why |
|--------|--------------|---------------|-----|
| Shared | `../../shared/execution-rules.md` | Full file | Boundaries and register |
| Shared | `../../../skills/frr-file-builder/SKILL.md` | "Rules for every configuration" and "Shared objects" and "Warnings" | Integrated header, block ordering, Shared objects, Secrets, and Warnings |
| Tech pack | `../../../skills/frr-file-builder/references/{{TECH}}/syntax.md` | Full file | Artifact shape and syntax rules |
| Tech pack | `../../../skills/frr-file-builder/references/{{TECH}}/examples/` | Named in `../03-plan/example.md` | Canonical shape |
| Previous stage | `../03-plan/plan.md` | Full file | What to emit |
| Previous stage | `../02-evidence/evidence.json` | Full file | Syntax for the version of record |
| Retry only | `../04-render/` | All files | Previous rendered artifacts to patch surgically on retry |
| Retry only | `../05-validate/report.json` | `findings[]` | What failed, on a retry pass |

## Process

1. Emit one section of `frr.conf` per block in the plan, in the plan's order,
   following the header, ordering, Shared objects, Secrets, and Warnings rules
   in `SKILL.md` and `syntax.md`. Never emit `frr version`.
2. Copy only structure from the named example, never its values or
   prefix-length modifiers (`le`/`ge`): an exact prefix match (such as
   `0.0.0.0/0`) must not carry `le` or `ge`. Replace generic placeholders such
   as `<IN-NAME>`/`<OUT-NAME>` with descriptive names.
3. Introduce nothing the plan does not list. Noticing a missing block, stop
   and name it. A render that invents invalidates the approval checkpoint.
4. Give every line carrying a timer, limit, or threshold a `!` comment on its
   own line right above the command stating its expected effect (never inline
   `!` after a command).
5. Never write literal secrets or placeholders (`{{...}}`, `<SECRET>`). Omit
   secret lines (`key-string`, `password`, `authentication-key`,
   `message-digest-key`) and write the `! WARNING:` comment required by
   `SKILL.md` in their place.
6. Emit `daemons` and/or `vtysh.conf` only if the plan said enablement changes.
   Never emit per-daemon files such as `bgpd.conf` or `ospfd.conf`.
   - `daemons` uses `/etc/frr/daemons` `key=value` syntax (`zebra=yes`,
     `bgpd=no`, `ospfd=yes`, `bfdd=yes` — never `enable <daemon>`).
   - `vtysh.conf` carries `service integrated-vtysh-config`.
7. Save to the stage folder.

On a retry, start from the previous artifacts in `../04-render/` and fix only
the items in `report.json`. No wholesale rewrite.

## Audit

| Check | Pass Condition |
|-------|---------------|
| Plan conformance | Every planned block emitted, nothing unplanned emitted |
| Declaration order | Every policy object is defined before the block referencing it |
| Protocol completeness | Every planned session, adjacency, or profile carries the activation and binding lines required by `syntax.md` |
| Secrets | No password, `key-string`, or placeholder (`{{...}}`, `<SECRET>`) appears in any output file; omitted secrets carry `! WARNING:` |
| Annotation | Every line carrying a timer, limit, or threshold has a `!` comment on its own line above it (no inline `!` comments) |

## Outputs

| Artifact | Location | Format |
|----------|----------|--------|
| Config | `frr.conf` | Integrated FRR configuration |
| Daemons | `daemons` | Only when the plan called for it (`<daemon>=yes\|no`) |
| vtysh | `vtysh.conf` | Only when the plan called for it (`service integrated-vtysh-config`) |
