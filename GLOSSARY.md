# recado

recado carries messages between coding agents running in different harnesses
and on different machines, including subagents a launcher starts, and delivers
each one as the recipient's next turn, or, to a busy Pi, inside the running
turn.

## Participants

**Agent**:
An addressable participant that sends and receives messages. It keeps its
address across sessions.
_Avoid_: session (when you mean the recipient), pane, bot

**Subagent**:
An agent created by a launch, which reports back to the agent that launched it.
_Avoid_: child, worker

**Name**:
An agent's readable label, taken from the repository or directory its session
started in. A hint for people, not part of its address.
_Avoid_: alias, label, nickname

**Session**:
One run of a harness currently hosting an agent. An agent has at most one live
session at a time and may have many over its life.
_Avoid_: agent

**Live / Gone**:
Whether an agent's session is still running. A gone agent keeps its address
and mailbox, and its messages wait until a new session takes it up. Only the
agent's own machine can tell; while that machine can't be reached, it is
unknown.
_Avoid_: dead, offline, active

**Archived**:
A gone agent whose registry entry was moved aside. It keeps its **Address** and
**Mailbox**, and comes back with its next session.
_Avoid_: deleted, expired

**State**:
What a live agent's harness last reported: busy while a turn runs, asking while
a turn is stopped at a prompt for its owner, idle between turns. Not every
harness reports asking; there the agent stays busy. A gone agent has no state.
_Avoid_: status (for liveness)

**Waiting**:
A live agent that needs its owner to act next. An asking agent always is, and an
idle one is when it isn't a Subagent and none of its Subagents is busy or asking.
_Avoid_: idle (a Subagent can be idle without waiting), blocked

**Harness**:
The coding-agent program a session runs in, such as Claude Code, Antigravity,
Codex, Pi or OpenCode.
_Avoid_: host, runtime, client

**Shim**:
The small piece recado installs into a harness so it can receive messages and
report its turns.
_Avoid_: plugin, extension, hook (each is only one harness's form of a shim)

## Places

**Machine**:
Any place recado runs, named by the side that reaches it. The machine you are
on is `local`.
_Avoid_: host, server, node

**Peer**:
A **Machine** that has exchanged trusted keys with this one, so each can
deliver messages directly to the other. A machine reached only through the
**Relay** is not a peer.
_Avoid_: node, client, server

**Address**:
The name of an agent on a machine, `recado://<machine>/<agent-id>`.
_Avoid_: endpoint (that is where a session accepts pushes), pane

**Relay**:
The short-lived process that brings messages back from a remote machine to the
agents on this one.
_Avoid_: daemon, proxy

**Sender**:
A local agent enrolled with a machine's **Relay** because it sent a message
there. The Relay runs while one of its Senders is live.
_Avoid_: subscriber, client

**Upstream**:
A machine that reached this one through a command prefix and is not a **Peer**.
Replies to it go through the **Outbox**, where its **Relay** pulls them.
_Avoid_: parent, origin

**Outbox**:
Where a machine keeps messages bound for another machine until that machine has
them. Those for a **Peer** are sent from here; those for an **Upstream** are
pulled by its **Relay**.
_Avoid_: queue, spool

**Outbox id**:
The message id that names an Upstream's **Outbox**: that of its first readable
message. A **Relay** that sees another one knows the Outbox was recreated.
_Avoid_: cursor, version

**Replay**:
A **Relay** reading an Upstream's **Outbox** again from an earlier position.
Messages already dealt with are skipped.
_Avoid_: resend, retry

**Multiplexer**:
The program that keeps an agent's terminal open and lets its owner return to it,
such as Rex, Herdr or tmux. An agent can run without one.
_Avoid_: terminal (that is the app on screen), host, backend

**Rex session**:
The session of the Rex terminal multiplexer an agent runs in, shown by its
label.
_Avoid_: session (that is a run of a harness)

## Launching

**Launch**:
Starting a new agent's session on a chosen machine, with work to do, on behalf
of the agent that asked for it. Each launch creates a new agent.
_Avoid_: spawn, dispatch, run

**Placement**:
The choice of which machine a launch runs on, made by the launching side from
its own list of machines.
_Avoid_: scheduling, routing

**Launcher**:
The program that places and launches subagents and gives each one its
address.
_Avoid_: spawner, manager (a manager is an agent)

## Messages

**Message**:
One thing an agent sends to another: a body, a kind, optional metadata and any
**Attachments**.
_Avoid_: notification, event

**Attachment**:
A file sent with a message or a launch, which the recipient reads on its own
machine.
_Avoid_: upload, blob, brief file

**Envelope**:
The recorded form of a message, as stored and as passed between machines.
_Avoid_: message (in design and launcher docs)

**Kind**:
A message's free-text type; `message` is the default and `question` is the
only kind recado gives meaning to.
_Avoid_: type, tag

**Short id**:
The shortest unique suffix of a message id within the recipient's mailbox,
used to reply.
_Avoid_: prefix, handle

**Mailbox**:
Every message sent to one agent, kept until delivered and afterwards. `inbox`
is only the name of the command that lists it.
_Avoid_: inbox, queue

**Stored / queued / read**:
The three message states. Stored means waiting and safe on disk, queued means
handed to the harness, and read means drained into a turn. A queued message
returns to stored when its agent goes on in another process.
_Avoid_: pending, sent, delivered

**Held**:
A message in the **Outbox** that the other machine hasn't taken yet. It isn't in
the recipient's **Mailbox**, so it is not yet stored.
_Avoid_: waiting (an agent waits for its owner), pending, stored

**Undeliverable**:
A message that can never reach its recipient: the recipient can't be resolved,
the **Peer** refused it, or its machine was removed. It leaves the queue, and its
sender gets a notice.
_Avoid_: bounced, dead letter, failed
