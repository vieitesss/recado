# Where completion messages get duplicated

**Ticket:** #14 (map #11) · **Date:** 2026-12-21
**Sources:** recado at `f1e433a`; the owner's dotfiles at `6e361c7` (launcher `subagent/`, skills `agents/skills/{subagents,manager}`, hook config `claude/settings.json`); recado's mailbox receipts and Claude Code session transcripts on the owner's Mac, read in place and not committed.
**Question:** a Manager sees completions twice, once as Stop hook feedback and once as a cross-session message, and builds have sent 2 to 4 `TASK COMPLETE` messages per work item. Which paths deliver a completion to the Manager, in what order, and where would a dedup by message ID fit?

The Manager in every transcript examined runs in Claude Code, so this traces the Claude Code delivery path. Other harnesses (agy, Codex, pi, OpenCode) are mentioned only where their code differs.

## Short answer

- One completion is one `recado send --kind complete`, which makes one envelope with a fresh ULID. recado gets that envelope to the Manager's model through **one of two channels**: a socket push while the Manager is idle (it shows up as "Another Claude session sent a message"), or the Stop hook's hand-over at the end of a busy turn (it shows up as "Stop hook feedback"). A message is claimed before it is handed over, so it takes one channel, not both.
- Across 117 Manager transcripts from the last 21 days, 1,650 distinct completion envelopes reached the model. **No envelope ID reached the model twice through those two channels.** The repeats are **distinct envelopes from the same Subagent**: 72 second-or-later completions over 64 (sender, item) pairs. 60 of them followed a follow-up the Manager sent, which the skills ask for. 12 came with no Manager message in between.
- The one same-ID double delivery found came from a third path. It is not recado's: a Manager-written `Monitor` command that echoed relay output as a task notification, alongside recado's socket push (6 envelopes, one transcript).
- `subagent wait` is a further "done" signal. It reports through its own background-command exit, carries no message ID, and is often the last of the signals to arrive.
- So the answer is "both, mostly the sender": the counts come from the Subagent sending several envelopes. The two channels are a real double path in the code: Stop deliberately hands back a pushed message that no turn prompt confirmed. But the receipts show that path ran for only 6 of 3,220 completions, and the one case checked reached the model once.

## 1. The paths, in firing order

### 1.1 The Subagent sends (dotfiles launcher and prompt)

1. `subagent launch` exports the Manager's address as `RECADO_MANAGER` into the Subagent's shell (`~/dotfiles/subagent/cmd/subagent/launch.go:42`). The address comes from `recado whoami` run by the Manager (`launch.go:199`, `internal/recado/recado.go:18-31`).
2. The prompt names the report route and the exact command to send (`launch.go:550-557`). The command is `recado send "$RECADO_MANAGER" --kind complete --meta item=… [--meta stage=… --meta axis=…] --meta report=…` (`launch.go:563-576`). Each `--meta` value is fixed at launch, and the report path is chosen once per launch (`pickReportPath`, `launch.go:518-547`).
3. The rules appended to every prompt ask for a resend on each follow-up: "After you report, a new prompt from the Manager is a follow-up: apply it, update your report file, and report again" (Stage rules, `~/dotfiles/subagent/internal/catalog/catalog.go:17`; ad-hoc rules, `catalog.go:20`).
4. Both skills tell the Manager the same thing. "Each follow-up earns a fresh `TASK COMPLETE`" (`~/dotfiles/agents/skills/subagents/SKILL.md:58-61`), and a follow-up "answers with a fresh TASK COMPLETE" (`~/dotfiles/agents/skills/manager/SKILL.md:271-273`).
5. Each `recado send` builds a new envelope with a new ULID (`internal/envelope/envelope.go:51-75`, called from `cmd/recado/send.go:106`) and prints the short ID to the sender (`cmd/recado/send.go:159`). A resend is therefore a new message ID, even when the text is the same.

### 1.2 recado delivers (this repo)

Local sender: `recado send` calls `Service.Deliver` (`internal/deliver/deliver.go:40-70`).

Remote sender (a Subagent on another Host): the envelope goes to the remote outbox (`deliver.go:42-50`). The Manager's machine pulls it through the relay and calls the same `Deliver` (`internal/relay/relay.go:356-367`).

Inside `deliverLocked` (`deliver.go:72-111`):

