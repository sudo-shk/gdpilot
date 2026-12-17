# gdpilot

Lets coding agents and CI build and test Godot games without opening the editor.
It runs the real game without a window, faster than real time, many copies at once.
No addon is needed: the in-game runner is injected with `--script`.

> **Early prototype.** Commands and JSON output may still change. Needs Godot 4.5 or newer.
> Tested on Linux only. macOS and Windows builds exist but have never been run; reports are welcome.

## Install

Download a binary from [Releases](https://github.com/sudo-shk/gdpilot/releases), or with Go 1.25+:

```bash
go install github.com/sudo-shk/gdpilot@latest
```

`godot` must be on your `PATH`, or set `$GODOT` or `--godot` to the binary.

## Use

```bash
gdpilot check                                   # what is broken?
gdpilot inspect                                 # what is on screen, and what can I click?
gdpilot play  jump.json --project path/to/game
gdpilot play  jump.json --repeat 3              # same seed, compare state
gdpilot swarm scenarios/ --seeds 1..20 --json   # everything, in parallel
```

Exit codes: 0 passed, 1 a run failed or drifted, 2 bad usage or setup.

### check

Imports the project, loads every script, scene, resource and shader in one Godot process, then runs
the main scene for 60 ticks. All problems are reported at once, with file and line.

```bash
gdpilot check player.gd enemies/orc.tscn --boot none
```

`--boot SCENE` runs another scene, `--allow REGEX` ignores an error and `--addons` includes `addons/`.
Shaders are loaded but not compiled, because headless Godot has no renderer.

### inspect

Lists input actions, clickable controls (each with a target that `click` accepts) and the node tree.

```bash
gdpilot inspect --at 120                        # later in the game
gdpilot inspect start_run.json --find enemy     # after playing a scenario's inputs
gdpilot inspect --node Player                   # variables, methods, signals, connections
```

`--find` matches a node's name, script file, group or class, including parent classes.

## Scenario

```json
{
  "scene": "res://main.tscn",
  "seed": 42,
  "watch": ["Player:position"],
  "steps": [
    {"at": 10, "tap": "jump"},
    {"at": 11, "expect": "Player:position:y", "op": "<", "value": 240, "within": 30},
    {"at": 60, "click": "text:Start"}
  ]
}
```

Times are physics ticks from 0. `scene` defaults to the main scene and `ticks` to the last step.

| Step | Meaning |
|---|---|
| `press`, `release` | Hold or let go of an input action |
| `tap` | Press an action for `for` ticks (default 2) |
| `key` | Press a key by name, such as `K` or `Space` |
| `click` | `[x, y]`, a Control path, or `text:LABEL` for a visible control |
| `expect` | `Node/Path:property` with `op` `== != < <= > >=` and `value`, or a path with `exists` / `missing`. `within` retries for that many ticks |

Paths start at the current scene; `.` is its root, and `/root/Name` reaches autoloads.
Optional: `watch_every`, `hash_every`, `allow_errors` (regexes), `ignore_state` (globs such as `*:wall_clock`).

A run fails on a failed expectation, any engine or script error, a crash, a timeout or a bad exit.

## Determinism

The seed is set before autoloads load, and the timestep is fixed. `--repeat` hashes transforms,
velocities and script variables, including scripted objects that nodes hold. On a mismatch it
replays and names the values that differ.

Hashing only happens with `--repeat`, because it slows large games down.

Expect matching runs on the same machine and build only. Common causes of drift:

- `RandomNumberGenerator.randomize()`. Seed it from the global generator instead: `rng.seed = randi()`.
- `Time.get_ticks_msec()` and other wall-clock time in game logic. Because the game runs faster than
  real time, a one-second cooldown also lasts far more ticks than it should. Count `delta` instead.
- Threads and threaded loading.

## Limits

- No screenshots: headless Godot uses a dummy renderer.
- Projects with a custom main loop type are not supported, because the runner is the main loop.
- The import step writes `.godot/`, `.import` and `.uid` files, as opening the editor would.
- Scenarios run your game's code with your permissions. Only `user://` is isolated.

## Development

```bash
mise install      # or use your own Go 1.25+
go test ./...     # needs godot on PATH; tests that run the game are skipped without it
```

`runner.gd` is the part that runs inside the game. `testdata/platformer` is the game the tests play.

## License

[MIT](LICENSE). Not affiliated with the Godot Foundation.
