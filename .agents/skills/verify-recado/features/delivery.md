# Delivery by session state

A message wakes an idle agent, reaches a busy Pi inside its running turn, and
waits for a gone agent's next session.

## Sub-features

- `del-idle` starts a turn.
- `del-busy` joins the running turn after its tool call ends.
- `del-gone` is stored with a note, then delivered when the agent returns.
- `del-list` shows live, gone and busy agents in `recado agents`.

## How to get to it (user POV)

- Send to an agent in each state.
- Run `recado agents`, with `--all` or `--state`.

## Driving it with verify

Preconditions: baseline.

- **Idle.** `$v run --as alice send bob "idle-msg"`, then `$v wait bob 'stub-saw: [recado] from alice'`. Bob answered without being typed to.
- **Busy.** `$v type bob 'run: sleep 6; echo slept'`, `sleep 1.5`, then `$v run agents --state busy` lists bob. `id=$($v run --as alice send bob "busy-msg")`, `$v wait bob "stub-saw: [recado] from alice · message (id $id)"`. The screen shows `slept` before the message, and `$v run status "$id"` prints `read`.
- **Gone.** `$v stop bob`, then `$v run agents --all` shows bob `gone`. `$v run --as alice send bob "gone-msg"` exits 0 with `bob is gone; the message waits for a new session`, and `$v run inbox --peek --as bob` lists it.
- **Return.** `$v agent bob`, then `$v wait bob 'gone-msg'`.
- **Proof.** `$v screen bob delivery` after each state; `model.jsonl` has every body.

## Gotchas

- Known failure, seen at a3c68ad: after **Busy**, `status` prints `queued`, not
  `read`, although Pi has answered the message. It becomes `read` at bob's next
  turn. If bob stops before that, **Return** delivers `busy-msg` a second time.
  Report this step as failing until recado changes; do not drop it.
- Only Pi takes a message mid-turn. Other harnesses hold it until the turn ends, which this run cannot show.
- `stop` kills Pi without a clean shutdown, like a closed terminal.
- Pi shows a queued message on screen before it enters the turn. Wait for the `stub-saw:` line with its id, not for the body.
- A returning Pi has a new screen, so earlier messages are not on it.
