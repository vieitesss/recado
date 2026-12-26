# Codex is pushed to only while idle

Codex CLI (`codex`) added `codex queue --thread <session-uuid> --message <text>`
in 0.149.0. Recado requires 0.150.0 or newer for the `Interrupt` hook and is
proven on 0.160.1. When the session is idle, `codex queue` starts a new turn.
When a turn is running, it parks the message until that turn ends. `codex queue`
rejects short ids, so `SessionStart` records the full session UUID as the
agent's endpoint.

## Idle-only push and Stop hand-over

Queueing to a thread on disk with no live client still exits 0 and prints a
queued confirmation, so command success does not prove delivery. To preserve
[ADR 0002](0002-messages-arrive-as-turns.md) and avoid reporting a parked
message as delivered, recado reports `QueuesWhileBusy() == false`. Delivery
pushes only when the agent's PID is live and its hooks report it idle.

That PID is the shared `codex app-server`, not the session: since 0.150 the TUI
is a client of one app-server per `$CODEX_HOME`, and the app-server spawns the
hooks. Every session therefore records the same parent PID, so `Live()` answers
"the shared app-server runs" for all of them, and `SingleSession() == false`:
a new id supersedes nothing and retires nothing. The price is that recado has no
per-session liveness signal a hook can reach. A session that was closed or
superseded by `/new` stays listed live, and a push to it makes the app-server
resume the thread and run an invisible turn. Nothing is lost; the turn is real.

Messages that arrive mid-turn stay `stored` until the `Stop` hook runs
`recado hook codex turn-end --hold`. That hook claims them and returns
`{"decision":"block","reason":"..."}` to start the next turn with the waiting
messages. Continuation turns started by `Stop` do not fire `UserPromptSubmit`,
so the registry can briefly report idle during a continuation turn. If a push
runs then, `codex queue` parks the message until the continuation ends rather
than injecting it mid-turn.

## Agent id from the UUID tail

Codex session ids are UUIDv7 values, whose first 48 bits encode a millisecond
timestamp. Sessions started in the same minute share their first 8 hex
characters. For example, `01a2231d-2d78-7922-9df2-27c155547f35` and
`01a2231d-b7a5-75c2-bc9e-e34da12e2b17` both begin with `01a2231d`. Taking the
prefix would make live agents collide on one address and mailbox.

Recado derives the agent id from the last 8 lowercase hex characters of the
UUID with dashes removed, giving `55547f35` and `a12e2b17`. The hooks and the
commands a session runs apply the same rule: a hook reads `session_id` from
stdin, and a command reads `CODEX_THREAD_ID` or `CODEX_SESSION_ID`.

## Interrupt keeps the session busy

When a user interrupts an active turn with `Esc`, Codex fires `Interrupt` and
never runs `Stop`. Without an `Interrupt` hook, nothing records that the turn
was aborted, so `recado hook codex interrupt` rewrites the hook plan to
`turn-end` with `TurnEnd = TurnEndBusy` and prints nothing: the session stays `busy`
until the next `Stop`, with no push attempted.

An interrupted turn is not an ended turn: Codex keeps the thread looking busy
to its client and parks a queued message until the human types again, so
recording it `idle` would report a hand-over that waits for a human. The hook
records `busy` instead, without draining the mailbox or marking anything read:
the aborted turn delivered nothing. The next `Stop` (`turn-end --hold`) is what
hands the backlog over, the one channel proven end to end.

## Hook trust stays with the user

`recado skill setup` merges recado's four hook entries into
`$CODEX_HOME/hooks.json`, or `~/.codex/hooks.json` by default, and does not
write `[hooks.state]` trust hashes into `~/.codex/config.toml`. Codex records
trust per hook definition by hash and skips untrusted hooks until the user
approves them once on startup or in `/hooks`. Writing trust hashes during setup
would bypass Codex's own review gate, so recado leaves trust to the user and
keeps its hook command strings stable so approval happens once. That trust is
stored per hash in Codex's config, which recado cannot read back to tell a
trusted install from an untrusted one, so `recado skill status` names the
`/hooks` review on every Codex line, install hint or not.
