# Messaging never imports launch

If the launcher moves into the recado binary, it does not move into its
messaging code. The one binary holds three parts: a shared core for identity,
configuration and the agent registry (today's `addr`, `machine` with
`machines.toml` and its `[self] id`, and the registry half of `store`); a
messaging module (`envelope`, `deliver`, `relay`, `remote`, `harness` and the
Mailbox and Outbox half of `store`); and a launch module for Placement and
Launch (today's separate launcher, with its `placement`, `catalog`, `ssh`,
`rex` and `state` packages). Launch may import messaging and the core, so a
subagent gets its address and reports back through recado. Messaging never
imports launch. Messaging already runs commands on other machines, but only
fixed recado operations such as `recado deliver` and reading an Outbox; it has
no code that starts a session. A bug in a message, an envelope or the Relay is
therefore a messaging outage, never a Launch on a remote machine. Placement
stays deterministic and local on the launching side, chosen from its own list
of machines, and skips machines it cannot reach; nothing in messaging asks
where to launch.

## Considered Options

- **Keep two binaries in two repositories**: the boundary is free, but the
  launcher keeps parsing `machines.toml` on its own and asks `recado whoami`
  for its address, so identity and configuration drift between the two.
- **One package with no internal boundary**: simplest to write, but any code
  path that handles a message could reach the code that starts a session.
- **A Hub**: one always-on store for messages between machines. Ruled no-go:
  it does not help a machine that is asleep or offline, and it adds a process
  to keep running. [ADR 0001](0001-no-daemon.md) stands, and messages between
  machines keep going through the Relay over SSH, queued on the sender.

## Consequences

- The core must not import launch, or the rule leaks through it. Today's
  `store` holds both the registry and the Mailboxes, so building the core
  means splitting it.
- The rule could be checked by a test that runs `go list -deps` on each
  messaging package and fails if a launch package appears. This ADR does not
  add that check.
