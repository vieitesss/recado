# Pi and OpenCode receive through an in-process shim socket

Pi's `--mode rpc` has no TUI, and OpenCode's HTTP API needs a server password.
So an extension (Pi) or plugin (OpenCode) inside the harness listens on a unix
socket and queues each message as a follow-up. One OpenCode socket serves all of
its sessions. A failed push leaves the message stored; there is no HTTP
fallback.

A queued message lives only in the harness's memory. When a session start finds
its agent in another process, the messages still queued return to stored and are
handed over again, before the new process is registered, so a crash in between
is repaired by the next start. A message the dead session had already shown may
arrive twice; we accept that repeat rather than lose one.

## Considered Options

- Pi RPC mode: it has no TUI.
- The OpenCode HTTP API: it needs a server password.
- Steer delivery.
