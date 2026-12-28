# Cross-machine transport — findings

**Work item:** `transport-options` · **Stage:** research · **Repo state:** `226b553` (read-only; only research docs added).
**Date:** 2026-12-15.
**Question:** What is the best way for recado (Go, macOS/Linux) to deliver messages both ways on any macOS/Linux pair so a Manager on one machine can run Subagents on another and hear back as reliably as local ones?
**Observed failure (2026-12-15):** a Manager on the Mac launched Subagents on `rpi`; replies sat in the `rpi` Outbox because the Manager never sent to `rpi` through recado, so no relay ran; the owner polled `recado relay rpi` every 30s by hand.
**Constraints:** the owner rejects a launchd/systemd daemon; ssh (alias `vieitesrpi`) and Tailscale already exist; no new always-on service unless it is the only sound option, in which case say why ADR 0001 should change.

## Method and limits

- Read the `research` and `why` skills, `AGENTS.md`, `GLOSSARY.md`, ADRs `0001`–`0004` in full and the titles/headers of `0005`–`0009` (`docs/adr/`), the transport/relay/delivery code (`internal/relay/`, `internal/deliver/`, `internal/machine/`, `internal/addr/`, `internal/store/outbox.go`, `cmd/recado/{hook,send,outbox,relay}.go`), and the sibling Rex research in [rex-cross-machine.md](rex-cross-machine.md).
- Fetched primary docs to `/tmp` and read them locally: OpenSSH `ssh_config(5)`/`sshd_config(5)` (and confirmed effective defaults with `ssh -G`), Tailscale docs for SSH, connection types, firewall ports, Serve, MagicDNS, ACLs and tsnet, iroh docs.rs and iroh-ffi README, NATS about page, and the sibling Rex document's cited vendor docs.
- Observed live on this Mac and `vieitesrpi`: `ssh -G vieitesrpi`; three timed `ssh -o BatchMode=yes vieitesrpi true` connections; `tailscale ping -c 3 vieitesrpi`; `tailscale status`; `rex hosts check`; `rex hosts list --json`; `rex server status`; `rex --help`, `rex forward new --help`, `rex run --help`.
- **No end-to-end delivery benchmark was run against a live remote subagent** (no code changed, no test messages sent). Latency numbers from code timers and measured RTT/handshake are labelled `(estimate, reasoned)`; measured values are labelled "measured here". Every claim below is either sourced or marked as an estimate/inference.

## What happens today, and why the 2026-12-15 failure happened

**Record (`why` check).** Commit `7ca3c07` (2026-10-29) introduced `machine registry with ssh, docker and podman routes, outbox and relay for return messages`; no PR record was found for it (`gh pr list --state merged --search 7ca3c07 --limit 5 --json number,title,mergeCommit` → `[]`). Commit `71a8f88` (2026-11-16, `docs: replace the design doc with a glossary and ADRs`) recorded the rationale in ADR 0001 and ADR 0004:

- ADR 0001: “recado runs no long-lived service of its own… the relay lives only while a local agent that sent to a remote machine is still alive.” A daemon “must be installed, started, upgraded and kept alive on every machine, including containers and machines reached only over SSH, and a dead daemon silently stops all delivery.”
- ADR 0004: only the side that knows the machine runs commands (“`ssh`, `docker exec`, `podman exec`”); “The remote side never connects back: a reply addressed upstream is appended to its outbox, and a relay on the sending machine pulls it over the same transport and delivers it locally.” The relay exists “only on the side that configured the machine, one per remote machine”, and “agents never choose a route”.
- Follow-ups: `564bdb4` moved return-relay enrollment into the agent-facing send operation (`internal/relay/send.go`); `2c4669d` shared the outbox stream protocol; `f814775` moved return-route checks into the relay. `440d4aa` named Rex listing fields after the registry.

**Why the failure is in the trigger, not the transport.** Today `Sender.Send`/`Sender.Reply` call `enroll` only after a successful delivery, and only when `to` is neither local nor upstream (`!to.IsLocal() && !to.Upstream`, `internal/relay/send.go:31-47`). That call records `from.Agent` in `relay/<machine>.senders` and starts `recado relay <machine>` if its lock is free (`internal/relay/send.go:31-47,50-62`). `recado relay` runs `recado outbox --follow --host <os.Hostname()> --after <cursor> --json` through the configured command prefix (`internal/relay/relay.go:227-240`), validates each envelope (`deliverOutbox` requires `From` local, `To.Upstream`, and `To.Machine == host`, `relay.go:263-277`), delivers it into the local mailbox, and persists a byte cursor. It stops once the outbox is caught up and none of the recorded senders is live (`relay.go:155-195,197-225`).

The session-start hook does register the Manager as a local agent (`internal/deliver/hook.go:46-62`), but `cmd/recado/hook.go:80` builds `deliver.Service{Store: st, Harnesses: a.Harnesses}` **without `Machines`**, and neither the hook nor any command enrolls the Manager for a machine until a local send to that machine succeeds. Therefore:

