# Machines

An agent messages one on another machine, and the relay brings the reply back
without anyone polling.

## Sub-features

- `mach-add` registers a machine; `mach-ls` and `mach-rm` list and remove it.
- `mach-agents` lists the agents there.
- `mach-send` delivers there from a local agent.
- `mach-return` relays the reply.
- `mach-error` rejects an unknown machine.

## How to get to it (user POV)

- Run `recado machine add|ls|rm`.
- Run `recado agents --machine NAME`.
- Address `NAME/AGENT` in `send` or `ask`; the remote agent uses `reply`.

## Driving it with verify

Preconditions: baseline; bob is not needed.

- **Add.** `$v machine`, then `$v run machine ls` shows `far  ssh  far`.
- **Remote agent.** `$v agent worker remote`, then `$v run agents --machine far` lists worker.
- **Ask.** `$v type alice 'run: recado ask far/worker "Deployed?"'`, then `$v wait worker 'reply with: recado reply'`.
- **Reply.** `rid=$($v run --on remote inbox --all --as worker --json | jq -r '.. | .short? // empty' | tail -1)`, `$v type worker "run: recado reply $rid \"Deployed ok\""`, `$v wait alice 'from far/worker · answer'`.
- **Unknown machine.** `$v run --as alice send nowhere/x hi` exits 2.
- **Remove.** `$v run machine rm far`, then `$v run machine ls` prints nothing.
- **Proof.** `$v screen alice machines`, `$v screen worker machines`.

## Gotchas

- `far` is not ssh: no keys, host checks, latency or dropped connections. Changes there need a real ssh machine, with the user's agreement.
- The sender shows as `<installation id>/alice` on the remote side. That is its Upstream address, not a bug.
- A relay problem is in `$RV/local/.local/state/recado/relay/far.log`; an empty file is normal.
