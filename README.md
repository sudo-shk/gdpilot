# gdpilot

Headless, scripted playtests for Godot projects, built for coding agents and CI.
It runs the real game without a window, faster than real time, many copies at once.
Nothing is added to your project: the in-game runner is injected with `--script`.

Early prototype. Needs Godot 4.5+ (it uses the `Logger` API). Tested only on Linux with 4.7.2.

## Build

```bash
mise install && mise exec -- go build -o gdpilot .
```

## Use

```bash
gdpilot play  jump.json --project path/to/game
gdpilot play  jump.json --repeat 3              # same seed, compare state
gdpilot swarm scenarios/ --seeds 1..20 --json   # everything, in parallel
```

Exit codes: 0 passed, 1 a run failed or drifted, 2 bad usage or setup.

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

Expect matching runs on the same machine and build only. Wall-clock time, threads, `randomize()`
and unseeded `RandomNumberGenerator` objects can all cause drift.

## Limits

- No screenshots: headless Godot uses a dummy renderer.
- Projects with a custom main loop type are not supported, because the runner is the main loop.
- The import step writes `.godot/`, `.import` and `.uid` files, as opening the editor would.
- Scenarios run your game's code with your permissions. Only `user://` is isolated.
