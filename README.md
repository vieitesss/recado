<p align="center">
  <img src="docs/assets/logo.svg" alt="recado" width="380" />
</p>

<p align="center">
  <strong>Your agents talk. You stay in the terminal.</strong>
</p>

<p align="center">
  <a href="https://github.com/vieitesss/recado/releases/latest"><img src="https://img.shields.io/github/v/release/vieitesss/recado?color=ffcf33&labelColor=131317" alt="Latest release" /></a>
  <a href="https://github.com/vieitesss/recado/actions/workflows/check.yml"><img src="https://img.shields.io/github/actions/workflow/status/vieitesss/recado/check.yml?branch=main&label=CI&labelColor=131317" alt="CI status" /></a>
  <a href="go.mod"><img src="https://img.shields.io/github/go-mod/go-version/vieitesss/recado?labelColor=131317" alt="Go version" /></a>
  <a href="LICENSE"><img src="https://img.shields.io/github/license/vieitesss/recado?labelColor=131317" alt="MIT License" /></a>
  <img src="https://img.shields.io/badge/status-pre--1.0-f59e0b?labelColor=131317" alt="Pre-1.0 status" />
</p>

recado carries messages between coding agents across harnesses and machines, delivered directly into their sessions as turns. No always-on daemon, and no typing into terminals.

https://github.com/user-attachments/assets/c759a112-4c44-4397-bdf8-a921e02b8f98

> **Status:** usable, pre-1.0. The CLI, envelope format, and state layout may still change before 1.0. Breaking changes are noted in each release.

## Why recado

Running more than one coding agent usually turns you into a copy-paste router between terminal panes. recado removes that manual loop in three common setups:

- **Cross-harness handoffs.** Keep Claude Code and Codex open on the same repository and let them ask questions, report broken tests, and hand off fixes directly instead of copying context between panes.
- **Laptop and remote machines.** Start an agent on a remote server, Raspberry Pi, or Docker container and message it from your laptop. When a machine is off or asleep, recado holds the message in an Outbox and delivers it once the machine comes back.
- **Parallel Subagents without babysitting.** Let a manager agent launch parallel Subagents for tests, docs, or fixes while you keep `recado tui` open. You only step in when an agent is `Waiting` on an answer from you.

## Quick start

Install on macOS and Linux (Windows via WSL), amd64 and arm64:

```sh
curl -fsSL https://recado.vieitesss.eu/install | sh
recado skill setup
recado --version
```

The installer places `recado` in `~/.local/bin` and verifies `checksums.txt`. Override the directory or pin a version with `RECADO_INSTALL_DIR=~/bin RECADO_VERSION=v0.13.0 sh`, or install with Go (`go install github.com/vieitesss/recado/cmd/recado@latest`).

`recado skill setup` installs the skill guide that agents read and the Shim each receiving harness needs. Start a new agent session afterward so the harness loads the Shim. In Codex, trust recado's hooks once on startup or in `/hooks`.

## How to use it

Every agent gets an address automatically inside a supported harness. You rarely type message commands yourself because agents learn them from `recado skill`, though every command also works straight from your shell.

### Message between agents

```sh
recado agents                                                 # list live agents (--all adds gone ones)
recado send codex "Login stage is built; tests pass."         # tell an agent something
recado ask  codex "Reuse the session helper or add a new one?" # ask without blocking
recado reply 7k2q "Reuse the session helper."                 # answer by short id
```

`send` and `ask` return `0` as soon as recado owns delivery. The sender never polls or waits. `ask` lets the asking agent end its turn, and the answer arrives as its next turn:

```
[recado] from subagent-build-k3x9q2 · question (id 7k2q)
Reuse the session helper or add a new one?
reply with: recado reply 7k2q "..."
```

You can address an agent by its id, its Name (the directory its session started in, when unique among live agents), or any unique 4+ character prefix or suffix of its id.

### Watch every agent in one place

```sh
recado tui
```

`recado tui` opens a live dashboard of every agent on your local Machine and all configured remote Machines. It nests Subagents under the agent that launched them, shows held Outbox counts per Machine, and highlights agents that are `Waiting` on you.

- `j`/`k` or arrows move selection, `d` opens details, `y` copies the agent's address, `r` refreshes, and `q` quits.
- Pressing `Enter` jumps directly to the selected agent's pane when running in [Rex](https://www.superlogical.com/rex).

### Work across machines

Register any Machine you can reach over SSH, Docker, or Podman (with `recado` installed on both ends):

