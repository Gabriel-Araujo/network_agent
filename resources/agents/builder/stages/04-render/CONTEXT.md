---
name: 04-render
executor: llm
description: Emits all planned FRR configuration files (frr.conf, daemons, vtysh.conf) from the approved plan in a single pass.
---

# Render

Turns the approved plan into ALL planned FRR configuration artifacts in a
**single pass** (single-device root layout or multi-device `<slug>/` layout).
The plan already passed a human checkpoint, so this stage executes it rather
than reconsidering it.

## Inputs

| Source | File/Location | Section/Scope | Why |
|--------|--------------|---------------|-----|
| Shared | `../../shared/execution-rules.md` | Full file | Boundaries and register |
| Shared | `../../../skills/frr-file-builder/SKILL.md` | "Rules for every configuration" and "Shared objects" and "Warnings" | Integrated header, block ordering, Shared objects, Secrets, and Warnings |
| Tech pack | `../../../skills/frr-file-builder/references/{{TECH}}/syntax.md` | Full file | Artifact shape and syntax rules |
| Tech pack | `../../../skills/frr-file-builder/references/{{TECH}}/examples/` | Named in `../03-plan/example.md` | Canonical shape |
| Previous stage | `../02-evidence/evidence.json` | Full file | Syntax for the version of record |
| Previous stage | `../01-intent/brief.json` | Full file | Authoritative topology facts (ASNs, IPs, loopbacks, peer relationships) |
| Previous stage | `../03-plan/plan.md` | Full file | Complete approved plan and `## Files touched` list |
| Retry only | `../04-render/` | All files | Previous rendered artifacts to patch surgically on retry |
| Retry only | `../05-validate/report.json` | `findings[]` | What failed in validation, on a retry pass |

## Process

1. Emit ALL FRR configuration artifacts listed in `## Files touched` of
   `plan.md` (and reiterated in the closed list of `## Output Format (Walker Contract)`)
   in a **single response**:
   - **Single managed FRR device**: emit bare root filenames (`frr.conf`, plus
     `daemons` and/or `vtysh.conf` ONLY when listed in `## Files touched`).
   - **Multi-device topology (2+ managed FRR routers)**: emit `<slug>/frr.conf`
     for every managed FRR router listed in `## Files touched`, plus
     `<slug>/daemons` and/or `<slug>/vtysh.conf` ONLY on devices where listed.
     Never mix root filenames with `<slug>/...` paths, never combine multiple
     routers into one `frr.conf`, and never emit configs for external peers
     (`managed: false`).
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
   apply each role only to the router(s) that own that role in `plan.md`.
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

On a retry, start from the previous rendered artifacts in `../04-render/`
(shown with reference line numbers matching `report.json`) and fix ONLY the
findings reported in `report.json`. Re-emit ALL planned artifacts cleanly
WITHOUT line numbers, preserving unaffected files and sections verbatim (no
wholesale rewrite).

## Audit

| Check | Pass Condition |
|-------|---------------|
| Exact planned files | Every path listed in `## Files touched` of `plan.md` is emitted, and nothing extra |
| Plan conformance | Every planned block for every managed router is emitted, nothing unplanned emitted |
| Declaration order | Every policy object is defined before the block referencing it |
| Protocol completeness | Every planned session, adjacency, or profile carries the activation and binding lines required by `syntax.md` |
| Secrets | No password, `key-string`, or placeholder (`{{...}}`, `<SECRET>`) appears in any output file; omitted secrets carry `! WARNING:` |
| Annotation | Every line carrying a timer, limit, or threshold has a `!` comment on its own line above it (no inline `!` comments) |

## Outputs

| Artifact | Location | Format |
|----------|----------|--------|
| Config | `frr.conf` | Integrated FRR configuration (root `frr.conf` for single device, or `<slug>/frr.conf` per managed device in multi-device topologies) |
| Daemons | `daemons` | Only when listed in `## Files touched` (`<daemon>=yes\|no`; root or `<slug>/daemons`) |
| vtysh | `vtysh.conf` | Only when listed in `## Files touched` (`service integrated-vtysh-config`; root or `<slug>/vtysh.conf`) |
