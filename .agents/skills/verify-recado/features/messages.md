# Messages

An agent sends a message, asks a question or replies, and the other agent gets
it as a turn that names the sender and the message id.

## Sub-features

- `msg-send` delivers a message.
- `msg-ask` delivers a question with a reply hint.
- `msg-reply` returns an answer to the asker.
- `msg-file` attaches a file the recipient can open.
- `msg-error` rejects an unknown recipient or caller with exit 2.

## How to get to it (user POV)

- An agent runs `recado send`, `ask` or `reply` in its session.
- A script runs them with `RECADO_ADDR` set.

## Driving it with verify

Preconditions: baseline.

- **Ask.** `$v type alice 'run: recado ask bob "Is login done?"'`, then `$v wait bob 'reply with: recado reply'`. Bob shows `[recado] from alice · question (id …)` and the body.
- **Get the id.** `id=$($v run inbox --all --as bob --json | jq -r '.. | .short? // empty' | tail -1)`.
- **Reply.** `$v type bob "run: recado reply $id \"Yes, it passes.\""`, then `$v wait alice 'from bob · answer'`. Alice shows the answer.
- **State.** `$v run status "$id"` prints `<id> read`.
- **Attach from a script.** `echo 42 > "$RV/note.txt"`, `$v run --as alice send bob "see file" --file "$RV/note.txt"`, `$v wait bob 'attached: '`. The path shown opens to `42`.
- **Unknown recipient.** `$v run --as alice send nobody hi` exits 2 with `unknown agent: nobody`.
- **Unknown caller.** `$v run whoami` exits 2 with `cannot tell which agent this is`.
- **Proof.** `$v screen alice messages` and `$v screen bob messages`.

## Gotchas

- `inbox` without `--peek` or `--all` claims stored messages and changes what you are testing.
- The stub only runs `run:` when it starts the message, so a delivered recado
  message never executes anything.
