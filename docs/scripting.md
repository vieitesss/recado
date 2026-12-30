# Scripting and JSON API

The CLI is the integration boundary. Every command accepts `--json`. Exit codes are consistent across all commands:

| Exit code | Meaning |
| --- | --- |
| `0` | Success (message stored or held in Outbox). |
| `1` | Runtime failure. |
| `2` | Usage error or unknown address. |

## Custom addresses and environment variables

Set `RECADO_ADDR` when starting an agent to assign its address explicitly. You can then hand it exact commands to run, such as:

```sh
recado send manager-4123 --kind complete --meta report=out.md "summary"
```

A harness exports its own address to child processes it spawns, and recado ignores inherited addresses so a child keeps its own session (see [ADR 0006](adr/0006-inherited-identity-is-not-yours.md)).

- If a launcher runs inside an agent's session, unset `RECADO_HARNESS` for the child agent, or `RECADO_ADDR` will not apply to it.
- Inside a Codex session, Codex exports `CODEX_THREAD_ID` and `CODEX_SESSION_ID` to child commands. Unset both before passing `RECADO_ADDR`:

```sh
env -u CODEX_THREAD_ID -u CODEX_SESSION_ID RECADO_ADDR=worker-1 codex
```

## Kinds, metadata, and file attachments

- `--kind KIND`: free-text message type (`message` by default). Only `question` changes how recado formats delivery.
- `--meta k=v`: repeatable string metadata passed through untouched in the Envelope.
- `--file PATH`: repeatable attachment flag on `send`, `ask`, and `reply`, up to 5 MB total per message. Attachments sent to an Upstream address travel inside the Envelope through the Relay.

## Deliver raw envelopes

`recado deliver` reads finished Envelopes as JSON Lines from standard input (wrapped here for readability):

```json
{"v":1,"id":"01JB...","ts":"2026-10-26T10:00:00.123Z",
 "from":"recado://local/manager-4123","to":"recado://local/subagent-build-k3x9q2",
 "kind":"question","body":"...","meta":{"item":"login"}}
```

## Debugging and recovery

Normal delivery does not require polling. For recovery or debugging:

- `recado inbox [--peek] --as ID`: lists an agent's Mailbox. `--as` accepts a registered agent, an existing Mailbox, or your own id; anything else exits `2`.
- `recado status ID`: prints a message's delivery state (`stored`, `queued`, or `read`).
- `recado outbox`: lists messages held for another Machine.

## Stream the live agent tree (`--watch --json`)

`recado agents --watch --json` streams the live agent tree as JSON Lines, emitting one full snapshot on startup, after every change, and at least every 60 seconds.

It polls local agents every 2 seconds and remote Machines every 60 seconds. Write `remote 10` or `remote 60` on standard input to change the remote poll interval (`remote 10` also polls any Machine immediately if its last read is older). Unrecognized lines on standard input print a warning to standard error and are ignored.

`--watch` requires `--json` and cannot be combined with `--all`, `--state`, `--machine`, or `--rex-session`. It exits `0` on `SIGINT`, `SIGTERM`, or when standard output closes.

### Snapshot fields

| Field | Meaning |
| --- | --- |
| `v` | Format version (`1`). Readers should reject unknown versions and ignore unknown fields. |
| `waiting`, `asking` | Total Waiting agents across all Machines, and how many of those are `asking`. |
| `machines` | Machines in display order, with `local` first. |
| `status` | `ok`, `connecting` (never read yet), or `unreachable` (last read failed). Both `connecting` and `unreachable` may still list last-known or `unknown` agents without `as_of`. |
| `error` | Failure reason when `status` is `unreachable`. |
| `as_of` | Timestamp of the last successful read; omitted if none succeeded. |
| `agents` | Agent rows in display order, pre-nested. A row's parent is the nearest row above it with a smaller `depth`. |

### Agent fields

Unknown or inapplicable fields are omitted.

| Field | Meaning |
| --- | --- |
| `id`, `address`, `name` | Same as `recado agents --json`. `address` is unique within a snapshot. |
| `upstream` | For this Machine's agents when an installation id exists: `recado+upstream://<installation id>/<agent id>`. Omitted for remote agents and before an installation id is created. |
| `depth` | Nesting depth (`0` at the top, `+1` per Subagent level). |
| `state` | `busy`, `asking`, `idle`, `gone` (session ended while its launch is still open), or `unknown` (launched on a Machine that has never answered). `gone` and `unknown` have no `since`, are never `waiting`, are not live, and appear after live siblings. |
| `waiting` | `true` when the agent needs its owner to act next. |
| `subagent` | `true` when a Subagent appears at the top level because its creator is not listed. |
| `machine` | The agent's own Machine when different from the Machine it is listed under. |
| `dir` | Working directory (`~` for this Machine's home; absolute path for remote Machines). |
| `harness` | `claude`, `pi`, `opencode`, `agy`, or `codex`. |
| `model` | Model identifier. |
| `since` | Timestamp when the agent entered its current state. |

An `unknown` agent carries only `id`, `address`, `depth`, `state`, and `dir`, plus `subagent`, `machine`, and `upstream` where they apply.
