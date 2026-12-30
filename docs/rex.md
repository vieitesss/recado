# Rex integration

recado works in any terminal for messaging, remote Machines, and the live TUI. When you also run [Rex](https://www.superlogical.com/rex), recado tracks each agent's Rex session and block automatically, lets you jump straight to a Waiting agent, and lets agents launch Subagents in new windows.

## Session tracking

An agent started inside Rex records its Rex session and block with nothing to configure. `recado agents` shows the session's current label in the `REX` column, and you can filter by it:

```sh
recado agents                       # shows the REX column
recado agents --rex-session login   # only agents in that Rex session
```

`--rex-session` accepts a session id or label and works together with `--machine`. Session labels are resolved live through `rex ls`, so renamed sessions update automatically. Without `rex` on `PATH`, the column is omitted.

## Jump to an agent

`recado focus AGENT` focuses a local agent's Rex block and brings its session window to the front:

```sh
recado focus login
```

`AGENT` accepts the same local forms as `send`: agent id, Name, unique id prefix or suffix (4 or more characters), or `recado://local/<id>`. `focus` never starts, closes, or types into a session, and never starts a Rex server.

If multiple Rex apps are connected, recado picks the one attached to the agent's session. Otherwise, set `REX_CLIENT` to choose one. Jumping to an agent requires Remote Control enabled in the Rex app.

## Rex keybindings (`rex/recado.lua`)

`rex/recado.lua` adds two actions to Rex:

- **Recado: Open TUI** (`recado_tui`): opens `recado tui` in a floating window that closes when you quit. Works in both the Rex app and `brex`.
- **Recado: Go to Agent** (`recado_agents`): lists live agents in Rex across all configured Machines, with Waiting agents first, and jumps to the one you select. Requires an app that supports Rex prompts (the Rex app does; `brex` does not yet).

Install the script next to your Rex `init.lua`:

```sh
curl -fsSL --create-dirs -o ~/.config/rex/recado.lua \
  https://raw.githubusercontent.com/vieitesss/recado/main/rex/recado.lua
```

The plugin binds no keys by default. Add your preferred bindings to `~/.config/rex/init.lua`, then run `rex config reload`:

```lua
local recado = require("recado")
rex.bind("ctrl+alt+r", "recado_tui")
rex.bind("ctrl+alt+g", "recado_agents")
```

If Rex reports `recado not found`, point it to your binary (the path printed by `command -v recado`):

```lua
recado.bin = "/path/to/recado"
```

The agent picker queries each Machine once when opened and skips any Machine that fails or takes longer than 3 seconds, noting it in the list. To jump to an agent on another Machine, add a matching host in Rex (`rex hosts add`), connect your Rex app to it, and turn on Remote Control in the Rex app.
