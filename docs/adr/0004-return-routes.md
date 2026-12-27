# Only the side that knows the machine runs commands

This covers machines that aren't Peers. Peers deliver to each other directly
([ADR 0015](0015-peers-deliver-directly.md)).

Sending to `recado://rpi/sub-1` runs `recado deliver` on `rpi` through the
machine's configured command prefix (`ssh`, `docker exec`, `podman exec`). The
remote side never connects back: a reply addressed upstream is appended to its
outbox, and a relay on the machine that configured the remote machine pulls it
over the same transport and delivers it locally. The relay is started when a
local agent session starts for every configured machine (and when a machine is
added during a live session), even before any local send, so an agent launched
over ssh can reply through the Outbox. Letting each side push to the other would
be simpler, but containers and machines behind NAT usually cannot reach the
machine that started them, and they would need their own registry of how to.
The relay therefore exists only on the side that configured the machine, one
per remote machine, and agents never choose a route: they reply by message id
and the envelope carries the address.

The relay remembers its place in the remote Outbox as a byte offset, which means
nothing once that Outbox is recreated. It therefore saves the Outbox's id, the
envelope id of its first record, beside the cursor. A relay that sees another id
starts again from 0 instead of skipping the new Outbox's first messages. An
Outbox restored from a backup keeps its id, so this does not detect that case.