1. Manager starts on the Mac; no relay starts for `rpi`.
2. Manager launches Subagents on `rpi` over ssh (not by `recado send rpi/<agent>`); no `Sender.enroll` happens on the Mac.
3. Subagents reply to their upstream sender (`recado+upstream://Mac.home/<id>`); `Deliver` appends each reply to `rpi`'s Outbox (`internal/deliver/deliver.go:39-46`; `internal/store/outbox.go:14-26`). Since `to.Upstream` is true, `enroll` would also skip enrollment (`send.go:36`), and no Mac relay exists anyway.
4. The owner runs `recado relay rpi` by hand: it pulls what is already in the Outbox, then `liveSenders` sees no live recorded sender (the Manager never sent through recado) and exits. The owner must rerun it to catch new replies; hence the 30-second manual poll.

A side observation to verify in the build stage: in this tree, a non-local `RECADO_ADDR` is rejected by the hook as an agent identity (`machines not supported yet`, `cmd/recado/hook.go:101`), and an upstream send requires a local sender (`internal/deliver/deliver.go:40-43`). Upstream addresses belong on the reply target (`from` in the delivered message / management prompt), not on the remote subagent's own local identity; if the observed launch really assigned `recado+upstream://Mac.home/<id>` as the subagent's own `RECADO_ADDR`, that wiring needs separate checking. This does not change the transport conclusion: the Mac had no relay because no local send ever triggered one.

**Measured environment facts.** `ssh -G -o BatchMode=yes vieitesrpi` shows `controlmaster false`, `controlpersist no`, `serveraliveinterval 0`, `serveralivecountmax 3`, `connecttimeout none`, `stricthostkeychecking ask`, `streamlocalbindunlink no`, `exitonforwardfailure no`. Three `ssh -o BatchMode=yes vieitesrpi true` runs took `real 0.15s`, `0.14s`, `0.14s`. `tailscale ping -c 3 vieitesrpi` reported a direct path at 3ms (`via 10.0.0.69:41641`); `tailscale status` shows `macbook-air` sliding direct to `10.0.0.65:41641` and `vieitesrpi` on Tailscale. `rex hosts check` reports `rpi reachable https://vieitesrpi.burro-ph.ts.net`.

## Options compared

### (a) ssh as today + relay auto-started whenever a remote Upstream exists / a local agent is addressed from remote

**Latency to first delivery.**
When a relay is already connected: remote send writes the envelope under flock (`internal/store/outbox.go:14-26`), `outbox --follow` checks the file on a 200ms timer (`cmd/recado/outbox.go:27-40`), sends a JSON line over the ssh stream, and the local relay appends to the local mailbox and lets the local harness push as usual. That is about **<= ~200ms poll + network RTT + local delivery**, plus the same harness turn latency as a local message (`internal/deliver/deliver.go:76,126`; ADR 0002/0003/0005/0007/0008), so **(estimate, reasoned)** ~0.2–0.5s before the recipient harness sees it, plus turn latency. On session start, cold relay startup adds one ssh handshake (**measured here: 0.14–0.15s**) and up to one 200ms poll; after a drop, relay retry backoff starts at 200ms and caps at 5s (`relay.go:157-192`), then reconnect handshake + poll, while the Outbox and `--after` cursor make catch-up lossless. Not end-to-end benchmarked.

**What must run where.**
Mac/Manager side: a live local harness agent plus one `recado relay <machine>` detached child per configured machine (spawned with `Setsid`, `internal/relay/send.go:50-62`), which runs ssh and remote `recado outbox --follow`. Remote side: `sshd` and `recado` on PATH; no remote daemon; the remote `recado outbox --follow` process exists only as long as the relay's ssh stream. Docker/podman `exec` routes use the same relay without ssh (`internal/machine/registry.go:34-39`). Source: code above.

**Setup on a fresh machine.**
On the remote: install `sshd` and `recado` on PATH, make key/agent authentication work, and accept the host key once. On the Manager: install `recado` and add `recado machine add rpi ssh vieitesrpi` (or docker/podman target). Current default ssh kind is `ssh -o BatchMode=yes -o ConnectTimeout=10 -o ServerAliveInterval=15 -o ServerAliveCountMax=3 TARGET` (`SSHOptions()`, `internal/machine/registry.go:37-51`); `BatchMode=yes` disables password and host-key confirmation prompts (`ssh_config(5)` `BatchMode`), while default `StrictHostKeyChecking=ask` requires user confirmation for an unknown host (`ssh_config(5)`; `ssh -G` measured `ask`), so a first-ever host key acceptance is a one-time manual step unless `accept-new` is chosen. No Tailscale requirement; works on any macOS/Linux pair with ssh.

**Failure modes.**
- **Sleep:** if the Mac sleeps, its relay/ssh connection drops; on wake the detached relay process retries through the backoff loop (<=5s wait) and resumes from the cursor; if the process was killed, the next session-start enrollment restarts it. If the remote sleeps, ssh connects fail and are logged/retried; `rpi` keeps the Outbox durably; replies arrive after wake. (Inference from `relay.go:155-195` and ADR 0001; sleep itself not exercised.)
- **Network drop:** retries with 200ms–5s backoff (`relay.go:183-192`). However, current ssh defaults have `ServerAliveInterval 0` and `ConnectTimeout none` (measured `ssh -G`), so a half-open connection can stall until OS TCP timeout before the loop notices; adding `ServerAliveInterval=15`, `ServerAliveCountMax=3` (ssh disconnects after ~45s per `ssh_config(5)` lines 1968-1999) and `ConnectTimeout=10` bounds this (estimate based on man pages). The outbox is append-only and the cursor is saved after delivery; deliveries are deduplicated/replay-safe (`internal/relay/relay.go` and tests `cmd/recado/relay_test.go`).
- **ssh password prompt:** `BatchMode=yes` makes ssh fail rather than prompt (`ssh_config(5)` lines 376-380). The failure is logged to `relay/<machine>.log` and retried; it never hangs on a prompt. A fresh host with an unknown key also fails under `ask` + BatchMode until accepted once. Unbounded `.log` growth while a machine stays unreachable is possible (code: one line appended per failed pull; estimate; cap/rotate if desired).

