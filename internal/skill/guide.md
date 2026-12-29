# recado

recado carries messages between agents, across harnesses and machines. You
send a message; recado stores it and delivers it to the recipient as its next
turn, or, to a busy Pi, inside the running turn. To launch and manage
Subagents, run `recado skill subagents`.

## Commands

```sh
recado send TO "text" [--kind K] [--meta k=v ...] [--file PATH ...]  # tell an agent something
recado ask TO "question" [--meta k=v ...] [--file PATH ...]          # ask a question
recado reply ID "text" [--file PATH ...]                            # answer message ID
```

Examples, one per command:

```sh
recado send manager-4123 "Login stage is built; tests pass."
recado ask manager-4123 "Reuse the session helper or add a new one?"
recado reply 7k2q "Reuse the session helper."
```

- `TO` is an agent id, or the name `recado agents` shows for it, such as
  `sb` or `sb-f4`. A bare id or name is on this machine. Addresses look like
  `recado://<machine>/<agent-id>`.
- `recado agents` lists the agents whose session is live; `--all` adds the
  gone ones and `--state busy|asking|idle` keeps the live agents in that state.
- `recado agents --machine NAME` lists the agents on a configured machine;
  their addresses work in `TO`.
- `text` may be `-` to read the body from stdin.
- `--file PATH` (repeatable) attaches files to `send`, `ask` and `reply`. The
  recipient sees an `attached: <path>` line per file, in order, and can open
  it. Up to 5 MB total per message. Paths written in the text are not picked
  up; only `--file` attaches a file. Attaching files to an Upstream address,
  including replying with `--file` to a message from there, carries the file
  contents inside the envelope through the Relay.
- `recado whoami --upstream` prints the address an agent on another machine
  replies to. Give that address to an agent you start there; never build one
  from the hostname.
- `--kind` names the message type; the default is `message`. Use the kind
  the agent or script that started you gives you.
- Kind `undeliverable` is a relay notice that a message to an unregistered or
  ambiguous address was dropped; its body names the recipient address, message
  id and reason.
- Every incoming message names its sender and its id, as `(id 7k2q)`. Use
  that id in `recado reply`.
- A message handed over more than an hour after it was sent says when on
  its first line, as `sent 3 days ago`.

## Rules

- Run `recado whoami` once at the start of your session, before you
  start any agent that will message you. In Antigravity (`agy`), a `recado`
  command is what tells recado where to deliver your messages; until you run
  one, a message sent while you are idle waits unseen.
- In Codex, hooks installed by `recado skill setup` do not run until the user
  trusts them once on startup or in `/hooks`. Until trusted, Codex skips them
  and the session cannot receive messages. When recado adds hooks (this version
  adds `SessionEnd`, `PermissionRequest` and `PostToolUse`), rerun
  `recado skill setup` and trust each new hook once.
- Send and forget. Exit 0 means recado owns the message's delivery: carry on
  with your work. Do not poll, wait for, or check delivery. The message is
  stored, or held because the other machine is off: recado sends it by itself,
  so do nothing and do not send it again (`recado outbox` lists held messages).
- A `gone` note means nobody is reading yet; do not keep sending to it.
- `ask` does not block. End your turn; the answer arrives as your next turn,
  or, on a busy Pi, inside the running turn. A warning with exit code 0 means
  the message was delivered, so do not resend, but the answer may not arrive
  by itself.
- Answer a recado message only with `recado reply ID "..."`, never with your
  harness's own messaging tool.
- Every reply names the message it answers, by id.
- The agent or script that started you may hand you exact `recado` lines to
  run. Run them verbatim.

## Exit codes

- `0`: stored or held.
- `1`: recado failed. Report the failure; do not work around it.
- `2`: usage error or unknown address. Fix the command or the address; do
  not retry it unchanged.
