# Skill setup

`recado skill setup` installs the skill, shims and hooks for every harness;
`status` reports them and `remove` takes out only what recado added.

## Sub-features

- `setup-install` writes the skill, the Pi and OpenCode shims, and the Claude, Codex and Antigravity hooks.
- `setup-merge` keeps the user's own settings and hooks.
- `setup-status` says whether each one is current.
- `setup-remove` removes recado's parts only.
- `setup-relay` restarts running relays.

## How to get to it (user POV)

- Run `recado skill setup`, `recado skill status` or `recado skill remove`.
- Run `recado skill` or `recado skill subagents` to read the guides.

## Driving it with verify

Preconditions: `up` only; it already ran setup once.

- **Status.** `$v run skill status` says `current` for all eight entries.
- **Merge.** `echo '{"model":"opus","hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo mine"}]}]}}' > "$RV/local/.claude/settings.json"`, `$v run skill setup`. `jq . "$RV/local/.claude/settings.json"` still has `model` and `echo mine`, beside `recado hook claude` entries.
- **Remove.** `$v run skill remove`. The same file is back to exactly `model` and `echo mine`, and `$RV/local/.pi/agent/extensions/recado.ts` is gone.
- **Relay restart.** After the ask in [Machines](machines.md), `$v run skill setup` prints `Relay  replaced  far`.
- **Guide.** `$v run skill` prints the text of `internal/skill/guide.md`.

## Gotchas

- `status` may end with harness lines (`codex is not on PATH`, or a Claude Code release newer than the proven one). They describe the computer, not the change.
- An agent started after `remove` has no shim and never registers. Run setup again first.