**Security.**
Uses ssh host-key verification and user key/agent authentication; no new listening port. The remote command is fixed as `prefix + "recado" + args` (`internal/deliver/remote.go:21-37`), and `deliverOutbox` validates `From` local, `To.Upstream`, and `To.Machine == os.Hostname()` (`relay.go:263-277`). The remote account already has the authority its ssh login grants; recado adds no new secret. Local state stays under the per-user recado root. Tailscale, if present, only carries ssh; it is not required. Source: code and ssh docs.

**ADR fit.**
- ADR 0001: keeps “no long-lived service of its own”; the relay is still a short-lived process tied to a live local agent. The phrase “a local agent that sent to a remote machine” must be generalized because the Manager may only have launched work there over ssh.
- ADR 0004: preserves “only the side that knows the machine runs commands” and “the remote side never connects back; outbox is pulled over the same transport”. Only “a relay on the sending machine” needs to become “the machine that configured the remote machine”, plus explicit session-start startup. Existing ssh/docker/podman routes stay valid.
- ADR 0002/0003/0005/0007/0008/0009: unchanged; delivery/push semantics remain local.

**Verdict:** the only option that already fits the existing architecture and ADR 0001/0004; the observed failure is a missing relay trigger and missing `Machines` in the hook, not a transport limit.

### (b1) ssh ControlMaster / ControlPersist (connection reuse)

**Latency to first delivery.**
First connection is unchanged from (a): measured 0.14–0.15s per new ssh connection here, plus the same 200ms outbox poll. Once a master exists, additional `recado` commands to the same machine skip TCP/SSH setup (ssh_config(5) ControlMaster: sharing multiple sessions over one network connection), reducing command overhead to ~RTT (measured Tailscale ping 3ms; **estimate, reasoned** a few ms–tens of ms per new command). A relay's long-lived `outbox --follow` stream already stays open, so ControlMaster does not speed the return path or fix the observed no-relay failure.

**What must run where.**
A local ssh master process per target (`ControlMaster` + `ControlPath`; `ControlPersist yes` keeps it in the background after the first client closes, `ssh_config(5)` lines 783-795); remote `sshd` only; the recado relay still runs as in (a).

**Setup on a fresh machine.**
Same remote sshd/recado/key setup as (a), plus ~/.ssh/config lines for `ControlMaster`, `ControlPath`, and a bounded `ControlPersist` (or an explicit `ssh -O exit`); local control-socket directory permissions; stale socket cleanup after crashes. Source: ssh_config(5) ControlMaster/ControlPath/ControlPersist.

**Failure modes.**
- **Sleep / network drop:** the master and all multiplexed sessions die; the next command or relay reconnect pays a full handshake (0.14–0.15s measured + backoff) and must recreate the socket. If `ControlPersist` is indefinite, a background master outlives the local agent.
- **Password prompt:** if `BatchMode=yes` is kept, authentication fails without prompting (`ssh_config` lines 376-380); a master started interactively once could hold keys, but then setup needs the human.
- **Leak:** indefinite `ControlPersist` is a long-lived process not tied to a live agent, which reads like the daemon ADR 0001 rejects; `ControlPersist` with a short timeout or explicit shutdown avoids the leak but loses reuse.

