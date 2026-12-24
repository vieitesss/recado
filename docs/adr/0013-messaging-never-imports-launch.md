# Messaging never imports launch

The Launcher lives in the recado binary, but nothing that handles a message can
reach it. The binary has three parts: a shared core for identity, configuration
and the agent registry; messaging, which stores and delivers messages; and
launch, which does Placement and starts sessions. Launch may use the other two.
Neither of them may import launch; only the command line does, for
`recado subagent`.

Messages arrive from other machines, and a Launch runs commands on them. Keeping
the two apart means a bug in messaging is a messaging outage, never a Launch.
The same holds for any listener that accepts messages from a Peer: it stores and
acknowledges them, and has no route that launches, runs a command or reads the
registry.

## Considered Options

- **Two binaries in two repositories**: we did this, and dropped it. The
  boundary was free, but every change to an address or to `machines.toml` had to
  be made and released twice.
- **One binary with no internal boundary**: less to maintain, but any code that
  handles a message could come to start a session.
- **A Hub that both parts talk to**: it doesn't help a machine that is asleep,
  and it is a process to keep running, against [ADR 0001](0001-no-daemon.md).

## Consequences

- A test fails if any package outside launch and the command line depends on
  launch. It can't see messaging run `recado subagent` as a command, so review
  has to catch that.
- Launch facts, such as the stage, item and report path, stay in the Launcher's
  own records and never become registry fields.
- The core is not a separate package yet: `store` holds both the registry and
  the Mailboxes, and the Launcher still calls the `recado` command and parses
  `machines.toml` itself. Merging those is allowed, not required.
- A delivered message is still a turn, so an agent may decide to launch
  something because of one. This rule limits recado's code, not what agents
  choose to do.
