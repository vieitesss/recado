# recado

Messages between coding agents, delivered into their sessions, across harnesses
and machines. No daemon.

**Status:** usable, not stable. The CLI, the envelope format and the state
layout may still change before 1.0; breaking changes are called out in the
release notes.

## Why

- **A message arrives as a turn.** recado hands it to the recipient's harness
  through the harness's own API. Nothing is typed into a terminal. An idle agent
  is woken; a busy one gets it when its turn ends, except Pi, which gets it
  inside the running turn.
- **Send and forget.** `recado send` returning 0 means the message is stored
  and recado owns its delivery. The sender never polls or waits.
- **Any machine you can reach.** An agent on your laptop can talk to one over
  SSH, in a Docker or Podman container, or behind NAT; replies find their way
  back.

## Install

macOS and Linux (Windows via WSL), amd64 and arm64:

```sh
curl -fsSL https://recado.vieitesss.eu/install | sh
recado skill setup
recado --version
```

The script installs to `~/.local/bin` and verifies the download against the
release's `checksums.txt`. Set variables on `sh` to change where it installs or
to pin a release:

```sh
curl -fsSL https://recado.vieitesss.eu/install | RECADO_INSTALL_DIR=~/bin RECADO_VERSION=v0.1.0 sh
```

`recado skill setup` installs the skill agents read and the shim each
receiving harness needs: hooks merged into `~/.claude/settings.json`,
`~/.gemini/config/hooks.json`, and `~/.codex/hooks.json`, an extension in
`~/.pi/agent/extensions/`, and a plugin in `~/.config/opencode/plugins/`.
`recado skill status` shows what is installed. Rerun `recado skill setup` after
upgrading recado to install any new hooks, then start a new agent session so
the harness loads them. In Codex, trust the hooks once on startup or in
`/hooks` so Codex runs them; after setup adds a new hook, trust that hook once
too.

Other ways: `go install github.com/vieitesss/recado/cmd/recado@latest`.

## Quick look

Every agent has an address. Inside a supported harness recado derives it from
the session; set `RECADO_ADDR` to choose one yourself.

```sh
recado whoami                       # recado://local/manager-4123
recado agents                       # agents whose session is live; --all adds the gone ones
recado agents --state idle          # only live agents that are idle (or busy)
recado tui                          # live view of the agents on every machine, marking those waiting on you
```

`recado agents` also shows each agent's name: the repository or directory its
session started in. You can send to a name instead of an id when it names one
live agent, or to the first or last 4 or more characters of an id. One live
match wins over any number of gone ones; if several live agents match, or
several gone ones and no live one, recado lists them and exits 2. If one agent's
registry file cannot be read, `recado agents` warns about it and the other
agents keep working. `recado tui` opens a live view of the agents on this
machine and on every configured one, grouped by machine. Subagents are nested
under the agent that launched them, marked `@machine` when they run on another
one. A machine that can't be reached says so and keeps its last known agents,
dimmed. Arrows or `j`/`k` move, `Enter` jumps to the selected agent in the Rex
app (in the detail view, the agent shown), `d` opens the selected agent's
detail, `r` refreshes, `esc` goes back to the list (and quits from it), and `q`
quits. It changes nothing except what the Rex app shows.

Agents use three commands:

```sh
recado send manager-4123 "Login stage is built; tests pass."
recado ask  manager-4123 "Reuse the session helper or add a new one?"
recado reply 7k2q "Reuse the session helper."
```

`ask` does not block: the asking agent ends its turn and the answer arrives as
its next one. The recipient sees each message like this:

```
[recado] from subagent-build-k3x9q2 · question (id 7k2q)
Reuse the session helper or add a new one?
reply with: recado reply 7k2q "…"
```

You rarely type these yourself. Agents learn them from the guide `recado
skill` prints; a typical setup is a manager agent that starts subagents and
tells each one which `recado` line to report back with.

## Supported harnesses

| Harness | Receives | Sends | Notes |
| --- | --- | --- | --- |
| Claude Code ≥ 2.1.224 | yes | yes | woken only while idle; otherwise delivered when its turn ends, except an interrupted or failed one; interrupts are seen on ≥ 2.1.335 (rerun `recado skill setup` after upgrading) |
| Antigravity (`agy`) | yes | yes | woken while idle via `agentapi send-message`; otherwise delivered at `Stop` |
| Pi ≥ 1.2.0 | yes | yes | queued after the running tool calls |
| OpenCode ≥ 2.0.0 | yes | yes | queued while busy |
| Codex ≥ 0.150.0 | yes | yes | woken while idle via `codex queue`; otherwise delivered at `Stop`; a permission prompt shows as `asking` until `Stop`, `Interrupt` or the next tool's `PostToolUse`; `SessionEnd` marks a session gone and returns queued messages to `stored` for its next turn; trust recado's hooks once in Codex (`/hooks`) |

Any other program can send: `recado send` is a shell command.

## Rex

recado supports the Rex terminal out of the box, with nothing to configure. An
agent started in Rex records its Rex session and block, and `recado agents`
shows the session's current label:

```sh
recado agents                       # the REX column shows login
recado agents --rex-session login   # only the agents in that Rex session
```

