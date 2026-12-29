# Pi and OpenCode receive through an in-process shim socket

Pi's `--mode rpc` has no TUI, and OpenCode's HTTP API needs a server password.
So an extension (Pi) or plugin (OpenCode) inside the harness listens on a unix
socket. One OpenCode socket serves all of its sessions. A failed push leaves the
message stored; there is no HTTP fallback.

Pi's extension sends each message as `steer`: an idle Pi starts a new turn with
it, and a busy Pi gets it inside the running turn, once the tool calls under way
finish and before the next model call. A follow-up would wait for the run to
end; steer was chosen so that messages land in the running turn, the exception
to [0002](0002-messages-arrive-as-turns.md). OpenCode's plugin queues each
message instead: a busy session gets it after its turn ends.

A queued message lives only in the harness's memory. When a hook shows that its
agent goes on in another process, the messages still queued return to stored and
are handed over again, before the new process is registered, so a crash in
between is repaired by the next start. A message the dead session had already
shown may arrive twice; we accept that repeat rather than lose one.

A session start always registers its process. A turn hook does so only when the
registered process is known to be gone, which covers a session whose start failed.
If that process still runs, the hook comes from a session that was replaced: it
changes nothing and gets no messages. An entry of another PID namespace can't be
judged ([0011](0011-gone-agents-are-archived-not-deleted.md)), so a turn hook
leaves its process alone too.

Pi replaces the session runtime in the same process for `/new`, `/resume` and
`/fork`, discarding Pi's own queues while the PID stays. The extension passes
the session-start reason, and for those three reasons the start returns queued
messages to stored before the new session registers and drains them, so they
reach the new session once. `/reload` and compaction keep the same runtime and
its queues, and their hooks do not return queued messages to stored, so nothing
is delivered twice.

Taking messages for a harness only claims them. Once they have been handed over,
the claim is settled, and the start of a turn marks the settled ones read for
harnesses that do not report reads themselves. A claim that was never settled
returns to stored. Pi's extension reports a message read through `message-read`
once an assistant message in the same session ends with a `stopReason` other
than `aborted` or `error` after Pi took it. Neither a turn start nor the end of
a run marks queued messages read, and an `aborted` or `error` answer leaves a
message Pi took pending for a retry or a later turn in the same session. One
still waiting inside Pi, or cut short by an abort or error with no later answer
in the same session, stays queued and the next session receives it again.

Escape moves the messages waiting inside Pi to the editor, where the owner may
clear them. At the end of a turn that started after Pi was given a message, the
extension hands it over again to the same session if no user message has held
its first line, Pi has nothing waiting, and the editor doesn't hold that line.
If the owner submits the restored text, Pi takes it as the user message and the
following answer reports it read, so it is not sent again. Pi outside its TUI,
or one that lacks these calls, leaves a cleared message to the next session, as
does `/reload`, after which the extension no longer remembers it. Older Pi shims
that send no `message-read` keep the turn-start behavior until `recado skill
setup` installs the current shim.

## Considered Options

- Pi RPC mode: it has no TUI.
- The OpenCode HTTP API: it needs a server password.
- Follow-up delivery in Pi: the message would not land in the running turn.
- Steer delivery in OpenCode: it would splice into the running turn.
- Treating a message as handed over when it is taken: if the harness refuses it,
  or the session dies first, the next turn would mark it read unseen.
