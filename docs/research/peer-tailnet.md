# Tailnet facts for a secure peer transport — findings

**Ticket:** issue #24 (map: issue #11) · **Stage:** research · **Date:** 2026-12-21.
**Question:** Which facts about Tailscale constrain a recado peer that listens on the tailnet: peer identity, ACLs, binding, TLS, `tsnet`, and sleep?
**Fixed context (map #11):** symmetric peers, each running the same recado. A short-lived listener runs while local agents are alive. A send to another machine is a direct authenticated HTTPS POST that the receiver stores in its Mailbox and acks. Security requirements: tailnet-only reachability with ACLs, identity by `[self] id` plus tailnet identity, no unauthenticated endpoint, and no remote execution surface in the messaging peer.

This note reports facts and trade-offs. It does not pick one; that belongs to "Peer security model" (issue #25).

## Method and limits

- **Source:** tailscale/tailscale at tag `v1.104.5` (commit `73a48057aa`), the same version as the CLI on this Mac. Read `safesocket/`, `ipn/ipnserver/server.go`, `ipn/ipnauth/ipnauth.go`, `ipn/localapi/{localapi,cert}.go`, `client/local/local.go`, `tailcfg/tailcfg.go`, `tsnet/tsnet.go`, `feature/acme/cert.go`, `net/netmon/netmon.go`, `util/linuxfw/iptables_runner.go`.
- **Docs:** Tailscale KB pages on HTTPS, tags, grants, policy syntax, key expiry, seamless key renewal, IP addresses, tsnet, Tailnet Lock, and macOS variants. WireGuard's protocol and home pages. Let's Encrypt's CT and lifetime pages. RFC 6962. `go doc net`.
- **Observed on this Mac (read-only):** Mac App Store variant of Tailscale (bundle `io.tailscale.ipn.macos`, app 1.102.1, with a `_MASReceipt`), plus a Homebrew `tailscale` CLI 1.104.5. Ran `tailscale version`, `tailscale status --json`, `tailscale whois --json`, `tailscale lock status`, `ifconfig`, `route -n get`, the macOS firewall state, and two throwaway Go programs, one calling `client/local.WhoIs` and one binding a listener. They were built in `/tmp` and not committed.
- **Observed on the Pi (read-only, over the existing ssh alias):** `id -u`, `tailscale version` (1.104.7), the socket's mode, and `tailscale whois` as a non-root user.
- **Not tested:** the Standalone (System Extension) macOS variant, a real Mac sleep, Tailscale going down under a bound listener, re-authentication, and requesting any certificate. Nothing in the tailnet's settings, policy or certificates was changed. Inferences are labelled.
- **Privacy:** hostnames, tailnet names, IPs, tags and login names are replaced with placeholders such as `<pi>` and `<tailnet>`.

## 1. Peer identity: LocalAPI `WhoIs`

**How a Go program reaches the LocalAPI.** `tailscale.com/client/local.Client` is the same client the CLI uses. On Linux it dials the Unix socket (`paths.DefaultTailscaledSocket`). On macOS it first tries a localhost TCP port plus a token found through `safesocket.LocalTCPPortAndToken`, and sends the token as HTTP basic auth (`client/local/local.go:127-180`). Each variant finds that port and token differently (`safesocket/safesocket_darwin.go`):

| Variant | How the client finds the port and token | Who can read it | `WhoIs` without root |
|---|---|---|---|
| Mac App Store (`io.tailscale.ipn.macos`) | `lsof -u<own uid> -c IPNExtension` finds an open `…tailscale.ipn.macos/sameuserproof-<port>-<token>` file. The extension "and its Network Extension are sandboxed and running as the local user" (KB 1065). | The same user as the extension. | **Yes, measured here.** A Go program built with `client/local` and run as uid 501 got the self node, and `peer not found` for an unknown address. |
| Standalone (macsys, System Extension) | Reads the symlink `/Library/Tailscale/ipnport` and the file `/Library/Tailscale/sameuserproof-<port>`. The extension runs as root, and the file is created `0640` and chowned to `root:admin` ("allow all members of the admin group to read it"). | Members of the `admin` group. | **Inference:** yes for an admin user, no for a standard user. Not tested. |
| `tailscaled` (Linux, including the Pi; also open-source tailscaled on macOS) | Unix socket. Created `0666` wherever the platform uses peer credentials (`socketPermissionsForOS`; Linux and darwin are in `GOOSUsesPeerCreds`). `actor.Permissions` gives every Unix-socket client read access; write access needs root, the daemon's own uid, the operator, or a local admin (`ipnauth.IsReadonlyConn`). `serveWhoIs` checks only `PermitRead`. | Any local user. | **Yes, measured on the Pi** (aarch64, uid 1000, socket `srw-rw-rw-`, tailscale 1.104.7). |

**What `WhoIs` returns.** It takes `addr=<ip>` or `<ip>:<port>` (or `nodekey:…`) and returns `apitype.WhoIsResponse{Node, UserProfile, CapMap}` (`ipn/localapi/localapi.go:556-626`). The shape observed here:

- `Node`: `ID` (int), `StableID` (string, 17 characters here), `Name` (the MagicDNS FQDN), `User` (int), `Key` (`nodekey:…`), `KeyExpiry`, `DiscoKey`, `Addresses`, `AllowedIPs`, `Endpoints`, `Hostinfo`, `Created`, `MachineAuthorized`, `Capabilities`, `CapMap`, `ComputedName`. `Tags` is present only on tagged nodes. `Machine` (the machine key) is declared in `tailcfg.Node` but was absent for both self and peer here (`omitzero`).
- `UserProfile`: `ID`, `LoginName`, `DisplayName`, `ProfilePicURL`. **For a tagged node, the profile is the shared "Tagged Devices" user**, observed for the Pi. Tagging "removes any user-based authentication" (KB 1068), and `tailcfg.Node.User` "doesn't reflect the ACL identity that the node is running as" when tags are in use.
- `CapMap`: the application capabilities that the policy's grants give the *source* node toward this node (`b.PeerCaps(src)`). It was empty from the Pi here. KB "Application capabilities" names `tailscale whois`, the LocalAPI and `tsnet` as the ways a destination app reads them.

**Which field is stable.**

| Field | What the source or docs say | Stable across key expiry or re-login? |
|---|---|---|
| `Node.Key` | The WireGuard node key. Re-authenticating with tags "generates a new node key" (KB 1068). Seamless key renewal renews node keys (on by default from v1.90). | **No.** It changes on renewal. |
| `Node.ID` / `StableID` | `NodeID` is "global within a control plane URL … never re-used even after a node is deleted". `StableNodeID` is "a string form of NodeID". `NodeID`s "are not stable across control plane URLs" (`tailcfg.go:229-259`). | **Inference:** stable while the node stays registered, including key renewal. It changes when the node is removed, reset, or its state is wiped. The KB says the same of the node's IP: it "will not change for as long as the node remains registered", but changes after removal, a reinstall, or a wipe that loses the node key (IP and DNS addresses page). No primary source says outright that `--force-reauth` keeps the `StableID`. Not tested. |
| `UserProfile.ID` / `LoginName` | The login of the user who owns the device. For tagged devices it is the shared tagged-devices profile, so it does not tell tagged machines apart. | Stable for a user-owned device. Says nothing about a tagged one. |
| `Node.Tags` | The policy-assigned identity of tagged nodes. | See §2: they change only when someone re-tags or re-authenticates the device. |
| Tailscale IP | Stable while registered (KB above). | Same as `StableID`. |

**Inference, a trade-off for #25:** pairing `[self] id` with `StableID` pins a *device registration*, which survives key rotation but not a reinstall. Pairing it with `LoginName` or tags pins an *owner or role*, which survives a reinstall but is shared by every machine with that owner or role.

**A caveat for identity-by-source-IP on macOS.** On Linux, tailscaled installs a netfilter rule that drops traffic from the CGNAT range `100.64.0.0/10` arriving on any interface other than `tailscale0` (`util/linuxfw/iptables_runner.go:700-714`, `CGNATModeDrop`). No such rule exists in the open-source darwin path, and the macOS extensions' packet handling is closed source. **Inference, not verified:** macOS may accept a LAN packet with a spoofed `100.x` source addressed to the tailnet IP. A server that trusts `WhoIs(RemoteAddr)` would then be trusting a forged address. TLS with a pinned peer key (§4) or an application-level signature would not depend on this.

## 2. ACLs and grants

- **Default deny.** "Tailscale access rules deny access by default" (policy syntax, KB 1337). With grants: "When omitted [the `ip` field], the source has no network layer access unless granted by another rule" (grants syntax reference).
- **One TCP port.** The `ip` field accepts `*`, `<port>`, `<port>-<port>`, `<proto>:*` and `<proto>:<port>`, such as `tcp:443`. Bare ports "imply TCP, UDP, and ICMP access" (grants syntax reference), so a TCP-only grant must say `tcp:<port>`. Legacy ACLs use `<host>:<ports>` in `dst` (KB 1337).
- **Only the owner's own machines.** `autogroup:self` is "any user that is authenticated as the same user as the source. Does not apply to tags", and "only applies to user-owned devices. It does not apply to tagged devices" (KB 1337). As a destination, "the source must be an individual user, group, or role-based autogroup" (KB "Application capabilities"). **On this tailnet the Mac is user-owned and the Pi is tagged** (observed), so a `src: autogroup:member → dst: autogroup:self` grant would *not* cover the Mac–Pi pair.
- **Between machines with a tag.** Tags can be both source and destination, for example `src: [tag:<recado-peer>]`, `dst: [tag:<recado-peer>]`, `ip: [tcp:<port>]`. That shape uses only documented selectors, but no KB page shows this exact example. Mixing a user-owned Mac and a tagged Pi needs one grant per direction (user or group to tag, and tag to user or `autogroup:member`).
- **Application capabilities in the same grant.** A grant can add `app: {"<domain>/<cap>": [{…}]}`. The receiving app reads it from `WhoIs(…).CapMap`. "The Tailscale policy engine treats application capability parameters as opaque JSON objects" (KB 1324). **Inference:** this lets the tailnet policy, not recado's config, declare which peers may send.
- **What ACLs cannot do (inference).** The packet filter runs per node and port, not per process. Any process on an allowed source device can reach the port, including another local user's process on a shared Pi. ACLs narrow *which machines* can connect, and the request still has to authenticate *which recado* is sending.
- **How tags are assigned.** `tagOwners` "defines the tags assignable to devices and the list of users allowed to assign each tag" (KB 1337). Tags are applied with `tailscale login/up --advertise-tags=…`, from the admin console (the tag must already exist in the policy), through the API, or through tagged auth keys (KB 1068).
- **Do tags survive re-authentication?** "Authenticating a device with a user account removes all tags from the device." Re-authenticating *with* tags "generates a new node key". The expiry of a tagged device "will not change unless you re-authenticate", and is disabled by default the first time it is tagged. `--advertise-tags=` with no value removes all tags, but not on a device that used an auth key (KB 1068). The KB doesn't say what a plain `tailscale up` without `--advertise-tags` does to existing tags. Not tested.

## 3. Binding to the tailnet only

**The options:**

- **The tailnet IP literal** (`100.x`, or the `fd7a:115c:a1e0::/48` address). On this Mac the App Store variant puts both on a `utun` interface, and routes `100.64/10` through it (observed). A Go listener on the IPv4 literal with port 0 bound fine as uid 501. A `100.x` address that this Mac doesn't own failed with `bind: can't assign requested address`, which is EADDRNOTAVAIL (measured).
- **The MagicDNS name.** `go doc net.Listen`: "The address can use a host name, but this is not recommended, because it will create a listener for at most one of the host's IP addresses." The name is resolved once, through Tailscale's resolver, so it adds a DNS dependency at startup and gives nothing over the literal.
- **`0.0.0.0` plus an IP check.** This also accepts LAN and loopback traffic. Inference: it would rely on the handler to reject non-tailnet sources, and on macOS the source-IP caveat in §1 applies.
- **`tsnet`.** `Server.Listen` "announces only on the Tailscale network", in its own userspace TCP/IP stack (KB 1244, `tsnet.go:1313`), so the host's interfaces are never involved. The costs are in §5.

**While Tailscale is down, or the Mac sleeps:**

- **A bind attempted while the tailnet address is absent** fails with EADDRNOTAVAIL, per the measurement above with a foreign address. Inference: the same happens when Tailscale is disconnected and the address isn't on `utun`. A short-lived listener started then must retry or report it. On Linux, `net.ipv4.ip_nonlocal_bind` would allow the bind, but that is a system-wide sysctl.
- **A socket already bound when the address disappears.** Not tested, because it would mean switching Tailscale off. Inference: the listening socket stays open but receives nothing until the address returns. Whether it then needs a re-bind is not established.
- **During sleep**, the CPU and kernel stop, so the listener neither runs nor answers. Peers see timeouts, not refusals (Apple DTS, quoted in [hub-transport.md](hub-transport.md) §2).
- **The macOS Application Firewall is enabled on this Mac** (`socketfilterfw --getglobalstate` → enabled). Inference, not verified: a newly built unsigned `recado` binary that accepts inbound connections may trigger the "accept incoming connections" prompt or be blocked. It is unknown whether the firewall filters `utun` traffic. `tsnet` avoids this, because its traffic arrives through the Tailscale UDP socket it already opened.

## 4. TLS options

### `tailscale cert` / HTTPS certificates

- **Requirements:** MagicDNS on, and HTTPS enabled in the admin console. Enabling it means you "acknowledge that your machine names and your tailnet DNS name will be published on a public ledger". Each machine runs `tailscale cert` (KB 1153). `tsnet.ListenTLS` checks the same two conditions and errors without them (`tsnet.go:1458-1480`). On this tailnet, `CertDomains` already has one entry (observed), so HTTPS is already enabled here.
- **CT publication: yes.** "All TLS certificates on the web are recorded in the Certificate Transparency (CT) append-only public ledger … this includes the fully qualified domain name of your devices. Do not enable the HTTPS feature if any of your machine names contain sensitive information" (KB 1153). Let's Encrypt "submits all certificates we issue to CT logs" (LE CT page). RFC 6962 is a protocol "for publicly logging the existence of TLS certificates". Each certificate names `<machine>.<tailnet>.ts.net`, or a wildcard `*.<machine>.<tailnet>.ts.net` (`GetCertPEMWithValidity` docs), so a wildcard still reveals the machine name. Inference: the names stay in the append-only logs after the device is renamed or removed. The tailnet already has HTTPS on, so any certificate issued for a machine there has already logged its name. This research did not query crt.sh, because that would send the tailnet name to a third party.
- **Issuance:** Let's Encrypt via DNS-01, with a `*.ts.net` TXT record created by Tailscale. "Your certificate's private key and ACME account key stay on your machine" (KB 1153).
- **Permissions:** `serveCert` requires `PermitWrite` or `PermitCert` (`ipn/localapi/cert.go:24-28`). On Linux, a non-root, non-operator user only has read access and needs `TS_PERMIT_CERT_UID` set on tailscaled (`CanFetchCerts`). Inference: on the App Store variant, the same-user token path has full access. Not tested, because no certificate was requested.
- **Renewal:** "90 day expiry", and "For certificates created with `tailscale cert`, you are responsible for renewing them" (KB 1153). In code, renewal is lazy: when a certificate is requested, it renews in the background past ARI's suggested time, or past 2/3 of its lifetime if ARI fails. It renews synchronously if the certificate is expired or below `min_validity` (`feature/acme/cert.go:79-251`). So a server that calls `GetCertificate` on each handshake, as `tsnet.ListenTLS` does, renews itself. A PEM file on disk does not. Let's Encrypt is moving the default profile to 64-day certificates on 2027-02-10, and 45-day ones on 2028-02-16 (LE, "From 90 to 45").

### Self-signed certificates pinned per machine (from the docs above, plus inference)

- No CA, no CT entry, and no MagicDNS or HTTPS feature needed. Works with any binding from §3, and offline.
- Trust comes from pinning each peer's public key or certificate hash in recado config next to `[self] id`. This is the same trust-on-first-use or copy-the-fingerprint step as ssh host keys today.
- The costs: distributing the pins, and rotating them. Go's `tls.Config` can check a pin in `VerifyPeerCertificate` or `VerifyConnection` with `InsecureSkipVerify`. It can also do mutual TLS (`ClientAuth: RequireAnyClientCert` plus a pin check), which authenticates the *sending recado* and not just its machine.

### What WireGuard already guarantees inside the tailnet

- **Confidentiality and integrity:** "ChaCha20 for symmetric encryption, authenticated with Poly1305" (an AEAD). Rotating keys for "perfect forward secrecy". The handshake "Avoids replay attacks", and a sliding window does the same for data packets (WireGuard protocol page).
- **Peer authenticity at the IP level (cryptokey routing):** a packet is decrypted and authenticated with a peer's key, and "if its source IP is [in that peer's allowed IPs], then it's allowed onto the interface … otherwise it's dropped" (wireguard.com). This is what makes `WhoIs(source IP)` meaningful, for packets that arrived through Tailscale (see the macOS caveat in §1).
- **Who vouches for those keys:** "the Tailscale coordination server distributes the public node key to peer nodes". Tailnet Lock exists for the case where "Tailscale … stealthily inserted new nodes into your network" (KB 1226). **On this tailnet, Tailnet Lock is not enabled** (observed). Without it, the coordination server is trusted to say which key is which node.

**What TLS would add, inference from the above:**

- End-to-end protection that doesn't depend on the coordination server's key distribution (with self-signed pins only; a `ts.net` certificate is issued on Tailscale-run DNS).
- Authentication of the *process*, not just the machine, if each recado holds its own key.
- Protection against the macOS source-spoofing caveat.

What TLS would not add: confidentiality on the wire, which WireGuard already gives. Plain HTTP inside the tailnet is encrypted by WireGuard. The map's "HTTPS POST" is a choice of trust model, not of wire encryption.

## 5. `tsnet`: what embedding costs

- **Binary size, measured here** with go1.27.3, `-trimpath -ldflags='-s -w'` (the release flags in `.goreleaser.yaml`), and tailscale v1.104.5:

  | Build | darwin/arm64 | linux/arm64 |
  |---|---|---|
  | Minimal `net/http` server | 5.5 MB | 5.4 MB |
  | `recado` today (this tree) | 5.9 MB | — |
  | + `client/local` (`WhoIs` only) | 8.2 MB | 8.0 MB |
  | + `tsnet` (`ListenTLS`) | 20.2 MB | 20.6 MB |

  Inference: importing `tsnet` makes recado about 3.5× its current size. Calling `WhoIs` through `client/local` adds about 2.6 MB. Shelling out to `tailscale whois --json` or talking to the LocalAPI by hand adds nothing.
- **Its own node.** A `tsnet.Server` is a separate device in the tailnet ("a hostname for the device that will be created", KB 1244), with its own IP, its own key and a place in the policy. Inference: each machine would then appear twice (the OS Tailscale and recado's node), and recado's node needs its own grants.
- **Auth.** It needs `AuthKey`, `TS_AUTHKEY`, OAuth or workload-identity fields (`ClientSecret`, `ClientID`, `IDToken`). Without them, `Start` prints a login URL, and a device-approval policy needs an admin (KB 1244, `tsnet.go:261-301`). An auth key "is not used" once state exists. Inference: this is a new secret to provision per machine, which the map's "No new GCP secret" doesn't forbid but which is a new kind of secret.
- **`Ephemeral`** makes the node remove itself after going offline. Inference: that would mean a new node, IP and `StableID` on every listener start, which conflicts with a short-lived listener that wants a stable identity.
- **State on disk:** `Dir` defaults to a directory under `os.UserConfigDir()` named after the binary. The state lives in `Dir/tailscaled.state`, and logging config in `Dir/tailscaled.log.conf`. "Logs will automatically be uploaded to log.tailscale.com" (`tsnet.go:222-244`). The node's private keys live in that state.
- **Startup:** a cold `tsnet` start must log in to control, fetch the netmap and reach DERP before it can accept connections. Inference: that cost is paid on every listener start, where the OS Tailscale is already up.

## 6. Sleep and wake: how long until a peer reaches the Mac again

Reused from [hub-transport.md](hub-transport.md) §2–3. While the Mac sleeps, its CPU and kernel stop, so peers get timeouts. "All connections start as relayed through a DERP server, and Tailscale then tries to upgrade them to a direct connection" (KB 1257). Magicsock keeps NAT mappings warm only for 45 s of activity, and the first packet after idle goes through DERP while a direct path is rediscovered.

New facts from this pass (`net/netmon/netmon.go`):

- **Wake detection.** Netmon polls the wall clock every 15 s "to get notified of a sleeping device waking back up", and notes that "there are also minor network change events on wake that let us check the wall time sooner".
- **Rebinding.** A jump of 10 minutes or more (`majorTimeJumpThreshold`) forces a socket rebind "because NAT mappings are likely stale". Shorter jumps, "e.g., macOS DarkWake maintenance cycles of ~55s", don't trigger one unless the interface state changed.

**Inference: time to reachable.** After wake, the Mac must notice (up to 15 s, usually sooner through a network-change event), rebind and re-STUN, and reconnect to its home DERP. Only then can a peer's packets, relayed through DERP, reach it. A direct path follows after discovery. There is no measured figure: a real sleep wasn't tested. The relevant measured baselines are a 3 ms direct RTT and a 0.14 s ssh handshake between this Mac and the Pi ([cross-machine-transport.md](cross-machine-transport.md)).

**For the sender's retry (inference):** a POST to a sleeping Mac times out rather than being refused, so the sender's Outbox retry needs a bounded per-attempt timeout. Go timers on a *sleeping* sender pause (hub-transport §2), so a sender that slept retries on wake with the time it had left. A reachability signal from Tailscale (`Online` in `tailscale status --json`, observed per peer) could gate retries, but it reflects control-plane presence, not whether the recado listener is up.

## Trade-off summary

| Choice | Facts for | Facts against |
|---|---|---|
| Identity via OS Tailscale `WhoIs` | Works without root on the App Store variant (measured) and Linux (measured). Returns `StableID`, tags and grant `CapMap`. +2.6 MB with `client/local`, 0 MB by hand or via the CLI. | Standalone variant needs `admin` (source). Tagged nodes share one user profile. Trusts the coordination server's keys (no Tailnet Lock here). Source-IP trust on macOS is unverified. |
| Bind to the tailnet IP literal | Simple. Only reachable through `utun`/`tailscale0` and the tailnet policy. | Bind fails (EADDRNOTAVAIL) while Tailscale is down. Behaviour when the address vanishes under a bound socket is unknown. The macOS app firewall may prompt. |
| `tsnet` | Tailnet-only by construction. Gets `WhoIs`, `CapMap` and `ListenTLS` in one place, with no host firewall. | ~20 MB binary (3.5×). A second node per machine. An auth key or login per machine. Uploads logs by default. `Ephemeral` breaks stable identity. Cold start on each listener launch. |
| `ts.net` certificates | Browser-grade TLS, lazy auto-renewal via `GetCertificate`. | Machine and tailnet names go to public CT logs, for good. Needs HTTPS and MagicDNS on. Non-root Linux needs `TS_PERMIT_CERT_UID`. Lifetimes are shrinking to 64 and then 45 days. |
| Self-signed, pinned (or mutual TLS) | No CT entry. Independent of the coordination server. Can authenticate the process, not just the machine. | Pins to distribute and rotate. recado owns the key material. |
| Plain HTTP over WireGuard + `WhoIs` | Encrypted and peer-authenticated by WireGuard. No certificates at all. | Not "HTTPS" as the map words it. Authenticity rests on the coordination server, and on source-IP integrity on macOS. |

## Questions this leaves for "Peer security model" (#25)

1. Which identity does `[self] id` pair with: `StableID` (the device registration), tags (a role), or a recado-held key (the process)?
2. Is the macOS spoofed-source caveat real? It needs a test on a LAN, without changing the tailnet.
3. Should the Pi stay tagged? That decides whether `autogroup:self` can express the policy, or whether grants must name tags.
4. Is publishing machine names to CT acceptable? The tailnet already has HTTPS on.

## Sources

- tailscale/tailscale at `v1.104.5`: https://github.com/tailscale/tailscale/tree/v1.104.5 (`safesocket/safesocket_darwin.go`, `safesocket/unixsocket.go`, `safesocket/safesocket.go`, `ipn/ipnserver/server.go`, `ipn/ipnauth/ipnauth.go`, `ipn/localapi/localapi.go`, `ipn/localapi/cert.go`, `ipn/ipnlocal/cert.go`, `feature/acme/cert.go`, `client/local/local.go`, `tailcfg/tailcfg.go`, `tsnet/tsnet.go`, `net/netmon/netmon.go`, `util/linuxfw/iptables_runner.go`)
- Tailscale KB, Enabling HTTPS: https://tailscale.com/kb/1153/enabling-https
- Tailscale KB, Tags: https://tailscale.com/kb/1068/tags
- Tailscale KB, Grants: https://tailscale.com/kb/1324/grants
- Tailscale docs, Grants syntax: https://tailscale.com/docs/reference/syntax/grants
- Tailscale KB, Application capabilities: https://tailscale.com/kb/1537/grants-syntax
- Tailscale KB, Policy syntax: https://tailscale.com/kb/1337/policy-syntax
- Tailscale KB, Key expiry: https://tailscale.com/kb/1028/key-expiry
- Tailscale docs, Seamless key renewal: https://tailscale.com/docs/features/seamless-key-renewal
- Tailscale docs, IP and DNS addresses: https://tailscale.com/docs/concepts/ip-and-dns-addresses
- Tailscale KB, tsnet: https://tailscale.com/kb/1244/tsnet
- Tailscale KB, Tailnet Lock: https://tailscale.com/kb/1226/tailnet-lock
- Tailscale KB, macOS variants: https://tailscale.com/kb/1065/macos-variants
- Tailscale KB, Connection types: https://tailscale.com/kb/1257/connection-types
- WireGuard protocol: https://www.wireguard.com/protocol/ and cryptokey routing: https://www.wireguard.com/
- Let's Encrypt, CT logs: https://letsencrypt.org/docs/ct-logs/
- Let's Encrypt, From 90 to 45 days: https://letsencrypt.org/2025/12/02/from-90-to-45/
- RFC 6962, Certificate Transparency: https://www.rfc-editor.org/rfc/rfc6962
- Go, `net.Listen`: https://pkg.go.dev/net#Listen
- Prior findings in this repo: [hub-transport.md](hub-transport.md), [cross-machine-transport.md](cross-machine-transport.md)
