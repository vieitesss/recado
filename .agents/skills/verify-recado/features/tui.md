# TUI

`recado tui` shows the live agents of this machine and of every configured one,
grouped by machine, with those waiting on the owner first, and refreshes by
itself.

## Sub-features

- `tui-list` shows state, directory, harness, model and age.
- `tui-waiting` counts and sorts the agents waiting on the owner.
- `tui-refresh` follows changes within about 2 seconds.
- `tui-machines` shows other machines' agents, and says when one is unreachable.
- `tui-keys` selects with Up/down or `j`/`k`, jumps to the selected agent in the Rex app with `Enter`, opens detail with `d`, copies an address with `y`/`Y`, refreshes with `r`, and quits with `q`, `esc` or `ctrl+c`.
- `tui-detail` shows the selected agent's fields; `d` opens it, `Enter` jumps to the agent shown, `y`/`Y` copy that agent's address or upstream address, and `esc` goes back.
- `tui-copy` copies the selected agent's address with `y` and its upstream address with `Y`, says `Copied ADDRESS` until the next key, and for an agent on another Machine says upstream addresses are only for this machine's agents.
- `tui-held` says `NAME   2 held` in a pinned machine's heading when messages wait for it on this machine.
- `tui-gone` shows a stopped agent whose launch record is still open as `gone`.

## How to get to it (user POV)

- Run `recado tui` in a terminal.

## Driving it with verify

Preconditions: baseline, then one turn each: `$v type alice hello`, `$v type bob hello`, and `$v wait` for `stub-saw: hello` on both.

- **Open.** `$v tui` uses the clipboard stand-ins and fixed `WAYLAND_DISPLAY` that `up` set up, so the real clipboard is never touched. Then `$v wait tui '2 waiting on you'`, `$v screen tui idle`. Both rows say `WAITING`. To drive OSC 52 instead, `WAYLAND_DISPLAY= $v tui` leaves `WAYLAND_DISPLAY` out.
- **Copy.** `$v key tui y`, `$v wait tui 'Copied recado://local/'`, and check `cat "$RV/clip"` is the selected agent's address with no newline. `$v key tui Y` shows `Copied recado+upstream://` and writes `$RV/local/.config/recado/machines.toml` with `[self] id`. `$v key tui Down` clears the line (`$v screen tui copy-cleared`).
- **Detail.** `$v key tui d`, `$v wait tui 'Name: '` and `$v wait tui 'Address: recado://local/'` show the selected agent; `$v screen tui detail`. `$v key tui y` copies the agent shown (`$v wait tui 'Copied recado://local/'`) and `$v key tui Y` copies its upstream address. `$v key tui Enter` fails without Rex and shows `no recorded Rex block` (`$v wait tui 'no recorded Rex block'`), and `$v key tui Escape` goes back: `$v wait tui 'd detail'`.
- **Refresh.** `$v type alice 'run: sleep 6'`, then `$v wait tui '1 waiting on you'`, `$v screen tui busy`. Alice says `busy`, below bob.
- **Gone.** `$v wait tui '2 waiting on you'` once alice's turn ends, `$v stop bob`, then `$v wait tui '1 waiting on you'`. Bob's row is gone.
- **Gone record.** Write a launch record by hand for the stopped bob: `mkdir -p "$RV/local/.local/state/subagent/windows" && printf '{"version":1,"window":"bob","name":"bob","host":"local","cwd":"%s","caller":"recado://local/alice"}\n' "$RV/local/work/bob" > "$RV/local/.local/state/subagent/windows/bob.json"`. `$v wait tui 'gone'` and `$v wait tui '~/work/bob'`: bob has a `gone` row under alice, then `$v screen tui gone-record`.
- **Machines.** Before opening: `$v machine`, `$v agent worker remote`. After `$v tui`, `$v wait tui far`; worker's row is under `far`. Select worker and check `$v key tui y` copies its `recado://far/...` address (`$v wait tui 'Copied recado://far/'`) and `$v key tui Y` copies nothing and says `upstream addresses are only for this machine's agents` (`$v screen tui upstream-refused`). Then `mv $RV/bin/ssh $RV/bin/ssh.off; ln -s /bin/false $RV/bin/ssh` (without a stand-in, the real ssh would run), `$v key tui r`, `$v wait tui 'far   unreachable, as of'`: the row stays. `mv -f $RV/bin/ssh.off $RV/bin/ssh` and press `r`: the heading is `far` again.
- **Held.** After `$v machine`, pin `far` at an address that refuses connections: `$v run machine pin --name far --id farid --address 127.0.0.1:1 --key sha256:$(printf 'a%.0s' $(seq 64))`. Then `$v run --as asker send recado://far/worker hello` says the message is held, and in `$v tui`, `$v wait tui 'far   1 held'`, `$v screen tui held`.
- **Quit.** `$v key tui q`. The window closes: `$v screen tui` then fails.
- **No terminal.** `$v run tui` exits non-zero.

## Gotchas

- The selected row differs only in colour, which `screen` drops. To see it: `tmux -L "$(basename "$RV")" capture-pane -e -p -t tui`.
- A session that has had no turn shows `-` and does not count as waiting.
- Machines are read from the configuration when the view opens; one added later needs a restart. Others refresh every 10 s, and every 60 s while unreachable.
- Subagent nesting is not covered: these agents have no launcher.
