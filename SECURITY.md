# Security

This tool moves the pointer, types on the keyboard, and reads the screen. That is the
whole point of it, and it is also why a few things here are stricter than they look.

## The emergency stop

- **Stop:** `Ctrl+Alt+Pause` — **Resume:** `Ctrl+Alt+Home`, both rebindable.
- It is a `RegisterHotKey` binding. Nothing is hooked, nothing is injected into another
  process, and no other process's input passes through this one.
- **The AI cannot clear it.** `emergency_resume` exists only to say so, and `press_key`,
  `key_down` and the script runner refuse to synthesise either chord — the system
  delivers a global hotkey for injected input too, so allowing it would be handing the
  model the key to its own lock.
- Engaging it **releases every held key** before returning. A `W` left down is a machine
  that keeps walking after the person told it to stop.

## The MCP token

- Generated on first run, stored in `winmcp.json` **next to the executable**.
- Required whenever `mcp.listen` is not a loopback address; the server refuses to start
  otherwise.
- Rotate it from the control panel or with `winmcp.exe -new-token`. Old tokens stop
  working immediately.
- **`winmcp.json` is in `.gitignore`.** If you commit it, you have published a credential
  that can read your screen and drive your pointer.

Anyone who can reach the MCP endpoint can do those things. Treat the token as the only
thing standing between your desktop and everyone on the network, and prefer a firewall
rule that admits only the hosts you actually connect from.

## The control panel

Loopback only, with no configuration option to change that. It can engage **and clear**
the emergency stop and rewrite the config, so putting it on a network interface would
hand all of that to the network. `ui.listen` is validated against this at load time.

## Elevation

The server needs to run **as administrator** to send input to an elevated window — a
game with an anti-cheat driver, or anything started with "Run as administrator".

Windows' UIPI discards input from a lower-integrity process into a higher-integrity one,
and reports nothing: `SendInput` says the events were inserted and they vanish on
delivery. A click that did nothing looks exactly like a click that worked.
`capabilities.input.elevation` reports which side of that line the server is on.

Screenshots are not affected: reading the screen is not subject to UIPI.

## Reporting

Open an issue for anything that is not a live credential. If you find a way to clear the
emergency stop from the tool layer, that is the one bug this project cannot ship around —
please report it privately first.
