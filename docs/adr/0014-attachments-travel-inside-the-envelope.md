# Attachments travel inside the envelope

An agent on another machine can't open the paths a message or a brief names. A
sender can therefore attach files, and their bytes travel inside the envelope,
at most 5 MB per message. The receiving machine writes them to recado's state
directory first, then stores the message with only their paths.

Every route already carries envelopes: SSH, containers, the Relay's pull from
the Outbox, and later the peer transport. A message and its files arrive
together or not at all, and no route needs a second way to move files. That
matters most for replies, because a machine that isn't a Peer never connects back
([ADR 0004](0004-return-routes.md)).

A brief is not a message, so a launch sends its files over its own SSH
connection, into the same directory.

## Considered Options

- **Copy the files separately and only name them in the message**: better for
  large files, but the Relay, containers and the peer transport would each need
  their own file route, and a message could arrive without its files.
- **Attach whatever paths the text mentions**: nothing to remember, but it can
  send a file nobody meant to share. The sender names each file instead.
- **Write into the recipient's repository**: not every agent is in one, and
  recado would be changing people's checkouts.

## Consequences

- Attachments on a reply also take up space in the remote Outbox.
- An older recado ignores envelope fields it doesn't know, so it would lose the
  files silently. A send to one fails instead. A Relay stops at an envelope
  version it doesn't know and blocks every later reply, so a new version is not
  a safe signal there: the Relay says whether it accepts attachments when it
  pulls, and one that doesn't gets the text with a note naming the files left
  out.
- Between agents on one machine nothing is copied: the message gives the
  original path, so the recipient sees the file as it is when it reads it.
