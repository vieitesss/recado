# Across machines

recado delivers messages between agents on different Machines over SSH, Docker, Podman, or direct mutual-TLS Peer connections. Both ends need `recado` installed.

## Register a machine

Add a Machine with its name, transport kind, and target:

```sh
recado machine add rpi ssh rpi          # NAME KIND TARGET
recado machine add web docker web       # also: podman
recado agents --machine rpi             # list agents running there
recado send rpi/sub-1 "Deploy the staging build."
```

Configuration is stored in `${XDG_CONFIG_HOME:-~/.config}/recado/machines.toml`.

For an `ssh` Machine, the remote side must meet three requirements:

- Accept SSH connections from this Machine. Accept the host key once with `ssh rpi true`.
- Have `recado` on the non-interactive `PATH`. Verify that `ssh rpi 'recado --version'` succeeds.
- On macOS, have Remote Login turned on.

## How replies return through the Relay

By default, only the Machine that added the remote runs commands against it. This lets messaging work into containers and behind NAT without opening ports.

When a local agent session starts, or when you add a Machine during a live session, recado starts a short-lived Relay for every configured Machine. The Relay pulls replies from the remote Outbox while that local session is live, then exits. If a message is delivered but the Relay cannot start, `send` and `reply` still exit `0` and print a warning that replies may not arrive on their own.

Remote agents reply to `recado+upstream://<id>/<agent>`, where `<id>` is this installation's permanent id saved under `[self] id` in `machines.toml`. Changing your hostname loses no replies. Run `recado whoami --upstream` to print that address and pass it to an agent you start on another Machine instead of building an address from the hostname. The Relay still accepts hostname addresses from older agents, and logs a warning to `relay/<machine>.log` in the state directory if the remote Outbox holds messages for an unrecognized name.

## Inspect and manage routes

Run `recado machine ls` to see how messages reach each Machine. This command reads only local files.

| Route | Meaning |
| --- | --- |
| `direct` | Paired Peer. Both sides pinned keys and deliver straight to each other. |
| `command` | Reached by running a command prefix (`ssh`, `docker`, or `podman`) plus a Relay for replies. |
| `upstream` | A Machine that reached this one through a command prefix. Replies wait in the local Outbox until its Relay pulls them. |

For a Peer, `LAST SENT` and `LAST RECEIVED` show how long ago a message got through in each direction, including refused messages (`-` means never). Pass `--json` to read `last_sent` and `last_received`.

To stop using a direct Peer connection and fall back to the command prefix and Relay:

```sh
recado machine unpin NAME
```

`NAME` may be a Machine name or a permanent id. Run `unpin` on the side with the command prefix to unpin both sides at once. If you run it on the other side, it unpins that side and prints the command to run on the first; messages sent from the first side stay held until you run it. Messages already held drain in their original order. Re-run `recado machine add` later to pair again, or run `recado machine rm NAME` to remove an entry.

## Pair two machines as Peers

Pairing makes two Machines Peers. Messages travel directly in both directions over mutual TLS 1.3 and wait in the sender's Outbox whenever the other Machine is off. Without pairing, everything continues to work over the command prefix and Relay.

Both Machines need the same version of recado and a private network where each can reach the other's port, such as Tailscale.

### Network and firewall setup

Set `listen` under `[self]` in `machines.toml` on both Machines to a real IP address on your private network. recado rejects wildcard addresses (`0.0.0.0`, `::`) and hostnames. The default port is `17236`.

If a host firewall blocks incoming TCP port `17236`, open it on both Machines. With `ufw` on Tailscale:

```sh
sudo ufw allow in on tailscale0 to any port 17236 proto tcp
```

If your Tailscale policy restricts traffic, allow port `17236` in both directions. One grant covers every Machine:

```jsonc
{
    "src": ["you@example.com", "tag:server"],
    "dst": ["you@example.com", "tag:server"],
    "ip":  ["tcp:17236"],
}
```

Your account covers untagged devices. List each tagged device's tag in both `src` and `dst`.

### Pairing steps

To pair `laptop` and `rpi`:

1. Add `listen` under `[self]` in `machines.toml` on both Machines. Append `:PORT` to use a port other than `17236`.

   On `laptop`:

   ```toml
   [self]
   listen = "192.0.2.10"
   ```

   On `rpi`:

   ```toml
   [self]
   listen = "192.0.2.20"
   ```

2. On `laptop`, run `recado machine add rpi ssh rpi` in a terminal. Pass `--as NAME` to choose the name `rpi` uses for `laptop` (default: `laptop`'s short hostname). If `rpi` is already registered, run the same command again to pair it.
3. Run `recado machine identify` on each Machine, compare the printed fingerprints against the two lines shown by `machine add`, and answer `y` to pin both sides.
4. Run `recado machine ls` on both Machines and confirm `ROUTE` is `direct`. Send a message each way between live agents, then run `recado machine ls` again to confirm `LAST SENT` and `LAST RECEIVED` update.

A Machine opens its listen port only while at least one local agent session is live. After the last local agent ends, the peer listener keeps retrying held messages for up to 24 hours, then exits until the next local session starts or you run `recado send`.

Both sides must pin each other's key fingerprint before any connection succeeds. recado refuses a wrong or unknown key and never falls back silently to the command prefix or Relay.

## Troubleshoot Peer delivery

When messages between Peers do not arrive, run `recado machine check`:

```sh
recado machine check rpi
```

Example output:

```
local -> rpi (192.0.2.20:17236): ok
rpi -> local (192.0.2.10:17236): no answer in time
  something drops the connection: allow incoming TCP port 17236 on this machine, in its firewall and in Tailscale's access rules
```

`check` connects with the pinned keys, sends no message, and changes no state. It tests the return direction over the command prefix; on a Machine without one, it prints the command to run on the other side. It exits `0` when every tested direction works and `1` otherwise. Pass `--json` for machine-readable output.

If both directions pass and a message is still held, inspect `recado outbox` for its `LAST ERROR` column, and check `peer-listener/listener.log` in the state directory for bind errors, connection failures, and refused messages.