```sh
recado machine add rpi ssh rpi          # also: docker, podman
recado agents --machine rpi             # list agents on rpi
recado send rpi/sub-1 "Deploy the staging build."
```

Only your side runs commands, so this works into containers and behind NAT. For direct two-way delivery over mutual TLS 1.3 (for example over Tailscale), you can pair two Machines as Peers. See [Across machines](docs/machines.md).

### Launch Subagents

> **Terminal support:** Messaging, remote Machines, and `recado tui` work in **any terminal**. Launching Subagents (`recado subagent`) and jumping to panes from the TUI (`Enter` / `recado focus`) require [Rex](https://www.superlogical.com/rex).

Inside Rex (or with `--session NAME`), an agent can launch isolated Subagents locally or on a remote SSH Machine, wait for completion, check commits, and clean up:

```sh
recado subagent launch --item auth-fix <<'EOF'
Fix token refresh expiry in internal/auth/token.go.
Done when go test ./internal/auth/... passes and the fix is committed.
EOF
```

See [Subagents](docs/subagents.md) for the full lifecycle, Placement, and Linux resource limits, and [Rex integration](docs/rex.md) for `recado focus` and keybindings (`rex/recado.lua`).

## How it works

![How recado works](docs/assets/how-it-works.svg)

- **Shims deliver real turns.** `recado skill setup` installs a small Shim into each Harness (hooks, an extension, or a plugin). recado hands messages to the Harness's own API so nothing is typed into a terminal. An idle agent wakes up; a busy one receives the message when its turn ends (Pi receives it inside the running turn).
- **Mailboxes and Outboxes live on disk.** State is plain files under `${XDG_STATE_HOME:-~/.local/state}/recado`. There is no background daemon to keep alive.
- **Short-lived Relays or direct Peers across Machines.** By default, a Relay starts while a local session is live and pulls replies from each remote Machine's Outbox. Paired Peers skip the Relay and deliver straight to each other over mutual TLS 1.3 with pinned keys.
- **Stable addresses.** Every agent keeps its address (`recado://<machine>/<agent-id>`) across sessions, and remote replies use your installation's permanent id (`recado whoami --upstream`) so hostname changes never break routing.

Read the design decisions in [docs/adr](docs/adr) and the shared vocabulary in [GLOSSARY.md](GLOSSARY.md).

## Supported harnesses

| Harness | Receives | Sends | Delivery notes |
| --- | --- | --- | --- |
| Claude Code >= 2.1.224 | yes | yes | Woken while idle; otherwise delivered at turn end (interrupts tracked on >= 2.1.335). |
| Codex >= 0.150.0 | yes | yes | Woken while idle via `codex queue`; otherwise at `Stop`. Trust recado's hooks once in `/hooks`. |
| OpenCode >= 2.0.0 | yes | yes | Queued while busy via plugin. |
| Pi >= 1.2.0 | yes | yes | Queued after running tool calls via extension. |
| Antigravity (`agy`) | yes | yes | Woken while idle via `agentapi send-message`; otherwise at `Stop`. |

Any other script or program can send messages because `recado send` is an ordinary shell command.

## Documentation

- [Across machines](docs/machines.md): SSH, Docker, and Podman setup, Relay routing, Peer pairing, firewalls, and troubleshooting.
- [Subagents](docs/subagents.md): launching, waiting, checking, fetching, Placement, and Linux resource limits.
- [Rex integration](docs/rex.md): `recado focus`, `--rex-session`, and `rex/recado.lua` keybindings.
- [Scripting and JSON API](docs/scripting.md): `--json`, exit codes, `RECADO_ADDR`, `--file`, `deliver`, and `--watch --json` streaming schema.
- [GLOSSARY.md](GLOSSARY.md): canonical terms used across code and docs.
- [docs/adr](docs/adr): architecture decision records.

## Update and uninstall

```sh
recado update          # install latest release, then rerun recado skill setup
recado update --main   # build main from source (requires Go)
recado skill remove    # remove skill, Shims, and hooks
rm "$(command -v recado)"
```

Rerun `recado skill setup` after upgrading by hand so new hooks are installed and running Relays or peer listeners restart cleanly with the new binary. Delete `${XDG_STATE_HOME:-~/.local/state}/recado` (or `RECADO_STATE_DIR`) to clear all stored agents and messages.

## Development

```sh
git config core.hooksPath .githooks   # once per clone
scripts/check                         # gofmt, vet, staticcheck, shuffled tests
```

Pushing a `v*` tag builds and publishes a release with GoReleaser.

## License

[MIT](LICENSE)
