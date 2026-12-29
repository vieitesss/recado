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
- **Send and forget.** `recado send` returning 0 means recado owns the
  message's delivery: it is stored, or held until the other machine is on.
  `recado outbox` lists held messages. The sender never polls, waits or sends
  it again.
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
machine and on every configured one, grouped by machine. A machine's heading
says how many messages are held for it here. Subagents are nested
under the agent that launched them, marked `@machine` when they run on another
one. A machine that can't be reached says so and keeps its last known agents,
dimmed. Arrows or `j`/`k` move, `Enter` jumps to the selected agent in the Rex
app (in the detail view, the agent shown), `d` opens the selected agent's
detail, `y` copies the selected agent's address (the agent shown in detail)
and `Y` copies its upstream address (only for this machine's agents), `r`
refreshes, `esc` goes back to the list (and quits from it), and `q` quits.
It changes nothing except what the Rex app shows and the clipboard.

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

### Keys for the TUI and the agents

`rex/recado.lua` adds two actions to Rex: **Recado: Open TUI** (`recado_tui`)
opens `recado tui` in a floating window that closes when you quit it, and
**Recado: Go to Agent** (`recado_agents`) lists the live agents of every
machine that run in Rex, those waiting on you first, and shows the one you
choose. Copy the file next to your `init.lua`:

```sh
curl -fsSL --create-dirs -o ~/.config/rex/recado.lua \
  https://raw.githubusercontent.com/vieitesss/recado/main/rex/recado.lua
```

**Recado: Go to Agent** needs an app that can show Rex's prompts: the Rex app
can, `brex` can't yet. **Recado: Open TUI** works in both.

The plugin binds no key. Add these lines to `init.lua`, with the keys you like,
then run `rex config reload`:

```lua
local recado = require("recado")
rex.bind("ctrl+alt+r", "recado_tui")
rex.bind("ctrl+alt+g", "recado_agents")
```

If it says `recado not found`, tell it where recado is, as
`command -v recado` prints it:

```lua
recado.bin = "/path/to/recado"
```

The list reads each machine once when it opens and leaves out one that fails
or takes over 3 seconds, saying so. To show an agent of another machine, Rex
needs a host with the machine's name (`rex hosts add`) and your app connected
to it. Showing an agent also needs Remote Control turned on in the Rex app, as
`recado focus` does.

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

`recado machine ls` shows how messages reach each machine. `direct` is a Peer:
`machine add` pinned a key on each side, and each machine sends straight to the
other. `command` is any other machine, reached by running a command there. For a
Peer, `LAST SENT` and `LAST RECEIVED` say how long ago a message last got
through each way, counting one the other side refused; `-` means never, and
`--json` gives the times as `last_sent` and `last_received`. It reads only files
on this machine.

`recado machine unpin NAME` makes two Peers reach each other as before they were
pinned, and `machine add` pins them again. It takes a name or a permanent id.
Run it on the side that has the command prefix and it unpins both. Run it on the
other side and it unpins that one and prints the command to run on the first;
until you do, what that one sends stays held. Messages already held go the old
way, oldest first. If it fails or is interrupted, run it again.

The side without a command prefix keeps the name it knew the other machine by,
so that replies and addresses agents already hold still work. `machine ls` shows
it as `upstream`, reached through the `outbox`; `machine rm` removes it.

### Pairing two machines

Pairing makes two machines Peers. Messages go straight between them, both ways,
and wait in the sender's Outbox when the other machine is off. Without pairing,
everything works as before over the command prefix.

Both machines need the same recado and a private network where each can reach
the other's port, such as Tailscale. Set `listen` under `[self]` in
`machines.toml` on both machines to a real IP address on that network. recado
rejects wildcard addresses such as `0.0.0.0` and `::`, and it rejects
hostnames. The default port is `17236`.

If a host firewall blocks port `17236`, open it for incoming TCP on both
machines. With `ufw` on Tailscale, run:

```sh
sudo ufw allow in on tailscale0 to any port 17236 proto tcp
```

If your Tailscale policy does not allow all traffic, allow port `17236` in both
directions in your access rules too. One grant covers every machine because
`src` and `dst` are lists:

```jsonc
{
    "src": ["you@example.com", "tag:server"],
    "dst": ["you@example.com", "tag:server"],
    "ip":  ["tcp:17236"],
}
```

Your account covers your untagged devices. Put each tagged device's tag in both
`src` and `dst`.

To pair `laptop` and `rpi`:

1. On both machines, add `listen` under `[self]` in `machines.toml`. Add
   `:PORT` after the IP address to use a port other than `17236`.

   On `laptop`:

   ```toml
   [self]
   listen = "192.0.2.10"
   ```

   On `rpi`:

   ```toml
   [self]
   listen = "192.0.2.20"
   ```

2. On `laptop`, run `recado machine add rpi ssh rpi` in a terminal. Pass
   `--as NAME` to choose the name `rpi` uses for `laptop`. Without `--as`,
   recado uses `laptop`'s short hostname. If `rpi` is already added, run the
   same command again to pair it.
3. Run `recado machine identify` on each machine and compare what it says with
   the two printed lines, then answer `y` to pin both sides.
4. Run `recado machine ls` on both machines and check that `ROUTE` says
   `direct`. Send a message each way between live agents, then run
   `recado machine ls` again to confirm `LAST SENT` and `LAST RECEIVED` update.

A machine opens its listen port only while at least one local agent session is
live. After the last local agent ends, the peer listener keeps trying to send
held messages for up to 24 hours. After 24 hours, it stops until the next local
session starts or you run `recado send`.

When messages don't arrive, first run `recado machine check rpi`. It tests both
directions and prints a line for each, with what to do about each one that
fails:

```
local -> rpi (192.0.2.20:17236): ok
rpi -> local (192.0.2.10:17236): no answer in time
  something drops the connection: allow incoming TCP port 17236 on this machine, in its firewall and in Tailscale's access rules
```

It connects with the pinned keys, sends no message and changes nothing. The way
from `rpi` is tested over the command prefix; on a machine without one, it
prints the command to run on the other. It exits `0` when every direction tested
works, `1` otherwise, and `--json` prints the same facts.

If both directions work and a message is still held, `recado outbox` shows its
`LAST ERROR`, and `peer-listener/listener.log` in the state directory records
bind errors, connection failures and refused messages. To go back to the command
prefix and Relay, run `recado machine unpin rpi`.

Both sides must pin each other's key fingerprint before any connection succeeds
over mutual TLS 1.3. recado refuses a wrong or unknown key and never falls back
to the command prefix or Relay.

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
- `recado agents --watch --json` streams the live agent tree as JSON Lines, one
  whole snapshot per line: at the start, after every change, and at least every
  60 s. It reads local agents every 2 s and remote Machines every 60 s; lines
  `remote 10` or `remote 60` on stdin change the remote interval (`remote 10`
  also reads a machine at once when its last read is older). An unusable line
  is ignored with a warning on stderr. `--watch` needs `--json` and cannot be
  combined with `--all`, `--state`, `--machine` or `--rex-session`. It exits 0
  on SIGINT, SIGTERM, or when stdout closes. Each snapshot has these fields:

  | Field | Meaning |
  | --- | --- |
  | `v` | format version, 1. A reader refuses one it doesn't know and ignores fields it doesn't know |
  | `waiting`, `asking` | how many agents, on all Machines, are Waiting, and how many of those are asking |
  | `machines` | `local` first, then the configured ones, in display order |
  | `status` | `ok`, `connecting` (never read yet) or `unreachable` (the last read failed). Agents under either are the last known ones, plus any `unknown` ones, so `agents` can be non-empty even with no `as_of` |
  | `error` | why, when unreachable |
  | `as_of` | time of the last good read; missing when there was none |
  | `agents` | rows in display order, already nested: a row's parent is the nearest row above it with a smaller `depth` |

  Per agent; anything unknown is left out:

  | Field | Meaning |
  | --- | --- |
  | `id`, `address`, `name` | as in `recado agents --json`. `address` is unique in a snapshot |
  | `upstream` | this Machine's agents with an installation id: their upstream address, `recado+upstream://<installation id>/<agent id>`. Left out for agents of other Machines and until this installation has an id; reading the stream does not create it |
  | `depth` | 0 at the top, +1 per level |
  | `state` | `busy`, `asking`, `idle`, `gone` (its session ended, its launch is still open) or `unknown` (launched on a Machine that has never answered). A reader shows any other as it is. `gone` and `unknown` have no `since`, are never `waiting`, aren't live, and come after their live siblings |
  | `waiting` | true when it waits on its owner |
  | `subagent` | true for a Subagent at the top because its creator isn't listed |
  | `machine` | the agent's own Machine, when it isn't the one it is listed under |
  | `dir` | its directory, with this Machine's home as `~`. Absolute for an agent on another Machine |
  | `harness` | `claude`, `pi`, `opencode`, `agy`, `codex` |
  | `model` | the model's id |
  | `since` | when it entered its state |

  An `unknown` agent has only `id`, `address`, `depth`, `state` and `dir`, plus
  `subagent` or `machine` where they apply and `upstream` for this Machine's
  agents when the installation id exists.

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
says how to stop it. It replaces a running peer listener the same way, after
any request it is storing. Run it yourself after installing by hand.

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