**Security.**
Same ssh host-key and key authentication; the control socket grants shared authenticated sessions, so its directory/socket permissions must stay user-only (ssh creates it in the user's config path; **estimate/inference** from ssh behavior—verify file modes before relying on it). No new network listener on the Mac.

**ADR fit.**
ADR 0001 tension only if `ControlPersist` outlives the agent; timeout or session-scoped master avoids it. ADR 0004 unchanged. Not needed for the return-path problem; at best an optimization for repeated outbound commands.

**Verdict:** optional ssh optimization, not a transport fix.

### (b2) long-lived `ssh -N -R` unix-socket forwarding

**Latency to first delivery.**
While the tunnel is up, a remote sender writes the envelope to the forwarded Unix socket; ssh carries it to the Mac-side listener, which delivers locally. That is **~RTT + local delivery** (measured Tailscale ping 3ms direct; **estimate, reasoned** well under 100ms on this direct path, and no 200ms poll). Initial tunnel setup costs one ssh handshake (**measured 0.14–0.15s**) plus listener startup; after a drop, ssh itself does not reconnect—a supervisor/retry loop with backoff would be needed (compare relay's 200ms–5s loop), adding up to several seconds after a dead connection is detected.

**What must run where.**
Mac side: an ssh client running `ssh -N -R <remote.sock>:<local.sock>` (the `-R` syntax supports Unix sockets; `ssh_config(5)` RemoteForward), plus a local recado receiver/listener on the local Unix socket that validates and delivers envelopes while the local agent is alive. Remote side: `sshd` (with StreamLocal forwarding enabled; `AllowStreamLocalForwarding` defaults to `yes`, `sshd_config(5)` lines 157-165) and a socket path in the remote user's home; remote `recado send/reply` must connect to that socket to push, and keep an Outbox/retry for when it is missing. This is a new push path, not the current one.

**Setup on a fresh machine.**
More than (a): ssh config must set RemoteForward, `ExitOnForwardFailure=yes` so a failed bind is not silent (`ssh_config(5)` lines 873-889), and `StreamLocalBindUnlink=yes` because the default is `no` and a stale socket otherwise blocks bind (`ssh_config(5)` lines 2061-2075). Remote socket path must be communicated to remote recado (no such setting exists in `machines.toml` today); local listener and socket permissions must be created; sshd may be configured with `AllowStreamLocalForwarding no`, which breaks it. Source: ssh_config(5)/sshd_config(5).

**Failure modes.**
- **Sleep / network drop:** ssh process dies; the remote listener socket remains stale unless `StreamLocalBindUnlink=yes`; open channels fail. Messages are safe only if the remote sender catches the write failure and queues them for a later retry—which requires a retry mechanism or a later poll, or they are lost/stranded. This recreates the current lifecycle problem.
- **Password prompt:** `BatchMode=yes` disables prompting and fails authentication; a new unknown host key fails under `ask`; `ExitOnForwardFailure` only covers bind failures, not auth.
- **Listener absence:** if the Mac-side recado listener/agent is not running, the reverse socket exists but connections fail or are refused; no queue unless remote keeps Outbox and a poller comes back.

**Security.**
Same ssh transport/key auth as (a); the remote socket is owner-only by sshd's default `StreamLocalBindMask` (default 0177, readable/writable by owner only, `ssh_config(5)` lines 2055-2059; `sshd_config` has the same default). Any process running as the remote user can connect to that socket and send envelopes to the Mac listener; the listener must perform the same route/identity validation as `deliverOutbox` (or stronger authentication), otherwise a compromised remote account can inject arbitrary local messages. The reverse socket is a new local-side trusted surface.

**ADR fit.**
ADR 0001 could be kept if tunnel and listener live only while the local agent lives, but it adds two long-lived moving parts. ADR 0004 is directly contradicted: the remote side initiates the data connection back (through the reverse tunnel) and would need its own knowledge of the Mac's route/socket; containers and NAT/NATted targets are precisely the cases ADR 0004 cites for not doing this. The docker/podman command prefixes have no equivalent. Would require an ADR 0004 rewrite.

**Verdict:** reject; more moving parts and protocol changes for a direction ADR 0004 rejects.

### (c) receiving side pushing back over ssh

**Latency to first delivery.**
Remote sends a new `ssh Mac recado ...` command per reply. With a fresh ssh connection, **measured 0.14–0.15s** on this Mac↔rpi path (measured in the forward direction; reverse is **estimate, reasoned** similar on LAN/Tailscale), plus local delivery; with ControlMaster reuse, ms-level added overhead (estimate). If the Mac is asleep or sshd unreachable, there is no delivery until a retry succeeds.

**What must run where.**
Mac side: an ssh server accepting remote connections (macOS Remote Login is off by default; Tailscale's SSH server on macOS requires the open-source `tailscaled` CLI variant, not the App Store/standalone system extension—Tailscale SSH docs, macOS limitations), `recado` and its local state in the remote shell's PATH, plus authorization for the rpi key/identity. Remote side: an ssh client/config, the Mac's address, a route to it, and retry logic if the push fails. No Mac-side relay.

**Setup on a fresh machine.**
Enable and firewall-Limit sshd on the Mac (or install/configure open-source Tailscale + enable `tailscale set --ssh`, with an ACL SSH rule and user mapping), install a key in `~/.ssh/authorized_keys` (or Tailscale ACL), put `recado` and its state directory in the non-interactive ssh environment, configure reverse host alias/known_hosts, and configure rpi to know the Mac's address. On a fresh macOS receiver this is strictly more setup than using ssh outward, and unavailable if the Mac cannot accept inbound ssh. Source: Tailscale SSH docs and ssh defaults.

**Failure modes.**
- **Sleep / offline Mac:** ssh connect is refused/times out; remote recado must catch the error and leave the message in Outbox. Nothing retries unless the remote agent/program loops (a remote daemon/worker, rejected by ADR 0001) or a later command/poll happens; otherwise replies sit forever.
- **Network drop:** same as sleep; open ssh connects fail; need retry/queue.
- **Password prompt:** with `BatchMode=yes` it fails, not hangs; without BatchMode automation can hang on password or host-key prompt. Tailscale SSH's default `check` mode can require interactive re-authentication (`checkPeriod` default 12h; `always` breaks automation per Tailscale SSH docs lines 426-435).
- **Host reachability:** container/hard-NAT targets cannot generally reach the Mac; that is ADR 0004's stated reason.

**Security.**
Opens inbound ssh (or Tailscale SSH) to the Mac; the rpi key/identity can run commands as the Mac user unless constrained in authorized_keys; host authentication and ACLs needed; Tailscale SSH authenticates via tailnet identity and default check mode may prompt; port 22 is claimed only for tailnet traffic per docs. Larger attack surface than the current outbound-only ssh.

**ADR fit.**
Directly violates ADR 0004 (“The remote side never connects back”; “they would need their own registry of how to”). Also conflicts with ADR 0001 if retries need a background process on the receiver/remote. ADR 0002/etc. unaffected. Would require rewriting ADR 0004.

**Verdict:** reject; wrong direction and worse fresh-machine setup.

### (d) HTTP(S) over Tailscale or tsnet

**Latency to first delivery.**
On this network, `tailscale ping -c 3 vieitesrpi` measured direct 3ms. Tailscale states all connections start relayed through DERP, then try to upgrade to direct UDP; if direct fails they stay DERP-relayed (connection-types docs lines 326-338), with lower throughput/higher latency than direct (firewall-ports docs line 321). An HTTP request/response plus local delivery is therefore **direct: tens of ms to ~100ms (estimate, reasoned)**; **cold/first request over DERP: hundreds of ms (estimate, reasoned)** until upgraded; an embedded `tsnet` listener start adds auth/login/device-approval time on a fresh machine (seconds; **estimate, reasoned**; docs lines 370-371 describe auth URL/auth key and approval). No 200ms outbox poll needed if the remote sender POSTs.

**What must run where.**
Two variants:
1. **Native Tailscale:** `tailscaled` on both machines (already a system service on the Mac and rpi; not a recado daemon) plus a recado HTTP listener on the Mac bound only to the tailnet address or behind `tailscale serve`; remote recado HTTP client on the rpi. `tailscale serve` can reverse-proxy to an HTTP service on `http://127.0.0.1` only (Serve docs lines 348-362) and with `-bg` persists across reboot (lines 453-456), which is a long-lived service config.
2. **tsnet embedded in recado:** `tailscale.com/tsnet` adds an embedded userspace TCP/IP Tailscale node inside the Go process (tsnet docs lines 319-324); it needs a state dir, auth key or auth URL and possibly admin device approval (lines 370-371); one Go dependency, no OS Tailscale install required. Either way, the Mac-side listener must be alive while the Manager is alive to accept inbound requests.

**Setup on a fresh machine.**
Install Tailscale and log in on both machines (or embed tsnet and perform auth URL/auth-key/device approval), enable MagicDNS names (MagicDNS enabled by default on newer tailnets; macOS `host`/`nslookup` bypass system DNS and will not resolve MagicDNS names, docs line 333), set ACLs for the chosen port, enable HTTPS certificates/admin HTTPS if using `tailscale serve --https` (Serve docs line 353), run the Mac listener, and tell rpi the Mac's tailnet name/IP plus an application token/ACL restriction. More steps and more external accounts than ssh. Fresh pair without Tailscale can still use ssh (a); HTTP is not self-contained.

**Failure modes.**
- **Sleep / offline Mac:** no route/listener; remote POST fails/times out. Remote must keep the envelope in Outbox and retry; with no recado daemon/poller that requires sender retry or a later pull, so the same reliability gap returns.
- **Network drop:** Tailscale reconnects/reverts to DERP where possible (connection-types docs), but an in-flight HTTP request fails and must be retried; no built-in recado retry/ack beyond the Outbox.
- **Password prompt:** none in the HTTP hop; Tailscale login/device approval can need a browser/auth key on fresh machines, and auth keys/device approvals are an operational concern; `tailscale serve` HTTPS cert issuance needs HTTPS enabled.
- **Tailscale service health:** if `tailscaled` is down or the device is logged out, no route; observed on this Mac a client/server version skew warning (`client 1.104.5 != tailscaled 1.102.1`).

**Security.**
WireGuard end-to-end encryption for all connection types (connection-types docs line 323); DERP relays forward encrypted data only. Tailscale ACLs restrict which devices/users can reach the port; an exposed listener must still authenticate recado messages because recado has no request authentication today—any tailnet device allowed by ACL could POST envelopes unless ACL is locked to the two machines/tags and/or recado adds a token with constant-time compare. `tailscale serve` terminates TLS in tailscaled and restricts to tailnet (Serve docs); tsnet uses node identity but the application must still authorize peers. More applicable security surface than outbound ssh.

**ADR fit.**
ADR 0001: no recado daemon if the HTTP listener runs inside the live harness process/tsnet, but it depends on the existing Tailscale daemon (or `tailscale serve -bg` persistent config) and adds a listener; if using `tailscale serve -bg`, a persistent service config is outside recado's no-daemon model. ADR 0004: remote HTTP push back violates the one-way command model and gives the remote a route to the Mac; alternatively using HTTP as the Manager→remote streaming transport (`outbox --follow` over HTTP) preserves 0004 but still needs the same relay lifecycle fix as (a), plus a new protocol/auth. ADR 0002 etc unaffected. Would require ADR 0004 and likely 0001 clarification.

**Verdict:** technically viable where Tailscale is already deployed, but it adds a listener/protocol/auth and still needs remote retry; not simpler than (a) and cannot be the “any macOS/Linux pair” default without Tailscale.

### (e) riding Rex’s server-to-server link

**Latency to first delivery.**
Rex is already installed and running on both machines here (Mac app server pid 4185 under launchd; rpi `rex login-server` systemd + per-account server + Tailscale Serve; sibling [rex-cross-machine.md](rex-cross-machine.md) §1/§5). `rex -S rpi whoami` works over the Mac's system Tailscale node → rpi Serve; `rex hosts check` says reachable. For `rex forward new -R` over an established server connection, a remote connection to the forwarded socket goes through the Rex server/control connection to the foreground Mac process and then to the local target: latency is roughly the Rex/Tailscale path RTT plus forwarding overhead (**estimate, reasoned**: tens to low hundreds of ms on this tailnet; the 3ms direct tailscale ping is a lower bound; no recado-over-Rex latency was measured). Reconnect after a drop is handled inside `rex forward new` while that process lives (CLI help: it reconnects and carries on with the same blocks; open TCP connections reset). A cold Rex server/session or Tailscale login adds seconds (estimate). Riding `rex run` for delivery is worse/unknown: it opens a terminal block and its `--help` exposes no stdin/streaming stdout, so it is not a drop-in command transport (sibling §6 Option B).

**What must run where.**
Both machines need a persistent Rex server: on the Mac a launchd server (Rex app); on the rpi root `rex login-server` under systemd, an `/etc/rex/accounts.jsonc` mapping Tailscale principal to the OS account, a per-account `rex server`, and (in this environment) Tailscale Serve on 443 to the login server; plus host entries (`rex hosts add`, currently `rpi` reachable from the Mac). For a push path like `rex forward new -R '~/recado.sock':<local.sock>`, the Mac must keep that foreground process and a local recado receiver alive; the rpi connects to the socket; for `rex -S rpi` command use, the remote needs a recado helper or session-based execution because Rex has no clean non-interactive stdin/stdout exec (sibling §6). In other words, a daemon exists on every machine—Rex's, not recado's—and recado still needs its pull/queue lifecycle.

**Setup on a fresh machine.**
Install and run Rex on both ends (Mac app/launchd; Linux login server systemd + accounts file + PAM + Tailscale Serve or SSH listener; sibling §1/§2/§5), enroll Tailscale/accounts or SSH access, add host entry, and match API versions. Observed version skew: Mac `1.0.2-preview.3` API revision 41 vs rpi `0.1.0-snapshot.2671` API revision 24 (sibling §1). Not possible on a fresh macOS/Linux pair without Rex; containers/SSH-only targets do not have it. Much heavier than `recado machine add`.

**Failure modes.**
- **Sleep / network drop:** Rex server survives client disconnects, but the Mac foreground `rex forward new` process and local listener die/sleep; `rex forward new` reconnects if it is still running and the server connection drops (CLI help), resetting open connections; a killed forward leaves orphaned blocks on the server (CLI help). Remote socket writes fail while the process is gone; message must stay in Outbox and be retried—same missing-retry problem as (b2).
- **Rex server down / version skew:** no delivery or missing API; rpi has no host entry back to the Mac (`rex hosts` empty per sibling §3), so remote-initiated delivery cannot work without adding one; closed-source CLI/API is an unstable dependency.
- **Password prompt:** Rex trusts transport identity and has no passwords/tokens of its own (sibling §2); Tailscale sign-in/device policy or SSH login is the auth step; a fresh machine needs browser sign-in or auth key; Tailscale identity/ACL can cut connections.
- **Exec path:** `rex run` side effects (terminal block/window, session state, no stdin field in help); `rex events` carries Rex session/block events, not recado Outbox messages (sibling §4/§6).

**Security.**
Rex trusts how the caller connected: Unix peer credentials, SSH login, or Tailscale identity checked by the login server against `/etc/rex/accounts.jsonc` with PAM (sibling §2; vendor Remote Access quote: “Rex trusts a caller based only on how they connect today”); no Rex passwords/keys. Tailscale Serve provides TLS on the rpi; Mac built-in Tailscale serves HTTPS with tags. Plain HTTP/VPN requires `--allow-anonymous` and grants full access (sibling §2), so reject that mode. Device policy can disable features. Closed-source binary and account/PAM admin surface; Mac and rpi Tailscale endpoints are separate nodes/tags (`macbook-air` system node vs built-in `macbook-air-de-daniel-rex`). Host discovery via MagicDNS; nothing on the network except sshd when using ssh listener.

**ADR fit.**
ADR 0001: directly contrary for a universal transport—recado would delegate its daemon requirement to Rex and require it on every machine/container; cannot claim “no long-lived service” if delivery dies when Rex is stopped. ADR 0004: `rex -S rpi` is caller-dials-remote and preserves direction, but Rex has no drop-in command/stream protocol and still relies on recado's relay/outbox loop; `rex forward -R` is a reverse data path initiated by the caller's connection (network-wise the server does not dial the Mac unconnected), but it listens on the remote and pushes back through a foreground Mac process, needs route/socket knowledge, and conflicts with ADR 0004's simple outbox-pull intent. ADR 0002/etc unchanged.

**Verdict:** useful only as an optional transport where Rex is already a hard prerequisite; not “any macOS/Linux pair,” adds a third-party daemon/version dependency, and does not remove the relay trigger fix.

### (f) iroh QUIC (and brief NATS rejection)

**Latency to first delivery.**
Iroh establishes QUIC connections over UDP, using relay servers to rendezvous and hole-punch, then attempts direct paths and keeps the relay as fallback (docs.rs iroh crate docs: “direct connectivity using hole punching complemented by relay servers”; connection establishment section: connections are usually established with help of a relay, then direct, and remain relayed if direct fails). First delivery therefore costs endpoint creation + discovery/relay rendezvous + hole punching + QUIC handshake; **estimate, reasoned** 100ms–2s for a cold first connection on LAN/tailnet, faster for a warm direct path (single-digit ms network RTT measured via Tailscale, but iroh is a different stack); if relay-only, higher latency/limited QoS. No live iroh benchmark was run. The crate docs note “By default the number 0 relay servers are used, see RelayMode::Default”, so relay/discovery configuration is required for NAT-to-NAT reachability.

**What must run where.**
An iroh endpoint embedded in the recado process on both machines (or a sidecar), holding a secret key / EndpointId and a listening/relay configuration; the Mac endpoint must be alive inside the local agent/session process to accept streams; the remote needs the Mac's EndpointId plus relay/direct addressing or DNS discovery (docs.rs Address Lookup). Core iroh is Rust; Go support is a community-maintained binding (`iroh-go`, linked from iroh-ffi README) via FFI to Rust; official FFI bindings listed are Python/Swift/Kotlin/Node, not Go. That means a Rust/CGO build and platform binaries for macOS/Linux, plus key storage and relay/DNS configuration—not a drop-in pure-Go transport.

**Setup on a fresh machine.**
Build/ship recado with the iroh FFI binding for each OS/architecture; generate and persist an EndpointId secret key per machine; exchange EndpointIds/addresses; configure relay servers (self-hosted or n0/public) and optionally DNS discovery; open outbound HTTPS to relays; authorize peer EndpointIds in the application; ensure both endpoints are running. A fresh pair without relay/DNS configuration may still connect via direct addresses only on reachable networks (docs.rs says direct addresses can be used without relay). Far more setup than ssh; no universal “any pair” without infrastructure.

**Failure modes.**
- **Sleep / offline Mac:** endpoint disappears; remote connect fails; message must be queued/retried by the application; no queue/ack comes for free. If Mac wakes, endpoint process must be running again.
- **Network drop / NAT:** QUIC connection drops and must reconnect; hole punching can fail on hard NAT and fall back to relay (docs.rs Relay Servers section); relay outage/blocked 443 breaks fallback; UDP may be blocked. No password prompt; key loss changes EndpointId.
- **Fresh setup:** auth is key-based, but relay/DNS config, FFI packaging and application-level allowlist are failure points; logs/observability absent.

**Security.**
TLS/QUIC using each endpoint's SecretKey/PublicKey; peer EndpointId authenticated by TLS, relay servers only forward encrypted traffic and cannot decrypt (docs.rs Encryption/Relay Servers sections), but “it is up to the application to decide if a particular peer is allowed to connect” (docs.rs). Application must maintain an allowlist of trusted EndpointIds and protect the secret key file; relays/DNS see metadata/addresses. No additional daemon is needed inside recado, but external relay/DNS services are part of the trust/reachability path.

**ADR fit.**
ADR 0001: no recado daemon of its own if embedded, but adds Rust FFI dependency, key material, and external relay/DNS infrastructure; not the “nothing to keep running” simple tool. ADR 0004: endpoints listen for and accept connections from peers (and push/stream bidirectionally), requiring every side to have addressing/routing and authorization, contradicting the one-way command prefix/outbox-pull model; would require an ADR 0004 rewrite. Docker/podman command-prefix targets are not covered. ADR 0002/etc unaffected.

**Also considered and rejected: NATS.** NATS’ own about page describes a high-performance messaging system requiring a NATS server/broker (single binary, pub/sub, request/reply, JetStream persistence; “single-threaded I/O loop”, typically <20MB RAM). Adding NATS means running/installing/upgrading another long-lived broker on machines, plus accounts/auth and a Go client; it violates ADR 0001 and still needs a live consumer, so it is strictly heavier than (a).

**Verdict:** promising for a future backend-independent transport, but not for this repo now: FFI packaging, key/relay infrastructure, new protocol and ADR 0004 rewrite outweigh a relay-trigger fix.

## Comparison summary

| Option | First delivery when receiver is live | What must be running | Fresh-pair setup | ADR 0001 | ADR 0004 | Verdict |
| --- | --- | --- | --- | --- | --- | --- |
| (a) ssh + auto relay | up to ~200ms poll + RTT + local push (**estimate**) | live local agent + relay/ssh; remote sshd+recado | key ssh + `machine add` | fits with wording change | fits with wording change | **choose** |
| (b1) ControlMaster | same as (a) on relay path; faster repeat commands (estimate) | ssh master (if persisted) + relay | ssh + config | tension if `ControlPersist` indefinite | unchanged | optional, not a fix |
| (b2) ssh `-N -R` socket | ~RTT + local delivery when tunnel up (**estimate**) | Mac ssh + local listener; remote sshd + sender | more ssh config + listener + path | tension (extra processes) | violates remote-never-connects-back | reject |
| (c) push back over ssh | handshake measured 0.14–0.15s + delivery; fails while Mac asleep | Mac sshd/Tailscale SSH + recado; remote ssh | enable inbound ssh, keys/ACL, rpi route | conflict if retry needs worker | directly violates | reject |
| (d) HTTP(S)/Tailscale/tsnet | ~ms–100ms direct, higher via DERP (**estimate**) | Tailscale daemon/tsnet + Mac HTTP listener + auth | Tailscale login, MagicDNS, ACL/cert, token, listener | listener/persistent Serve tension | violates push-back; streaming variant still needs relay fix | reject as default |
| (e) ride Rex | RTT + Rex hop via forward (**estimate**); exec not drop-in | Rex server daemon both ends + foreground forward/listener | install/login/user accounts/PAM/Tailscale Serve; version match | violates (delegated daemon) | `-S` fits direction but no exec protocol; `-R` push tension | optional only where Rex exists |
| (f) iroh QUIC | first connect relay+hole-punch ~0.1–2s (**estimate**); warm direct low | two endpoints + relay/DNS infrastructure | FFI build, keys, relay/DNS, allowlist | FFI/external infra, no daemon in-process | violates one-way model | reject for now |

## Recommendation (one choice)

**Choose option (a): keep ssh as the only transport, and make the relay start for configured machines at local session start, not only after a local send.** This is the smallest change that makes “Manager launches Subagents over ssh and hears back” work, with no daemon, no new listener, no new protocol, no Tailscale/Rex/NATS/FFI dependency, and it keeps docker/podman command-prefix routes working. The transport already exists and is proven in `internal/relay`; the 2026-12-15 failure was the missing enrollment trigger. Concretely, the build stage should:

1. **Enroll on session start (and machine add).** In `cmd/recado/hook.go` `runHook`, use `a.service()` (so `Machines` is populated; currently line 80 omits it) or otherwise pass the registry, and on `session-start` (after `svc.Hook` registers the agent) enumerate `svc.Machines.List()` and record the live local agent as a sender for every configured machine, starting `recado relay <machine>` if its lock is free. Expose the detached `Setsid` starter from `internal/relay` (currently unexported `start` in `internal/relay/send.go:50-62`) or add an exported helper so `cmd/recado/hook.go` does not duplicate it. If a machine is added while a local session is live, do the same enrollment from `machine add` when `RECADO_ADDR` resolves to a live local agent (or ensure it on the next hook event). Do not change what `Sender.enroll` does for local sends; the new hook path is additive and still leaves the relay only while a live local agent exists (its `liveSenders` check exits when the agent dies).
2. **Keep the one-way pull model.** Remote agents continue appending upstream replies to their Outbox; only the side that configured the machine runs ssh/docker/podman and pulls with `recado outbox --follow --host <hostname> --after <cursor> --json`. No remote listener, no reverse socket, no daemon.
3. **Harden the ssh prefix (default kind).** In `internal/machine/registry.go:36`, keep `BatchMode=yes` and add `ConnectTimeout=10`, `ServerAliveInterval=15`, `ServerAliveCountMax=3` (so initial connect and a dead connection are bounded; ~45s dead-connection detection per `ssh_config(5)`), and update the exact-prefix test in `internal/machine/registry_test.go:274`. Optionally document one-time host-key acceptance (`ssh` once before relying on the relay); do not weaken `StrictHostKeyChecking` without a decision.
4. **Keep failure visible and bounded.** The relay already retries with capped backoff and logs to `relay/<machine>.log`; consider capping/rotating that log if relays run permanently for configured machines. Startup errors from the new hook enrollment should not fail the harness hook itself; report them like a non-fatal relay-start failure (or log and let the next hook retry).
5. **Tests for the build stage.** Add a test that a `session-start` hook with a configured remote machine starts/enrolls a relay without any preceding `recado send`, that a remote upstream reply is delivered while the local agent is live, that the relay exits after the local agent is gone, and that the hook's service includes the machine registry. Do not add code in this research stage.

Why not the others: (b1) does not change the return path and risks a persistent master; (b2) and (c) reverse the direction ADR 0004 deliberately forbids and need new listener/retry protocols; (d) adds a listener, Tailscale account/ACL/cert setup and application auth while still needing retries; (e) makes Rex a daemon dependency and is not available on any pair; (f) needs FFI/Rust, endpoint keys and relay/DNS infrastructure, and NATS needs a broker.

## ADR changes needed

1. **ADR 0001 (`docs/adr/0001-no-daemon.md`)** — replace “the relay lives only while a local agent that sent to a remote machine is still alive” with wording that keeps the no-daemon rule while allowing proactive enrollment: e.g. “the relay lives only while a local agent on the machine that configured a remote machine is still alive; it may be started by the session-start shim for every configured machine, not only by a send.” The daemon rationale paragraph stays unchanged.
2. **ADR 0004 (`docs/adr/0004-return-routes.md`)** — replace “a relay on the sending machine pulls it over the same transport” with “a relay on the machine that configured the remote machine pulls it over the same transport”, and add a sentence: “The relay is started when a local agent session starts for every configured machine (and when a machine is added during a live session), even before any local send, so an agent launched over ssh can reply through the Outbox.” The “remote side never connects back”, container/NAT rationale, one-relay-per-remote-machine rule, and agent-never-chooses-a-route rule are unchanged.
3. **Documentation alongside the ADRs** — update `README.md:127` (“runs while a local agent that sent there is alive” → the configured-machine/session wording). `GLOSSARY.md`'s `Relay` definition (“short-lived process that brings messages back from a remote machine to the agents on this one”) already fits and needs no change.
