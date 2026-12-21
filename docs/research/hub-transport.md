# Hub transport: long-poll or SSE — findings

**Ticket:** issue #15 (map: issue #11) · **Stage:** research · **Date:** 2026-12-21.
**Question:** For a hub on an always-on Pi (linux/arm64) that clients (a macOS laptop and the Pi itself) reach over the tailnet, which per-Mailbox delivery transport fits better: HTTP long-poll or Server-Sent Events (SSE)?
**Fixed context:** clients always dial out; the hub never connects back (ADR 0004). Delivery is at-least-once with explicit ack and dedup by message id. Each Mailbox is durable and file-backed on the hub.

This note reports facts and trade-offs. It does not pick one; that belongs to the later grilling ticket (issue #19).

## Method and limits

- Go: read `go doc` and the standard library source of the local toolchain, go1.27.3 (`net/http/server.go`, `net/dial.go`, `net/tcpsockopt_*.go`, `runtime/sys_darwin_arm64.s`, `time/time.go`).
- Linux: kernel `ip-sysctl` and `nf_conntrack-sysctl` docs, and `net/ipv4/tcp_timer.c` at torvalds/linux `64d0b2eb87`.
- Tailscale: `wgengine/magicsock/{magicsock,endpoint}.go` at tailscale/tailscale `3b4da2449c`, the KB page on connection types, and the first-party "How NAT traversal works" post.
- SSE: the WHATWG HTML Living Standard, §9.2 Server-sent events.
- Apple: the `mach_absolute_time` / `mach_continuous_time` reference pages, QA1340 (sleep and wake notifications), "Avoiding Common Networking Mistakes", and an Apple DTS answer on the Developer Forums.
- Ran a throwaway benchmark on macOS arm64 (described in [§5](#5-how-gos-nethttp-holds-many-open-requests)). The code is not committed, because a `package main` under `docs/` would be built by `scripts/check`'s `go vet ./...`.
- **Not tested:** a real Mac sleep, a real Pi, or a real tailnet path. Statements about those combine the sources above. Inferences are labelled.

## Shared ground: what both transports are on the wire

From the server's side, both are a single HTTP GET that the handler holds open. Long-poll answers once, with a batch or empty after a wait, and then the client asks again. SSE answers with `Content-Type: text/event-stream` and keeps writing events. In Go, both run the same `conn.serve` path. Over plain HTTP on the tailnet (no TLS), the server speaks HTTP/1.1 unless `Server.Protocols` enables unencrypted HTTP/2 (`go doc net/http.Server.Protocols`). So each held request is one TCP connection. The ack is a separate request in both designs, because an SSE stream runs only from server to client (WHATWG §9.2) and a long-poll response is already finished when the client acts on it.

## 1. A client killed mid-wait

**What the server sees, and how fast.** For a request with no body, `conn.serve` starts `connReader.startBackgroundRead()` before calling the handler (`net/http/server.go` line 2146). The background read blocks on a 1-byte `Read`. When the read returns an error, `handleReadErrorLocked` calls `conn.cancelCtx()` (`server.go:745-817`). `Request.Context` documents that, for server requests, "the context is canceled when the client's connection closes" (`go doc net/http.Request.Context`). When a process is killed, its kernel closes the socket and sends a FIN, or an RST if unread data is still queued. Either one ends the hub's read at once.

- **Measured here (loopback, macOS arm64):** the handler's `ctx.Done()` fired 1–11 ms after `SIGKILL` for a held long-poll and 2–3 ms for a held SSE stream, with 0, 100 or 1000 other held requests.
- **The two transports behave the same here.** Detection comes from the connection, not from the transport.

**Is an un-acked message safe?** Yes for both, but only if the hub treats the ack as the sole proof of delivery:

- A successful write proves nothing. `ResponseController.SetWriteDeadline` says writes "may succeed if the data has been buffered" (`go doc`), and the kernel accepts bytes into the send buffer whether or not the peer is alive.
- **Long-poll:** if the client dies after the hub wrote a batch but before it acked, nothing advances. The next poll, from the same or a restarted client, says `after=<last acked id>` and gets the same messages again. Dedup by id absorbs the repeat. The hub needs no per-delivery state.
- **SSE:** the same is true if the hub sends from the acked cursor on every (re)connect. On a live stream, though, the hub must remember what it has already written, so it doesn't resend on that stream, and must decide when an un-acked event counts as lost while the stream still looks healthy. That is a redelivery timer or a resend-on-reconnect rule: per-stream state that long-poll doesn't have.

## 2. A Mac that sleeps and wakes

**What sleep does.** Apple DTS: "When the system sleeps, the main CPU stops running, meaning that all code on the device stops executing … during sleep the whole CPU is stopped, including the kernel" (Developer Forums thread 814079). Power Management gives registered apps up to 30 s to acknowledge `kIOMessageSystemWillSleep` (QA1340). Nothing in the HTTP stack closes sockets on sleep. Inference: the hub gets no FIN, so every held connection from the Mac becomes **half-open** from the hub's side.

**Go timers stop while the Mac sleeps.** On darwin/arm64, Go's monotonic clock reads `mach_absolute_time` (`runtime/sys_darwin_arm64.s`, `nanotime_trampoline`). Apple's reference says that clock "does not increment while the system is asleep", unlike `mach_continuous_time`. The `time` package warns that "on some systems the monotonic clock will stop if the computer goes to sleep" (`time/time.go`). Inference: a client-side timeout started before sleep resumes counting after wake, with the time it had left. The sleep itself doesn't use up the timer.

**Does the connection survive?** The Mac's tailnet address is stable, and inside WireGuard no middlebox tracks the TCP flow (see §3). So whether the connection survives depends only on whether the **hub** gave up on it during the sleep:

| Hub state during the sleep | Long-poll | SSE with 15 s heartbeats |
|---|---|---|
| What the hub's socket is doing | Idle until the poll wait ends. Then it writes one response, finishes the request and frees the handler. | Writes a heartbeat every 15 s into a socket the peer never acks. |
| Which Linux timer kills it | Idle socket: keepalive. Go turns it on for accepted connections with 15 s idle, 15 s interval and 9 probes (`net/dial.go` `defaultTCPKeepAlive*`; `ListenConfig.KeepAlive` zero means enabled). That is ~150 s. After the poll ends, it is `Server.IdleTimeout`, if set. | Unacked data exists, so keepalive is skipped: `tcp_keepalive_timer` returns early `if (tp->packets_out \|\| !tcp_write_queue_empty(sk))` (`tcp_timer.c:823`). Retransmission governs instead: `tcp_retries2=15` gives "a hypothetical timeout of 924.6 seconds and is a lower bound" (ip-sysctl). |
| How long the hub holds a goroutine pair for a sleeping Mac | At most the poll wait, e.g. 25–30 s. | ≥ ~15.4 min per stream, unless `TCP_USER_TIMEOUT` is set (exposed as `syscall.TCP_USER_TIMEOUT` on linux/arm64, settable through `ListenConfig.Control` or `SyscallConn`) or the hub enforces an app-level ack or ping deadline. |

`WriteTimeout` and `SetWriteDeadline` do not shorten the SSE case. Heartbeat writes go into the send buffer and succeed, as above.

**Detection and reconnect after wake (client side):**

- **Long-poll:** if the hub already closed or reset the connection, the client's next packet (a keepalive probe or a new request) draws an RST. RFC 9293 §3.5.2 says a reset is sent in response to any segment for a connection that does not exist. If the hub still holds the request, the poll simply finishes. In the worst case the client waits out the rest of its own request timeout (`http.Client.Timeout` "includes … reading the response body") and then reconnects. Detection after wake is bounded by the poll timeout minus the time that had elapsed before sleep.
- **SSE:** the Go client cannot set `http.Client.Timeout`, because that would cut the stream. It needs its own watchdog: if no event or heartbeat arrives within k × the heartbeat interval, reconnect. WHATWG adds that a browser user agent "might wait for the operating system to announce that the network connection has returned before retrying" (§9.2.3). A Go client gets no such behaviour for free. With the watchdog, detection after wake is bounded by k × the heartbeat interval.
- Tailscale on the Mac also has to get a path back after wake. "All connections start as relayed through a DERP server, and Tailscale then tries to upgrade them to a direct connection" (KB 1257). Both transports pay this in the first request after wake.

## 3. Tailnet and NAT idle timeouts, and the keepalives needed

- **No NAT state for the TCP flow.** The hub connection is TCP inside WireGuard. NATs and firewalls on the path only see Tailscale's outer UDP. Tailscale's post: "a common value for UDP is 30 seconds", after which "the firewall forgets the session" (How NAT traversal works). `magicsock.go` notes "UDP NAT mappings typically expire at 30 seconds".
- **Tailscale keeps the path alive only while the session is active.** `heartbeatInterval = 3 * time.Second` pings the best UDP address, and `sessionActiveTimeout = 45 * time.Second` is "the idle time at which we stop doing STUN queries to keep NAT mappings alive". After that, `heartbeat()` logs "ending heartbeats for idle session" (`magicsock.go:4377-4413`, `endpoint.go:872-946`). Inference: an idle TCP flow survives this, because the next packet in either direction goes through DERP first (KB 1257) while magicsock rediscovers a direct path. No packet is lost to an expired mapping. The only cost is first-packet latency over DERP.
- **Conntrack on the Pi**, if netfilter tracks `tailscale0`: `nf_conntrack_tcp_timeout_established` defaults to 432000 s, 5 days (kernel docs). That is no concern for either transport.
- **What each transport needs:**
  - Long-poll needs **no app keepalive**. Every request is bounded by its wait, so the connection is never idle longer than the wait plus one RTT. A wait below ~25–30 s keeps magicsock's session active, so there are no DERP round trips between polls (inference from the 45 s constant).
  - SSE needs **a heartbeat in practice**. WHATWG recommends a comment line "every 15 seconds or so" against proxies that drop idle connections (§9.2.7), and the client watchdog in §2 needs something to watch. On a direct tailnet path with no proxy, the heartbeat is there for liveness detection, not for NAT. As §2 shows, it **hurts** hub-side detection of a vanished peer unless `TCP_USER_TIMEOUT` is set.
  - With neither transport is Go's default TCP keepalive (15 s/15 s/9) enough to detect a sleeping Mac quickly. It bounds the hub's idle sockets at ~150 s, and does nothing once unacked data is queued.

## 4. Reconnect and resume with explicit ack

**SSE's built-in resume.** The `id:` field sets the "last event ID buffer". The event source's last event ID string updates only when the event is **dispatched** (§9.2.6). On reconnect the user agent sends it as `Last-Event-ID` (§9.2.3, §9.2.4). `retry:` sets the reconnection delay, whose default is "implementation-defined … probably in the region of a few seconds" (§9.2.2). A 204 response stops reconnection (§9.2.1). A non-200 status or the wrong content type "fail the connection", with no retry (§9.2.2-§9.2.3).

**Why it doesn't match explicit ack.**

- `Last-Event-ID` means "received and dispatched", not "acked". A message the client received but crashed before handling comes after `Last-Event-ID` and before the acked cursor. Resuming from `Last-Event-ID` would skip it, so the hub must resume from the **acked** cursor and can treat `Last-Event-ID` at most as a hint.
- Our clients are Go programs, not browsers. The `EventSource` machinery (`retry:`, automatic reconnect, `Last-Event-ID` kept in memory) doesn't exist unless we write it. A restarted client process has no in-memory `Last-Event-ID` anyway, so the durable cursor must come from the hub's ack record or the client's state.
- Net effect: with ack-driven resume, SSE adds a framing format and nothing else for reconnects.

**Long-poll's resume is the cursor.**

- `GET …/mailbox/<agent>?after=<last-acked-id>&wait=25s` returns the messages after the cursor, or an empty batch after the wait.
- The next poll's `after=` can **be** the ack, which folds ack and resume into one request with no hub state per connection. A separate explicit ack call also works, if the hub must know about acks before the next poll (for example, to report read status).
- The resume needs a total order per Mailbox, which an append-only file gives. Dedup by id covers redelivery after a crash between receipt and ack.
- Cost: one round trip between batches, about 3 ms on the direct tailnet path measured in [cross-machine-transport.md](cross-machine-transport.md). Nothing is lost in the gap, because the Mailbox is durable.

## 5. How Go's net/http holds many open requests

**Per held request (HTTP/1.1, from source):**

- Two goroutines: `conn.serve`, which runs the handler, plus `connReader.backgroundRead` (`server.go:3604`, `server.go:2146`).
- A 4 KiB `bufio.Reader` and a 4 KiB `bufio.Writer` per connection (`server.go:2055-2056`), plus a `bufferBeforeChunkingSize = 2048` response buffer (`server.go:342`), plus the `Request`/`Header`/`response` objects and one socket file descriptor.
- SSE adds whatever the handler keeps: a ticker, and the event loop's stack.

**Timeouts:**

- `WriteTimeout` "is reset whenever a new request's header is read" and "does not let Handlers make decisions on a per-request basis" (`go doc net/http.Server`). The server applies it as a connection write deadline after the headers are read (`server.go:1042`).
- Long-poll: keep a server-wide `WriteTimeout` above the longest wait, or move it per request with `ResponseController.SetWriteDeadline`.
- SSE: either leave `WriteTimeout` at zero or push the deadline forward before each write. "Setting the write deadline after it has been exceeded will not extend it" (`go doc`).
- SSE must call `Flush`, through `http.Flusher` or `ResponseController.Flush`. `http.TimeoutHandler` "does not support the Hijacker or Flusher interfaces", so it cannot wrap an SSE handler. It can wrap a long-poll handler.
- `ReadHeaderTimeout` is safe for both. Go clears the read deadline when the background read starts (`server.go:742`).

**Measured here (macOS arm64, go1.27.3, loopback; raw TCP clients holding `GET`; server RSS from `ps`, after `runtime.GC()`; three runs at 100):**

| Held requests | Transport | Goroutines | HeapInuse | StackInuse | RSS | RSS over idle (~11.3 MiB) |
|---|---|---|---|---|---|---|
| 0 | either | 2 | ~0.6 MiB | ~0.35 MiB | ~11.3 MiB | — |
| 100 | long-poll | 199–202 | 2.5–2.6 MiB | 1.0–1.1 MiB | 14.5–14.8 MiB | ~3.4 MiB (~35 KiB each) |
| 100 | SSE (15 s heartbeat) | 202 | 2.6–2.9 MiB | 1.4–1.5 MiB | 15.2–15.8 MiB | ~4.2 MiB (~43 KiB each) |
| 1000 | long-poll | ~1980 | 15.4 MiB | 6.3 MiB | 34.6 MiB | ~23 MiB (~24 KiB each) |
| 1000 | SSE | 2002 | 16.3 MiB | 10.3 MiB | 39.8 MiB | ~28 MiB (~29 KiB each) |

**Estimate for the Pi (not measured there):** the per-request structures are the same on linux/arm64 (same word size, same `net/http` code), so 100 held requests should add ~3.5–4.5 MiB to whatever the hub's base RSS is. Expect a hub process of roughly 15–20 MiB before Mailbox caches. Neither transport makes memory a deciding factor at 100 connections. The real difference is how long a held request lives after its client vanishes (§2): long-poll frees it at the end of the wait, while SSE holds it until TCP gives up.

## Trade-off summary

| Criterion | Long-poll | SSE |
|---|---|---|
| Client killed mid-wait | Seen in ms (connection close). Un-acked messages are redelivered on the next poll. | Seen in ms, the same way. Needs per-stream tracking of what was sent but not acked. |
| Mac sleep: hub resource held | ≤ poll wait | ≥ ~15.4 min with heartbeats, unless `TCP_USER_TIMEOUT` or an app-level deadline |
| Mac wake: client detection | ≤ remaining client request timeout (Go timers pause during sleep) | ≤ watchdog window (k × heartbeat). The client must write the watchdog. |
| Keepalives needed | None at app level. A wait below ~25 s also keeps Tailscale's path warm. | A heartbeat for the client watchdog. On the hub it delays dead-peer detection. |
| Resume with explicit ack | A cursor in the request; the next poll can carry the ack. The hub keeps no per-connection state. | `Last-Event-ID` is "dispatched", not "acked". The hub must resume from the acked cursor anyway. |
| Latency per batch | +1 RTT (~3 ms direct) between batches | Push, 0 RTT |
| Go server code | One handler under any timeout middleware | Flush, deadline extension, no `TimeoutHandler`, a heartbeat loop |
| Memory at 100 | ~35 KiB per request | ~43 KiB per request |
| Requests | One every wait period per Mailbox, plus acks | One stream, plus acks |

## Constraints that would decide it

1. **Required push latency.** If a message must reach an idle Mailbox in well under one tailnet RTT after the previous batch, or the message rate is high enough that one poll per batch matters, SSE gains. At an agent-turn timescale, long-poll's extra ~3 ms is noise.
2. **The bound on how long the hub may hold a dead client's request.** If held requests must be freed within about a minute of a Mac sleeping, long-poll gives that by design. SSE needs `TCP_USER_TIMEOUT` (Linux-only socket tuning) or an app-level ack or ping deadline.
3. **How much per-connection state the hub may keep.** The "the hub is only a Mailbox" rule (map #11) favours a design where the request carries the cursor. SSE needs in-flight tracking per stream.
4. **Whether any client will be a browser or EventSource-based UI** (TUI v0 is a terminal UI, so not today). Only then does SSE's built-in reconnect and `Last-Event-ID` behaviour come for free.
5. **Whether a proxy will sit in the path** (for example Tailscale Serve, or a reverse proxy later). Whether it buffers streaming responses was not verified here. WHATWG and `http.Flusher` both warn that proxies may buffer (§9.2.7; `go doc net/http.Flusher`). That would hurt SSE and not long-poll.
6. **Whether "subscribe, then ack" during the SSH-relay period** (map #11, "Not yet specified") must share one client loop with the hub. A cursor-poll loop maps directly onto today's `recado outbox --follow --after <cursor>`, which is also a cursor-based follow.

## Sources

- Go standard library, go1.27.3: `go doc net/http.Server`, `net/http.Request.Context`, `net/http.ResponseController`, `net/http.TimeoutHandler`, `net/http.Client`, `net/http.Flusher`, `net.KeepAliveConfig`, `net.Dialer`, `net.ListenConfig`. Source files `net/http/server.go`, `net/dial.go`, `runtime/sys_darwin_arm64.s`, `time/time.go`, `syscall/zerrors_linux_arm64.go`. https://pkg.go.dev/net/http
- WHATWG HTML Living Standard, §9.2 Server-sent events: https://html.spec.whatwg.org/multipage/server-sent-events.html
- Linux kernel, IP sysctl: https://www.kernel.org/doc/html/latest/networking/ip-sysctl.html
- Linux kernel, netfilter conntrack sysctl: https://docs.kernel.org/networking/nf_conntrack-sysctl.html
- Linux `net/ipv4/tcp_timer.c` at `64d0b2eb87`: https://github.com/torvalds/linux/blob/master/net/ipv4/tcp_timer.c
- RFC 9293, Transmission Control Protocol, §3.5.2: https://www.rfc-editor.org/rfc/rfc9293#section-3.5.2
- Tailscale `wgengine/magicsock` at `3b4da2449c`: https://github.com/tailscale/tailscale/tree/main/wgengine/magicsock
- Tailscale KB, Connection types: https://tailscale.com/kb/1257/connection-types
- Tailscale, How NAT traversal works: https://tailscale.com/blog/how-nat-traversal-works
- Apple, `mach_absolute_time`: https://developer.apple.com/documentation/kernel/1462446-mach_absolute_time
- Apple, `mach_continuous_time`: https://developer.apple.com/documentation/kernel/1646199-mach_continuous_time
- Apple, Technical Q&A QA1340: https://developer.apple.com/library/archive/qa/qa1340/_index.html
- Apple, Avoiding Common Networking Mistakes: https://developer.apple.com/library/content/documentation/NetworkingInternetWeb/Conceptual/NetworkingOverview/CommonPitfalls/CommonPitfalls.html
- Apple Developer Forums, DTS answer on sleep (thread 814079): https://developer.apple.com/forums/thread/814079
