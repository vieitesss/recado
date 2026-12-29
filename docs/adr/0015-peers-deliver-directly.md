# Peers deliver to each other directly

Two machines that have exchanged keys are Peers, and each sends messages
straight to the other: `POST /v1/messages` over TLS 1.3, one envelope per
request. The receiver stores the message in the Mailbox and then acknowledges
it. Neither machine is in charge, and nothing sits between them. A machine that
isn't a Peer keeps the routes of [ADR 0004](0004-return-routes.md), a command
prefix out and a Relay back, because a container or a machine behind NAT often
can't be reached any other way.

Pulling replies over SSH only lets a remote agent answer the machine that
reached it, and it needs an SSH connection kept open and a saved position in
the other machine's Outbox. Most delivery bugs came from that pipeline. Between
Peers either side can write first, and an acknowledgement replaces the position.

**Trust.** Each machine has one self-signed key, and each side pins the other's
fingerprint next to its permanent id ([ADR 0012](0012-upstream-addresses-use-the-installation-id.md)).
Every connection is mutual TLS, so no request is anonymous. The network only
limits who can reach the port. A message whose `from` names another machine
than the one that authenticated is refused. The listener never trusts a key on
first sight, since nobody is there to answer a prompt: `recado machine add` pins
both sides over the command prefix, after the owner confirms.

**What a Peer can do.** Deliver a message to any agent here, and nothing else:
no launch, no command, no registry read
([ADR 0013](0013-messaging-never-imports-launch.md)). A message still becomes a
turn, so a Peer can steer an agent that runs tools. We accept that because
Peers are the owner's own machines.

**Answers.** A 200 with the message id means the message is on disk, or was
already. Only a 4xx whose body says `refused` is final. Anything else, a bare
404 included, is retried, so two versions that don't understand each other
delay a message instead of losing it. The sender holds what the Peer hasn't
taken, in order, and the receiver drops a repeat by sending machine and message
id.

**No daemon.** The listener is one process per machine that opens its port only
while a local agent is alive. The same process sends held messages, and may
outlive the agents for that alone ([ADR 0001](0001-no-daemon.md)).

**One route.** A message to a Peer never falls back to the Relay by itself.
Pinning a machine switches it to direct delivery and `recado machine unpin`
switches it back. For one version the Relay still runs for a new Peer, only to
bring back what its Outbox already held. After that version it runs only for
machines that aren't Peers.

Unpinning on a side without a command prefix keeps the Peer's name and id as
`[upstreams.NAME]`, which sends `recado://NAME/AGENT` to the Outbox. Agents hold
addresses with that name from messages that came directly, and nothing else maps
it to the id once the pin is gone.

## Considered Options

- **A Hub**, one always-on process that holds messages for every machine: one
  path instead of one per pair, but it is a daemon to deploy, and it doesn't
  help when the recipient's machine is asleep. Reconsider it if a third machine
  makes pairs painful.
- **Keep the Relay for every machine**: nothing new to secure, but only the side
  with the command prefix can start a conversation.
- **Trust the tailnet's own identity**: no keys to manage, but recado would
  require Tailscale. With pinned keys any private network works.
- **Fall back to the Relay after some minutes**: messages could arrive out of
  order, and a direct route that never works would go unnoticed.

## Consequences

- Both machines must be able to reach each other's port. If only one can, they
  can't be Peers.
- A Peer takes a message only while an agent is alive there, so one sent to a
  machine with no live agent waits on the sender. SSH could store it at once.
- A wrong or unknown key never falls back either. The message is held, and tried
  again only when the pinned entry changes, or at the next send or session
  start.
- Peers live in `[peers.NAME]`, apart from `[machines.NAME]`, because an older
  recado rejects a machine without a kind and a target.
- The private key sits in recado's configuration directory with mode 0600.
  Copying that directory copies the machine's identity, as with `[self] id`.
- Keys don't expire. Replacing one means running `recado machine add` again.
  Certificate dates are ignored, since a Raspberry Pi's clock can be wrong.
- Removing a Peer stops its messages both ways, but not its SSH access, which
  the owner removes separately.
