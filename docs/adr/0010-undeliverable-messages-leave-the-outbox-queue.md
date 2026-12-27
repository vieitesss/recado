# An undeliverable message leaves the queue and its sender is told

The relay delivers an Outbox in order and never advances past a message it
failed to deliver. One message to an address that is not registered on this
machine therefore blocked every message behind it, for good, and nobody could
see why. After a grace period of 2 minutes, counted from the first failure and
kept across relay restarts, the relay treats a message whose recipient still
cannot be resolved as undeliverable. It appends the envelope and the reason to
`relay/<machine>.undeliverable`, delivers a message of kind `undeliverable` to
the original sender through the normal send path, and advances the Outbox
cursor. The notice names the recipient address, the message id and the reason,
so the sender knows to stop writing to that address.

Three recipients qualify: an address that isn't registered, an ambiguous one
(ADR 0009), and one whose registry entry is damaged. A recipient that can be
resolved again within the grace period, for example because its session start
replaced the damaged entry, is delivered to normally. The notice says that an
entry is damaged but not which file, since that is this machine's business. A
gone agent keeps its address and mailbox, so delivery to it succeeds and its
messages wait; that does not change. Any other delivery error, such as an
unreachable machine, still blocks the cursor and retries.

The sender learns of the failure from the notice, not from `recado send`. A
send to an Upstream only appends to the local Outbox (ADR 0004: the remote side
never connects back), so it cannot know whether the recipient exists. A send to
a remote machine from the side that configured it already fails at once.

A Peer answers each message itself ([ADR 0015](0015-peers-deliver-directly.md)),
so its refusal is final at once, with no grace period. The sender gets the same
notice, unless `recado send` is still waiting, which then fails with the reason.

## Considered Options

- **Detect only**: keep blocking, and report the blocked message in a status
  command. Nothing recovers without a human, and a sender still learns nothing.
- **Check the recipient at send time**: needs the remote side to ask the
  upstream machine, which ADR 0004 rules out.
- **Per-recipient cursors**: skip only the blocked recipient. It adds a cursor
  per recipient to a design that has one, and it still leaves the message
  retrying forever.
- **Park on the first failure**: no grace period. It would drop a message that
  races ahead of its recipient's registration.
- **A file only, no notice**: nothing tells the sender, so it writes again.

## Consequences

- The grace period is a window in which the Outbox is still blocked. It is
  short, and the blocked state is logged with the message id and its age.
- A notice is never itself undeliverable: when its own recipient cannot be
  resolved or its machine is unreachable, it is dropped without a record of its
  own, so two dead addresses cannot bounce between machines. The message it was
  about stays in the file.
- For an unknown, ambiguous or damaged recipient, this replaces the retry-forever rule
  that `TestRelayRetriesUndeliverableMessageWithoutAdvancing` pins; that test
  keeps its meaning for every other error.
- A relay can read a message again: its cursor is behind after a crash, or
  starts from 0 when the remote Outbox was recreated (ADR 0004) or the machine
  was removed and added again. A message already in a local mailbox or in
  `relay/<machine>.undeliverable` is skipped before its recipient is resolved,
  so it is not delivered, recorded or announced twice, does not go to another
  agent that now has the same name, and gets no second grace period. The relay
  learns which messages those are from the files that already exist.
- An Outbox line that can't be read never blocks the queue either: it is skipped
  where the Outbox is read, with a warning that names its line. No message can be
  told from it, so it gets no notice.
