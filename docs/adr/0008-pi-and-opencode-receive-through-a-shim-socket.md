# Pi and OpenCode receive through an in-process shim socket

Pi's `--mode rpc` has no TUI, and OpenCode's HTTP API needs a server password.
So an extension (Pi) or plugin (OpenCode) inside the harness listens on a unix
socket and queues each message as a follow-up. One OpenCode socket serves all of
its sessions. A failed push leaves the message stored; there is no HTTP
fallback.

## Considered Options

- Pi RPC mode: it has no TUI.
- The OpenCode HTTP API: it needs a server password.
- Steer delivery.
