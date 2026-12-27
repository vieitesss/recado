# No background daemon

recado runs no long-lived service of its own. A send stores the message and
pushes it if the recipient can take it now; everything else happens inside a
process that already exists: the harness shim delivers what is still stored at
the end of a turn and at session start, and the relay lives only while a local
agent on the machine that configured a remote machine is still alive; it may be
started by the session-start shim for every configured machine, not only by a
send. A daemon would make delivery simpler to reason about, but it must be
installed, started, upgraded and kept alive on every machine, including
containers and machines reached only over SSH, and a dead daemon silently stops
all delivery. We accepted
per-harness shims and file locking as the price of having nothing to keep
running.

The process that listens for Peers ([ADR 0015](0015-peers-deliver-directly.md))
follows the same rule: it opens its port only while a local agent is alive.
Sending held messages to a Peer is the one exception to living only while a
local agent does: that process runs while messages are held, for at most 24
hours after the last local agent is gone. A peer can't ask for them, so without
this a message sent just before the last agent ended would stay here until
someone started a session. After the limit, or a reboot, the next session start
or send resumes it.
