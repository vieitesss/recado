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

   `RECADO_HARNESS` can't show every nesting, because Codex doesn't export it: a
   session started from a launched Codex's command inherits `RECADO_ADDR` alone.
   Codex does export `CODEX_THREAD_ID` and `CODEX_SESSION_ID` to its commands, and
   its hooks get only the environment Codex started with. So in a hook of `claude`,
   `codex` or `agy`, either variable means that the session was started from a Codex
   command, and `RECADO_ADDR` is ignored. A `codex` hook then takes the id from its
   input, since the variable names the parent, and fails without one. The launcher
   unsets both variables for the agents it starts.
2. Without `RECADO_HARNESS`, `recado whoami` answers `RECADO_ADDR`, then what a
   harness natively recognises. The exception is a `CODEX_THREAD_ID` whose agent has
   a registry entry: it wins over `RECADO_ADDR`, since Codex sets it for each session
   and the address may be that of an outer one. With `RECADO_HARNESS`, `RECADO_ADDR`
   competes under rule 3 with the harnesses that natively recognise the session. When
   `RECADO_HARNESS` names `codex` or `agy` and that harness recognises the session, its
   own signal takes the place of `RECADO_ADDR`, as it does in their hooks.
3. When more than one harness recognises the session, the innermost one wins:
   detection walks the process chain up from the calling process and prefers
   the nearest ancestor whose executable is one of that harness's, so a
   session's own harness beats an identity its parent exported to it. When
   `RECADO_ADDR` is the only evidence for the harness `RECADO_HARNESS` names, that
   harness wins only if every harness that recognises the session is also in the
   chain, further out. Otherwise the nearer process may be one whose name isn't
   recognised, such as a Codex running as `node`. When the chain settles nothing,
   the harnesses that recognise the session come first, in `Default` order.

As a second line of defence, `deliver.Service.Hook` refuses any lifecycle event
naming an agent whose registry entry is live under a different harness. The
glossary gives an agent at most one live session at a time, so a second harness
handling its events is a takeover, not a second session. Refusing leaves the
owning entry and its mailbox untouched and fails the child's hook; for the
harnesses whose hooks fail open (`claude`, `codex`, `agy`) the child's session carries on
without recado. Once the owning session is gone, the id is free again.

The residual cost: nesting harnesses in the direction their ids already allow
— starting `pi` from an `agy` shell — identifies that process as `agy` when
rule 3 cannot see the chain, because `ANTIGRAVITY_CONVERSATION_ID` is still
exported to it. Accepted, because a harness that natively sees the session is
stronger evidence than a variable any parent can leave behind, and trusting the
marker a child cannot verify is the bug this decision removes.

Two more costs come with the Codex rule. `RECADO_ADDR=x codex`, run on purpose from
inside a Codex session, doesn't get `x` unless both variables are unset first. And a
Codex nested in a launched Codex is told apart from it only once its hooks have
registered it: until then, `whoami` inside it answers the launched one's address,
because the commands of both see the same `RECADO_ADDR`.
