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
| User | Current turn | Full text | The request itself, or answers on resume |

## Process

1. State the objective in one sentence: what the artifact must do.
2. List every device involved in `devices`, including peers the user did not
   name. For each object include `label`, `role`, `platform` (FRR by default),
   and `daemons`.
   - Keep every router or peer name supplied by the user verbatim as `label`.
   - Only invent a short stable placeholder (`R1`, `peer-eth1`) when no name
     was given, and reuse it for the rest of the run.
3. List every session or adjacency in `sessions`: each object carries `from`
   (device label), `to` (device label), `type`, and `interface` when stated.
   Even when the user only names transit interfaces without naming remote
   routers, create placeholder peer device(s) in `devices` and one entry in
   `sessions` per transit interface.
4. List `known_facts`: only what the user said or what a file that was read
   contains.
5. Cross check against the "Required Facts" section of the tech pack `TECH.md`:
   - Ask only missing items from `### Always Ask`.
   - Ask an item from `### Ask When the Request Implies It` only when the
     request explicitly mentions that feature; never ask speculative questions
     about unmentioned features.
   - Never ask items under `### Warn, Never Ask` or `### Never Ask`.
   - Write each question in `questions.md` in the user's language, separated by
     a blank line, each followed by a `why:` line naming the later stage it
     unblocks.
6. On a resume pass (when previous `brief.json` and `questions.md` are loaded
   via `Resume only`), merge every fact from the previous `brief.json` with the
   user's new answers without dropping any original fact. Emit an empty
   `questions.md` once no must-ask facts remain.
7. Save to the stage folder.

Design nothing. Write no config. Suggest no syntax. This stage understands.

## Checkpoints

| After Step | Agent Presents | Human Decides |
|------------|----------------|---------------|
| 6 | `questions.md`, if it has any entries | The missing identity facts |

Empty `questions.md` means no pause: the run proceeds to stage 02.

## Audit

| Check | Pass Condition |
|-------|---------------|
| Peer completeness | Every session or adjacency names two devices (`from`, `to`), even if one is a placeholder label |
| No invention | No identity value required by `TECH.md` "Required Facts" appears unless the user supplied it |
| Question reasons | Every entry in `questions.md` carries a `why:` line stating which later stage it unblocks |
| Label stability | Every device label used in `sessions` also appears in `devices` |

## Outputs

| Artifact | Location | Format |
|----------|----------|--------|
| Briefing | `brief.json` | JSON object with `objective`, `devices` (`label`, `role`, `platform`, `daemons`), `sessions` (`from`, `to`, `type`, `interface`), `known_facts`, `assumptions` |
| Questions | `questions.md` | One question per missing must-ask fact (in the user's language), separated by blank lines, each with a `why:` line. Empty file if none |
