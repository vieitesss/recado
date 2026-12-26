# TUI

`recado tui` shows this machine's live agents, with those waiting on the owner
first, and refreshes by itself.

## Sub-features

- `tui-list` shows state, directory, harness, model and age.
- `tui-waiting` counts and sorts the agents waiting on the owner.
- `tui-refresh` follows changes within about 2 seconds.
- `tui-keys` moves with arrows or `j`/`k` and quits with `q`, `esc` or `ctrl+c`.

## How to get to it (user POV)

- Run `recado tui` in a terminal.

## Driving it with verify

Preconditions: baseline, then one turn each: `$v type alice hello`, `$v type bob hello`, and `$v wait` for `stub-saw: hello` on both.

- **Open.** `$v tui`, `$v wait tui '2 waiting on you'`, `$v screen tui idle`. Both rows say `WAITING`.
- **Refresh.** `$v type alice 'run: sleep 6'`, then `$v wait tui '1 waiting on you'`, `$v screen tui busy`. Alice says `busy`, below bob.
- **Gone.** `$v wait tui '2 waiting on you'` once alice's turn ends, `$v stop bob`, then `$v wait tui '1 waiting on you'`. Bob's row is gone.
- **Quit.** `$v key tui q`. The window closes: `$v screen tui` then fails.
- **No terminal.** `$v run tui` exits non-zero.

## Gotchas

- The selected row differs only in colour, which `screen` drops. To see it: `tmux -L "$(basename "$RV")" capture-pane -e -p -t tui`.
- A session that has had no turn shows `-` and does not count as waiting.
- Subagent nesting is not covered: these agents have no launcher.