1. **Store.** `Store.Append` writes the envelope to the Manager's mailbox. It already skips an envelope whose ID is in the mailbox, so a retried relay delivery stores nothing new (`internal/store/mailbox.go:113-134`).
2. **Channel A, socket push while idle.** This runs only if the recipient is live and either its harness queues while busy or the agent is idle (`deliver.go:82`). Claude Code reports `QueuesWhileBusy() == false` (`internal/harness/claude.go:42-44`), so a Claude Manager is pushed to only while idle (ADR 0003, `docs/adr/0003-claude-code-idle-only-push.md:6-9`). The stored messages are claimed (`stored → queued`, `mailbox.go:200-203`) and written to the session's messaging socket (`deliver.go:113-122`, `claude.go:198-227`). Claude Code starts a turn whose prompt opens with "Another Claude session sent a message:" followed by the rendered envelope (seen in the transcripts). The socket acknowledges nothing, so recado cannot tell whether Claude Code accepted or discarded a push (`claude.go:188-197`, ADR 0003 lines 3-5).
3. **Busy Manager.** No push; the message stays `stored` (`deliver.go:105-110`).

Hooks installed in the Manager's Claude Code (`~/dotfiles/claude/settings.json:105-120`, the same entries `recado skill setup` writes, `claude.go:112-120`):

4. **`UserPromptSubmit` → `recado hook claude turn-start`.** This marks the agent busy (`deliver.go:206-219`). When the hook input carries a prompt (`claude.go:85-87`), `ReconcileQueued` marks a queued message `read` only if the prompt contains its rendered text. Any other queued message goes back to `stored` (`mailbox.go:352-380`).
5. **Channel B, `Stop` → `recado hook claude turn-end --hold`.** `hold` claims every unread message, stored or queued (`deliver.go:187-204`, `ExcludeRead` at `mailbox.go:187`). It returns them as `{"decision":"block","reason":<rendered messages>}` (`internal/deliver/hook.go:133-150`), which Claude Code shows the model as "Stop hook feedback". It then marks them `read` (`hook.go:97-105`, `mailbox.go:322-350`).

Why Channel B also takes `queued`: commit `6c32162` ("confirm reads from turn prompts and hand back unconfirmed queued mail", 2026-12-15) switched `hold` from `StoredOnly` to `ExcludeRead`. The comment it added says "a queued message no turn prompt confirmed is still owed to the model, so Stop hands it back too" (`internal/deliver/deliver.go:230-231` at `6c32162`; the call is at `deliver.go:196` today). This is the one place in recado where one envelope can go through both channels. It happens when the socket push did start a turn, but nothing marked the message `read` before the next Stop:

- `UserPromptSubmit` did not fire for that turn. Claude Code starts some turns without it (`claude.go:82-84`). Whether socket-started turns are among them is **not established** here: the transcripts do not record successful hook runs.
- Or the prompt the hook got did not contain the rendered text verbatim (`mailbox.go:375`).

Without a prompt in the hook input, every queued message is marked read instead (`mailbox.go:299-320`).

### 1.3 The Manager's other "done" signals (dotfiles)

- **`subagent wait`** runs as a background command (`subagents/SKILL.md:70-78`). It polls and exits with JSON `{window,name,report,reason,…}` (`~/dotfiles/subagent/cmd/subagent/wait.go:30-37`, `wait.go:231-239`). `reason: inbox` means a completion from that Subagent is in the Manager's unread mailbox. `wait` finds it with `recado inbox --peek --as <caller> --json`, matching on sender plus `kind == complete` or `meta.report` (`internal/recado/recado.go:54-90`; `--peek` claims nothing, `cmd/recado/inbox.go:45`). After the Manager has read the message, the unread view no longer shows it, so `wait` waits for the Subagent to be idle for 60 s and exits `reason: idle` (`wait.go:40-43`, `internal/wait/decide.go:83-95`). The Manager gets this exit as a background-command result. It sends no recado message and carries no message ID. Counts in the transcripts: 294 `idle`, 26 `inbox`, 76 `exited`.
- **`recado inbox`** on resume, after compaction, or on a turn the user started (`manager/SKILL.md:29-33`, `subagents/SKILL.md:65-68`). It lists unread messages the Manager may already have seen pushed or handed over, but it claims them, so it is a read, not a second delivery.
- **Ad-hoc watchers.** In one transcript the Manager had started a `Monitor` on the remote relay. Its event text repeated the rendered recado line, ID included, as a task notification while the socket push of the same envelope arrived (Claude Code logged the notification as absorbed mid-turn). Neither skill tells the Manager to do this.

## 2. One completion, step by step

**Manager idle (the common case):** send → `Append` → claim + socket push → Claude Code turn "Another Claude session sent a message" → `UserPromptSubmit` (if it fires) marks it read → the turn ends → Stop finds nothing unread, records the agent idle (`deliver.go:200-203`). One delivery. If `subagent wait` is running, it exits later, usually with `idle`.

**Manager busy:** send → `Append`, left stored → the Manager's current turn ends → Stop claims it and returns it as the block reason → "Stop hook feedback" → marked read. One delivery.