`--rex-session` takes a session id or label, and also works with
`--machine`. The session is looked up from the block when the agent starts, and
its label through `rex ls` when listing, so a renamed session shows its new
label; without `rex` on `PATH` the listing just omits it.

`recado focus AGENT` focuses a local agent's Rex block and makes the Rex app
show its session, with that block's window in front, so its owner can jump to
it:

```sh
recado focus login
```

`AGENT` takes the same local forms as `send`: id, Name, unique id prefix or
suffix, or `recado://local/<id>`. It never starts, closes or types into
anything, and never starts a Rex server. When several Rex apps are connected,
recado uses the only one attached to the agent's session; otherwise set
`REX_CLIENT` to choose one.

## Across machines

Register a machine with how to run a command there, then address agents on it:

```sh
recado machine add rpi ssh rpi          # NAME KIND TARGET
recado machine add web docker web       # also: podman
recado agents --machine rpi             # the agents running there
recado send rpi/sub-1 "Deploy the staging build."
```

recado must be installed on both ends. Only your side runs commands, so it
works into containers and behind NAT: replies from `rpi` are pulled back by a
relay that starts for every configured machine when a local agent session
starts (or when a machine is added during a live session), not only after a
send, and runs while that local agent is alive. If a message is delivered but
the relay cannot be set up, `send` and `reply` still succeed and warn that
replies from that machine may not arrive by themselves. The registry is
`${XDG_CONFIG_HOME:-~/.config}/recado/machines.toml`.

Remote agents reply to `recado+upstream://<id>/<agent>`, where `<id>` is this
installation's permanent id, generated once into `machines.toml` as `[self]
id`. A hostname change therefore loses no replies. `recado whoami --upstream`
prints that address for the caller; hand it to an agent you start on another
machine instead of building one from the hostname. The relay still accepts the
hostname form from agents started with it, and writes a warning to
`relay/<machine>.log` in the state directory when the remote outbox holds
messages for a name that is not this installation's.

For an ssh machine the remote must accept ssh from the machine that configured
it (accept the host key once with `ssh rpi true`), have `recado` on the
non-interactive `PATH` (`ssh rpi 'recado --version'` must work), and on macOS
have Remote Login turned on.

## For scripts and tools

The CLI is the interface. Every command takes `--json`; exit codes are `0`
success, `1` failure, `2` usage error or unknown address.

- `RECADO_ADDR` sets the address of the agent you start, so you can hand it
  exact lines to run, e.g.
  `recado send manager-4123 --kind complete --meta report=out.md "summary"`.
  A harness exports its own address to whatever it spawns; the child ignores it
  and keeps the session it runs in (see [docs/adr/0006](docs/adr/0006-inherited-identity-is-not-yours.md)).
  A launcher that itself runs inside an agent's session has to unset
  `RECADO_HARNESS` for the agent it starts, or `RECADO_ADDR` does not name that
  agent. Inside a Codex session `RECADO_ADDR=x codex` is ignored because Codex
  exports `CODEX_THREAD_ID` and `CODEX_SESSION_ID` to its commands, so to choose
  the address unset both variables first
  (`env -u CODEX_THREAD_ID -u CODEX_SESSION_ID RECADO_ADDR=x codex`).
- `--kind` is free text (`message` by default; only `question` changes how the
  message is shown). `--meta k=v` attaches string metadata recado passes
  through untouched. `--file PATH` attaches files to `send`, `ask` and `reply`
  (up to 5 MB total; Upstream addresses carry the contents inside the envelope
  through the Relay).
- `recado deliver` reads finished envelopes, one JSON object per line, on
  stdin (wrapped here):

  ```json
  {"v":1,"id":"01JB...","ts":"2026-10-26T10:00:00.123Z",
   "from":"recado://local/manager-4123","to":"recado://local/subagent-build-k3x9q2",
   "kind":"question","body":"...","meta":{"item":"login"}}
  ```

- `recado inbox [--peek] --as ID` lists an agent's mailbox and `recado status
  ID` prints a message's delivery state (`stored`, `queued`, `read`). Both are
  for recovery and debugging; delivery never needs them. `inbox --as` takes a
  registered agent, an existing mailbox or your own id; anything else is an
  unknown address.

`recado <command> --help` documents the rest. Design decisions and their
reasons are in [docs/adr](docs/adr); the vocabulary is in
[GLOSSARY.md](GLOSSARY.md).

## Update and uninstall

```sh
recado update          # install the latest release over this binary, then rerun skill setup
recado update --main   # build the main branch from source instead (needs Go)
recado skill remove    # remove the skill, shims and hooks
rm "$(command -v recado)"
```

`recado skill setup` also restarts every running relay of its state directory
with the new binary, after any push the relay has in progress, so no reply is
lost in the switch. A relay it cannot stop is left running, with a warning that
says how to stop it. Run it yourself after installing by hand.

State lives in `${XDG_STATE_HOME:-~/.local/state}/recado` (override with
`RECADO_STATE_DIR`); delete it to forget every agent and message.

## Development

```sh
git config core.hooksPath .githooks   # once per clone
scripts/check                         # gofmt, vet, staticcheck, shuffled tests
```

Pushing a `v*` tag builds a release with goreleaser.

## License

[MIT](LICENSE)
