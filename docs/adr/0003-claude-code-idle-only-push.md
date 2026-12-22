# Claude Code is pushed to only while idle

Claude Code's messaging socket is undocumented, may break on Claude Code
updates, and delivers a message into the running turn instead of queueing it.
It also acknowledges nothing, so recado cannot tell a message it admitted from
one it dropped. recado therefore pushes to a Claude Code session only while its
hooks report it idle, and when a turn finishes the `Stop` hook claims whatever
is still stored and returns it as the decision that starts the next turn
(`recado hook claude turn-end --hold`). The hook path is the one recado relies
on; the socket only wakes an idle session. For Claude Code, `queued` means
"written to the socket", not "a turn started".

`Stop` does not run when a turn is interrupted or ends on an API error;
`Interrupt` or `StopFailure` runs instead. Those only record the session idle:
Claude Code ignores what they print, and starting a turn right after the user
interrupted one, or against a failing API, would be wrong. Stored messages stay
stored, and a later send is pushed as usual. `Interrupt` exists since Claude
Code 2.1.335, so `recado skill setup` installs it only there; on an older
release an interrupted session stays busy until a later turn ends. A
`StopFailure` that names a subagent is not the session's turn and records
nothing.

Compaction runs `SessionStart` again, with source `compact`, possibly in the
middle of a turn. It changes neither the session's state nor its mailbox.