**Stale idle or unconfirmed push:** send → push recorded `queued` → no `UserPromptSubmit` confirmation, or one whose prompt lacks the text → the message stays `queued` or goes back to `stored` → the next Stop hands it over again. That is one delivery if Claude Code discarded the push, and two if it did not. recado cannot tell which (`claude.go:191-197`).

## 3. What the data shows

**Transcripts.** Manager sessions from the last 21 days that mention completions: 117 files. Messages that reached the model, counted by envelope short ID (each message's rendered `(id xxxx)`):

| Measure | Count |
| --- | --- |
| Distinct completion envelopes | 1,650 |
| Same envelope reaching the model twice through socket + Stop | 0 |
| Same envelope also echoed by a Manager-made `Monitor` | 6 (one transcript) |
| (sender, item) pairs with 1 / 2 / 3 / 4 completions | 1,514 / 57 / 6 / 1 |
| Second-or-later completions with no Manager message to that sender in between | 12 of 72 |

How the 12 unprompted repeats happened, from the cases opened:

- The Subagent re-sent to fix its first message. In one case the second text ended "(report path corrected)", from a single turn in the Subagent's own transcript.
- The Subagent sent two completions for two parts of one follow-up, 33 s apart.
- Some may be follow-ups sent by a route this scan does not see, such as typing in the Subagent's window. They are counted as unprompted anyway.

**Mailbox receipts.** recado writes one receipt per state change (`mailbox.go:521-563`). Over all local mailboxes, the 3,220 completion envelopes with receipts break down as:

| Receipt sequence | Count |
| --- | --- |
| `queued > read` | 3,209 |
| `queued` (never confirmed) | 5 |
| `queued > stored > queued > read` and longer | 6 |

The newest case of the longer sequence is from 2026-12-16, after `6c32162`. It was pushed twice, sent back to stored twice, then handed over and marked read in the same instant. The Manager's transcript shows that envelope **once**, as Stop hook feedback. The two pushes left no trace in the transcript, so this case lost the pushes, not doubled them. The older five predate `6c32162` and come from the earlier release-on-failed-push logic.

## 4. Where a dedup by message ID could sit, and what ID each point has

| Point | Code | ID available | What it could catch |
| --- | --- | --- | --- |
| Subagent before `recado send` | `launch.go:573-576` (command in prompt) | none yet: the ULID is minted inside `send` (`envelope.go:62-64`) | nothing by ID; a resend is a new envelope |
| `recado send` / `Deliver` / `Append` | `send.go:106`, `deliver.go:40`, `mailbox.go:116-134` | full envelope ULID, plus `from`, `kind`, `meta.item/stage/axis/report` | already dedups the same ULID (relay retries); cannot see that two ULIDs are one completion without a content key such as (from, meta) |
| Socket push | `deliver.go:113-122`, `claude.go:198` | full envelope in `harness.Outgoing` | an envelope already `read` is never re-claimed (`mailbox.go:187,200`) |
| Stop hand-over | `deliver.go:187-204`, `hook.go:97-105` | full ULIDs of the claimed messages | the one recado path that can re-deliver: a `queued` envelope whose push did land |
| Turn-start reconcile | `mailbox.go:352-380` | full ULID, matched by rendered text in the prompt | decides `read` vs. back to `stored`, the input to the Stop path |
| Manager model / skill | rendered text, `envelope.go:207-230` | short ID only (`(id xxxx)`), plus sender and meta in the header line | same-envelope echoes (e.g. a `Monitor` line); distinct envelopes have distinct short IDs |
| `subagent wait` | `wait.go:204`, `recado.go:54-90` | none in its output; it matches by sender + `kind`/`meta.report` | no message ID at this point |

Two facts limit any dedup:

- **Envelope IDs do not repeat across resends or follow-ups,** because every `recado send` mints a new ULID (`envelope.go:51-75`). A dedup by message ID catches only the same envelope arriving twice: the socket-plus-Stop overlap and echoes from outside recado. It does not catch the 2 to 4 sends per work item.
- **The meta tuple is fixed per launch.** `from`, `meta.item`, `meta.stage`, `meta.axis` and `meta.report` are the same on every completion from one launch (`launch.go:518-547,563-576`). They are also the same on legitimate follow-up completions (`catalog.go:17,20`). A key built from them cannot tell an unprompted resend from an answer to a follow-up without knowing what the Manager sent in between.

## Open points (not settled here)

- Whether Claude Code fires `UserPromptSubmit` for turns started by the messaging socket, and what `prompt` the hook then gets. This decides how often the Stop hand-back path in 1.2 runs on a push that did land. Successful hook runs are not in the transcripts, so this needs a live probe.
- The transcripts scanned are one owner's sessions over 21 days, with a Claude Code Manager only. Managers on agy or Codex use the same `hold` (Codex's `blockHandover` at `internal/harness/codex.go:129`), but their push rules differ and were not traced.
