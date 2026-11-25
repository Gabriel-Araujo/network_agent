---
name: 04-render
executor: llm
description: Emits frr.conf and daemons from the approved plan, one target FRR device per call.
---

# Render

Turns the approved plan into FRR configuration artifacts for **one target FRR
device** per call. The plan already passed a human checkpoint, so this stage
executes it rather than reconsidering it.

## Inputs

| Source | File/Location | Section/Scope | Why |
|--------|--------------|---------------|-----|
| Shared | `../../shared/execution-rules.md` | Full file | Boundaries and register |
| Shared | `../../../skills/frr-file-builder/SKILL.md` | "Rules for every configuration" and "Shared objects" and "Warnings" | Integrated header, block ordering, Shared objects, Secrets, and Warnings |
| Tech pack | `../../../skills/frr-file-builder/references/{{TECH}}/syntax.md` | Full file | Artifact shape and syntax rules |
| Tech pack | `../../../skills/frr-file-builder/references/{{TECH}}/examples/` | Named in `../03-plan/example.md` | Canonical shape |
| Previous stage | `../02-evidence/evidence.json` | Full file | Syntax for the version of record |
| Previous stage | `../01-intent/brief.json` | Full file | Authoritative topology facts (ASNs, IPs, loopbacks, peer relationships) |
| Previous stage | `../03-plan/plan.md` | Full file | What to emit for the target device |
| Retry only | `../04-render/` | All files | Previous rendered artifacts for the target device to patch surgically on retry |
| Retry only | `../05-validate/report.json` | `findings[]` | What failed for the target device, on a retry pass |

## Process

1. Emit the exact bare artifacts requested for the single target FRR device
   named in the `## Target Device` directive at the end of the user prompt:
   - Always emit `frr.conf` as a single integrated FRR configuration for this
     target router ONLY (never emit configurations for other routers or
     external peers).
   - Emit `daemons` and/or `vtysh.conf` ONLY when explicitly listed in the
     `## Target Device` required artifacts list.
   - Always use bare filenames (`frr.conf`, `daemons`, `vtysh.conf`). The
     Walker handles any per-device directory prefix when writing to disk.
   - Follow the header, ordering, Shared objects, Secrets, and Warnings rules
     in `SKILL.md` and `syntax.md`. Never emit `frr version`.
   - In FRR BGP, `neighbor <target> remote-as <ASN>` MUST use a bare IPv4/IPv6
     address (or a declared `peer-group` name, or `neighbor <iface> interface
     remote-as ...` for BGP unnumbered) — NEVER a hostname, device label, or
     CIDR with `/mask`.
   - Write **one `neighbor` attribute per line** (e.g., `neighbor <ip> remote-as <ASN>`
     on one line and `neighbor <ip> description ...`, `neighbor <ip> update-source ...`,
     `neighbor <ip> bfd` on separate lines — never chain multiple attributes onto one line).
2. Copy only structure from the named example, never its values or
   prefix-length modifiers (`le`/`ge`): an exact prefix match (such as
   `0.0.0.0/0` or `203.0.113.0/24`) must not carry `le` or `ge`. Replace
   generic placeholders such as `<IN-NAME>`/`<OUT-NAME>` with descriptive
   names. If an example illustrates two roles (such as reflector and client),
   emit ONLY the role that belongs to this target router.
3. Introduce nothing the plan does not list. Noticing a missing block, stop
   and name it. A render that invents invalidates the approval checkpoint.
4. Give every line carrying a timer, limit, or threshold a `!` comment on its
   own line right above the command stating its expected effect (never inline
   `!` after a command).
5. Never write literal secrets or placeholders (`{{...}}`, `<SECRET>`). Omit
   secret lines (`key-string`, `password`, `authentication-key`,
   `message-digest-key`) and write the `! WARNING:` comment required by
   `SKILL.md` in their place.
6. Never emit per-daemon files such as `bgpd.conf` or `ospfd.conf`, and NEVER
   emit `README.md`, `plan.md`, or `review.md` in this stage (`README.md` is
   generated later by stage `06-review`).
   - `daemons` uses `/etc/frr/daemons` `key=value` syntax (`zebra=yes`,
     `bgpd=no`, `ospfd=yes`, `bfdd=yes` — never `enable <daemon>`).
   - `vtysh.conf` carries `service integrated-vtysh-config`.
7. Save to the stage folder.

On a retry, start from the previous artifacts for this target device (shown
with reference line numbers matching `report.json`) and fix ONLY the findings
reported for this device. Re-emit all required bare artifacts for this device
cleanly WITHOUT line numbers. No wholesale rewrite of unaffected sections.

## Audit

| Check | Pass Condition |
|-------|---------------|
| Exact target files | Every bare artifact listed in `## Target Device` is emitted, and nothing extra |
| Plan conformance | Every planned block for the target router is emitted, nothing unplanned emitted |
| Declaration order | Every policy object is defined before the block referencing it |
| Protocol completeness | Every planned session, adjacency, or profile carries the activation and binding lines required by `syntax.md` |
| Secrets | No password, `key-string`, or placeholder (`{{...}}`, `<SECRET>`) appears in any output file; omitted secrets carry `! WARNING:` |
| Annotation | Every line carrying a timer, limit, or threshold has a `!` comment on its own line above it (no inline `!` comments) |

## Outputs

| Artifact | Location | Format |
|----------|----------|--------|
| Config | `frr.conf` | Integrated FRR configuration for the target device (bare filename; Walker prefixes `<slug>/` in multi-device topologies) |
| Daemons | `daemons` | Only when listed in `## Target Device` (`<daemon>=yes\|no`) |
| vtysh | `vtysh.conf` | Only when listed in `## Target Device` (`service integrated-vtysh-config`) |
