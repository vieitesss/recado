# recado verification map

The maintained list of user-facing behaviour and how to prove it. Drive with
`scripts/verify`, written `$v` here; see [SKILL.md](../SKILL.md).

## Baseline

- `eval "$($v up)"`, `$v doctor` with no `FAIL`, then `$v agent alice` and `$v agent bob`.
- Each file assumes that baseline in a new run unless it says otherwise.

## Conventions

- Get message ids from `--json`, not by reading the screen.
- Use `$v wait` rather than a fixed sleep. Text already on the screen matches
  at once, so give each message a unique body.
- Name the feature id and entry point with each piece of evidence.
- Report a path you could not reach, with the command tried. Never count it as
  verified through another path.

## Entry contract

One paragraph, then four H2s: `Sub-features`, `How to get to it (user POV)`,
`Driving it with verify`, `Gotchas`. No implementation details.

## Features

- [Messages](messages.md): send, ask, reply, attachments, errors
- [Delivery by session state](delivery.md): idle, busy, cut off and gone recipients
- [Machines](machines.md): agents on another machine and the relay back
- [TUI](tui.md): the live view of agents
- [Skill setup](skill-setup.md): installing and removing skill, shims and hooks

## Not mapped

- `recado subagent launch|wait|check|fetch|close|ls|place`: needs a Rex terminal, which the run does not
  have; `ls` and `place` exit 1 with `rex not found on PATH or in REX_BIN_DIR`.
  Only `$v run subagent stages` works.
- `recado update` and `install.sh`: they download releases.
- Claude Code, Codex, Antigravity and OpenCode sessions.
