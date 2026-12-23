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

A queued message lives only in the harness's memory. When a session start finds
its agent in another process, the messages still queued return to stored and are
handed over again, before the new process is registered, so a crash in between
is repaired by the next start. A message the dead session had already shown may
arrive twice; we accept that repeat rather than lose one.

## Considered Options

- Pi RPC mode: it has no TUI.
- The OpenCode HTTP API: it needs a server password.
- Follow-up delivery in Pi: the message would not land in the running turn.
- Steer delivery in OpenCode: it would splice into the running turn.
