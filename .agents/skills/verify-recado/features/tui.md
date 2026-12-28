# TUI

`recado tui` shows the live agents of this machine and of every configured one,
grouped by machine, with those waiting on the owner first, and refreshes by
itself.

## Sub-features

- `tui-list` shows state, directory, harness, model and age.
- `tui-waiting` counts and sorts the agents waiting on the owner.
- `tui-refresh` follows changes within about 2 seconds.
- `tui-machines` shows other machines' agents, and says when one is unreachable.
- `tui-keys` selects with Up/down or `j`/`k`, jumps to the selected agent in the Rex app with `Enter`, opens detail with `d`, refreshes with `r`, and quits with `q`, `esc` or `ctrl+c`.
- `tui-detail` shows the selected agent's fields; `d` opens it, `Enter` jumps to the agent shown, and `esc` goes back.
- `tui-gone` shows a stopped agent whose launch record is still open as `gone`.

## How to get to it (user POV)

- Run `recado tui` in a terminal.

## Driving it with verify

Preconditions: baseline, then one turn each: `$v type alice hello`, `$v type bob hello`, and `$v wait` for `stub-saw: hello` on both.

- **Open.** `$v tui`, `$v wait tui '2 waiting on you'`, `$v screen tui idle`. Both rows say `WAITING`.
- **Detail.** `$v key tui d`, `$v wait tui 'Name: '` and `$v wait tui 'Address: recado://local/'` show the selected agent; `$v screen tui detail`. `$v key tui Enter` fails without Rex and shows `no recorded Rex block` (`$v wait tui 'no recorded Rex block'`), and `$v key tui Escape` goes back: `$v wait tui 'd detail'`.
- **Refresh.** `$v type alice 'run: sleep 6'`, then `$v wait tui '1 waiting on you'`, `$v screen tui busy`. Alice says `busy`, below bob.
- **Gone.** `$v wait tui '2 waiting on you'` once alice's turn ends, `$v stop bob`, then `$v wait tui '1 waiting on you'`. Bob's row is gone.
- **Gone record.** Write a launch record by hand for the stopped bob: `mkdir -p "$RV/local/.local/state/subagent/windows" && printf '{"version":1,"window":"bob","name":"bob","host":"local","cwd":"%s","caller":"recado://local/alice"}\n' "$RV/local/work/bob" > "$RV/local/.local/state/subagent/windows/bob.json"`. `$v wait tui 'gone'` and `$v wait tui '~/work/bob'`: bob has a `gone` row under alice, then `$v screen tui gone-record`.
- **Machines.** Before opening: `$v machine`, `$v agent worker remote`. After `$v tui`, `$v wait tui far`; worker's row is under `far`. Then `mv $RV/bin/ssh $RV/bin/ssh.off; ln -s /bin/false $RV/bin/ssh` (without a stand-in, the real ssh would run), `$v key tui r`, `$v wait tui 'far   unreachable, as of'`: the row stays. `mv -f $RV/bin/ssh.off $RV/bin/ssh` and press `r`: the heading is `far` again.
- **Quit.** `$v key tui q`. The window closes: `$v screen tui` then fails.
- **No terminal.** `$v run tui` exits non-zero.

## Gotchas

- The selected row differs only in colour, which `screen` drops. To see it: `tmux -L "$(basename "$RV")" capture-pane -e -p -t tui`.
- A session that has had no turn shows `-` and does not count as waiting.
- Machines are read from the configuration when the view opens; one added later needs a restart. Others refresh every 10 s, and every 60 s while unreachable.
- Subagent nesting is not covered: these agents have no launcher.
