# Delivery by session state

A message wakes an idle agent, reaches a busy Pi inside its running turn, and
waits for a gone agent's next session.

## Sub-features

- `del-idle` starts a turn.
- `del-busy` joins the running turn after its tool call ends.
- `del-cutoff` reaches the next session after a `/quit` or a `/new` cuts off its session.
- `del-gone` is stored with a note, then delivered when the agent returns.
- `del-list` shows live, gone and busy agents in `recado agents`.

## How to get to it (user POV)

- Send to an agent in each state.
- Run `recado agents`, with `--all` or `--state`.

## Driving it with verify

Preconditions: baseline.

- **Idle.** `$v run --as alice send bob "idle-msg"`, then `$v wait bob 'stub-saw: [recado] from alice'`. Bob answered without being typed to.
- **Busy.** `$v type bob 'run: sleep 6; echo slept'`, `sleep 1.5`, then `$v run agents --state busy` lists bob. `id=$($v run --as alice send bob "busy-msg")`, `$v wait bob "stub-saw: [recado] from alice · message (id $id)"`. The screen shows `slept` before the message, and `$v run status "$id"` prints `read`.
- **Cut off.** `$v type bob 'run: sleep 6; echo slept'`, `sleep 1.5`, then `id=$($v run --as alice send bob "cut-msg")` and `$v wait bob "Steering: [recado] from alice · message (id $id)"`. Type `$v type bob '/quit'`; wait until the window closes: `until ! tmux -L "$(basename "$RV")" has-session -t '=bob:' 2>/dev/null; do sleep 0.2; done`. `$v agent bob` starts the next session, `$v wait bob "stub-saw: [recado] from alice · message (id $id)"` shows `cut-msg`, and `$v run status "$id"` prints `read`.
- **Cut off by `/new`.** With bob live again, `$v type bob 'run: sleep 6; echo slept'`, `sleep 1.5`, then `id=$($v run --as alice send bob "new-cut-msg")` and `$v wait bob "Steering: [recado] from alice · message (id $id)"`. Type `$v type bob '/new'`; `$v wait bob 'New session started'`, then `$v wait bob "stub-saw: [recado] from alice · message (id $id)"`. The screen shows `new-cut-msg` below `New session started`, and `$v run status "$id"` prints `read`.
- **Gone.** `$v stop bob`, then `$v run agents --all` shows bob `gone`. `$v run --as alice send bob "gone-msg"` exits 0 with `note: recado://local/bob is gone; the message waits for a new session`, and `$v run inbox --peek --as bob` lists it.
- **Return.** `$v agent bob`, then `$v wait bob 'gone-msg'`.
- **Proof.** `$v screen bob delivery` after each state; `model.jsonl` has every body.

## Gotchas

- Only Pi takes a message mid-turn. Other harnesses hold it until the turn ends, which this run cannot show.
- `stop` kills Pi without a clean shutdown, like a closed terminal.
- Pi shows a queued message on screen before it enters the turn. Wait for the `stub-saw:` line with its id, not for the body.
- A returning Pi has a new screen, so earlier messages are not on it.
