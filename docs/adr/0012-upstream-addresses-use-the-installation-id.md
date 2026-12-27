# Upstream addresses use a permanent installation id, not the hostname

A message sent to a remote machine carries the sender's return address,
`recado+upstream://<machine>/<agent>`, and the relay pulls the remote Outbox
for that machine name. The name used to be `os.Hostname()`, read on each send
and once when the relay started. On macOS without a fixed `HostName` the
hostname follows the network, so after a change the relay asked for the old
name, replies to the new one were skipped, and the cursor moved past them.

Each installation now has a permanent id, generated once into
`machines.toml` as `[self] id` and never changed. Sends stamp it, the relay
asks the remote Outbox for it, `recado whoami --upstream` prints it, and launch
gives it to remote Subagents as the address to report to. The hostname is only a display label.

- Between Peers ([ADR 0015](0015-peers-deliver-directly.md)) both addresses are
  `recado://<id>/<agent>` on the wire, and the receiver stores the sender under
  its own name for that machine. `recado+upstream://<id>/<agent>` stays valid
  and means the machine with that id: direct if it is a Peer, through the Outbox
  otherwise. Messages sent before pinning can therefore still be answered.
- The relay also accepts every hostname it sees while it runs, for agents
  started when the hostname was the return address. When a frame reports that
  records for one of those names were skipped (the hostname changed after the
  stream started), the relay reconnects before moving its cursor past them.
- `recado outbox --host` is repeatable, and the id goes last: an older remote
  recado reads only the last `--host`, so it keeps serving id-addressed
  replies, the form every new send uses.
- Outbox frames name the records they skipped for other names in `others`.
  Older relays ignore the field; new ones log a warning per name.

## Considered Options

- **Re-read the hostname on each reconnect**: smaller, but agents started
  under the old name still reply to it, and the name still changes under them.
- **Keep the id in the state directory**: the launcher already reads
  `machines.toml`, and the id describes the installation, not its messages.

## Consequences

- Copying `machines.toml` to another machine copies its id; two installations
  with one id would pull each other's replies. Delete `[self]` from the copy.
- A symlinked `machines.toml` (for example from dotfiles) gets the id written
  to the file it links to, so machines that share that file through dotfiles
  would share the id too. One that recado cannot write has to carry `[self]
  id` already; otherwise sends to other machines and relays fail.
- A recado up to v0.8.0 refuses a file with `[self]`. Every recado that reads
  the file has to ignore unknown tables before one that writes the id runs.
