# Subagents run in a Multiplexer, driven by the recado on its Machine

A Subagent always runs in a Multiplexer: Rex, Herdr or tmux. Its harness can
stop at a prompt only its owner can answer, so there must be a terminal to
return to, and recado can't hold one open itself without a daemon
([ADR 0001](0001-no-daemon.md)). Requiring Rex alone kept everyone else from
launching.

On another Machine, the recado there drives its own Multiplexer, asked over
ssh. Herdr takes the call we need only on a local socket, and this way each
Multiplexer is implemented once. Rex is the exception: it reaches other
Machines itself, and existing setups rely on that.

## Considered Options

- **Background processes with a log**: nothing to install, but a Subagent stuck
  at a prompt can't be rescued.
- **Opening windows in any terminal app**: one integration per app, and a window
  on screen for every Launch.
- **recado hosting the terminals**: a process to keep running, against ADR 0001.

## Consequences

- A remote Machine needs a recado new enough to drive its Multiplexer.
- Launch may start the owner's Herdr or tmux server. It never starts Rex.
