# A gone agent's registry entry is archived, never deleted

Every agent session leaves a registry entry, so a machine in daily use collects
thousands of them. Listing agents, resolving a name and starting a session read
every entry, and each took 160 to 210 ms with 5,688 of them. Almost all were
gone agents, which none of the three needs.

A session start moves the entries of gone agents from `agents/` to
`agents/gone/`. The entry is the same file and the mailbox is not touched, so a
gone agent keeps its address: a send to its id, or to a unique prefix or suffix
of it, still arrives (ADR 0009). `recado agents` reads the archive only with
`--all`. An agent that starts a session again becomes active again.

Archiving is housekeeping inside someone else's session start, so it never
waits for a lock, it gives up after a bounded number of entries, and a failure
in it does not fail the session start. Later starts take the rest.

## Considered Options

- **Delete entries after some age**: the smallest registry, but a message to a
  deleted agent becomes undeliverable (ADR 0010), and nothing tells how long an
  agent may wait before its session is resumed.
- **An index of live agents**: a second copy of what the entries say, to be
  kept right by every process that writes one, with no daemon to own it
  (ADR 0001).
- **A command that prunes**: nobody runs it until recado is already slow.
- **Archive while listing**: a read would write to the state directory.

## Consequences

- An older recado does not know `agents/gone/`. After a downgrade, or with two
  versions on one state directory, it answers "unknown agent" for an archived
  agent until that agent starts a session. Moving the files back to `agents/`
  repairs it.
- A registry with thousands of gone entries takes several session starts to
  shrink.
- `agents --all` and a match by id prefix or suffix look in both directories.
- On Linux an entry records its PID namespace. From another one, such as a second
  container on the same state directory, a process id says nothing, so the agent
  shows as gone but is archived only from inside its own namespace. The entry of a
  container that no longer exists therefore stays in `agents/`.
