# An inherited identity is not yours

A harness's shim exports `RECADO_HARNESS` and `RECADO_ADDR` to everything the
agent spawns, so a shell command that starts another harness hands the child the
parent's identity. The child's hooks then registered the parent's id under the
child's harness and drained the parent's mailbox, and commands the child ran
reported the parent's address.

Three rules keep an agent's identity with the harness that hosts its session:

1. A new session takes its name from `RECADO_ADDR` only when `RECADO_HARNESS` is
   unset: that is a launcher choosing the address. Beside `RECADO_HARNESS`, even
   naming the same harness, the pair was exported by a parent session, so the
   new one falls through to its own detection (Antigravity's
   `ANTIGRAVITY_CONVERSATION_ID`) or to the id its hook input carries. Without
   this, a nested `claude -p` registered under its parent's id. Shims that pick
   their own agent id (Pi, OpenCode) apply the same test before adopting
   `RECADO_ADDR`. The one same-name pair a hook honours is a shim's own: Pi and
   OpenCode run `recado hook` themselves and pass their session's id that way.
   The harnesses installed through their settings file (`claude`, `codex`,
   `agy`) run hooks in the environment they started with, so there the pair is
   always inherited. Commands inside a session are read as before, by rules 2
   and 3; `codex` and `agy` export no pair of their own to them.
2. `recado whoami` asks the harnesses that natively recognise the session
   first, leaving out the harness the environment names. When one of them
   reports the session, its id is the answer; otherwise `RECADO_ADDR` stands.
3. When more than one harness recognises the session, the innermost one wins:
   detection walks the process chain up from the calling process and prefers
   the nearest ancestor whose executable is one of that harness's, so a
   session's own harness beats an identity its parent exported to it. `Default`
   order stands when the chain names no harness, as for hooks and background
   jobs.

As a second line of defence, `deliver.Service.Hook` refuses any lifecycle event
naming an agent whose registry entry is live under a different harness. The
glossary gives an agent at most one live session at a time, so a second harness
handling its events is a takeover, not a second session. Refusing leaves the
owning entry and its mailbox untouched and fails the child's hook; for the
harnesses whose hooks fail open (`claude`, `agy`) the child's session carries on
without recado. Once the owning session is gone, the id is free again.

The residual cost: nesting harnesses in the direction their ids already allow
— starting `pi` from an `agy` shell — identifies that process as `agy` when
rule 3 cannot see the chain, because `ANTIGRAVITY_CONVERSATION_ID` is still
exported to it. Accepted, because a harness that natively sees the session is
stronger evidence than a variable any parent can leave behind, and trusting the
marker a child cannot verify is the bug this decision removes.
