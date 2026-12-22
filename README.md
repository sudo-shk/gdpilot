# gdpilot

Lets coding agents and CI build and test Godot games without opening the editor.
It runs the real game without a window, faster than real time, many copies at once.
No addon is needed: the in-game runner is injected with `--script`.

![gdpilot finds a script error, then a playtest finds a jump that is too weak; after both fixes, 100 of 100 playtests pass](demo/demo.gif)

```mermaid
flowchart LR
    agent(["Agent or CI"])
    build["<b>Build</b><br/>api<br/>scene<br/>input"]
    check["<b>Check</b><br/>check<br/>inspect"]
    play["<b>Playtest</b><br/>play<br/>swarm"]
    done(["It works"])

    agent --> build --> check --> play -->|pass| done
    check -->|"errors, with file and line"| agent
    play -->|"what failed, and when"| agent
```

Every step uses the Godot you have installed. Playtests send real clicks, keys and gamepad input to your game.

> **Early prototype.** Commands and JSON output may still change. Needs Godot 4.5 or newer.
> Tested on Linux only. macOS and Windows builds exist but have never been run; reports are welcome.

## Install

Download a binary from [Releases](https://github.com/sudo-shk/gdpilot/releases), or with Go 1.25+:

```bash
go install github.com/sudo-shk/gdpilot@latest
```

To update later:

```bash
gdpilot update                                  # replace this binary with the latest release
gdpilot update --check                          # only say whether there is one
```

The download is compared with the release's checksums before anything is replaced. gdpilot never
looks for updates by itself.

`godot` must be on your `PATH`, or set `$GODOT` or `--godot` to the binary.

## Set up your agent

```bash
gdpilot skill --install                         # writes .agents/skills/gdpilot/SKILL.md
```

This teaches a coding agent when and how to use gdpilot, in the open
[Agent Skills](https://agentskills.io) format. If the project has a `.claude` folder, it also
writes `.claude/skills/gdpilot/SKILL.md` for Claude Code. If your agent reads another folder, add
`--dir FOLDER`; repeat it, or separate folders with commas, to write several copies.
Run it again after `gdpilot update`; `--force` replaces older copies. If any copy differs, none is written.

## Use

```bash
gdpilot check                                   # what is broken?
gdpilot inspect                                 # what is on screen, and what can I click?
gdpilot api CharacterBody2D.move_and_slide      # how does this Godot version do it?
gdpilot scene main.tscn                         # show a scene, or change it with --edit
gdpilot input jump Space W pad:a                # bind keys, mouse or gamepad; alone, it lists them
gdpilot play  jump.json --project path/to/game
gdpilot play  jump.json --repeat 3              # same seed, compare state
gdpilot play  jump.json --fail-fast             # stop at the first failed step
gdpilot play  tests/                            # every scenario in a folder, with its own seed
gdpilot swarm scenarios/ --seeds 1..20 --json   # everything, in parallel
gdpilot run                                     # play the game yourself; errors are listed at the end
gdpilot run --record bug.json                   # and save what you did, so an agent can replay it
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
gdpilot inspect --shot now.png                  # and a screenshot of the same moment
```

`--find` matches a node's name, script file, group or class, including parent classes.

### api

Looks up the documentation of the Godot you have installed, offline. The first use of each version
takes a few seconds.

```bash
gdpilot api Timer                               # a class
gdpilot api Sprite2D.position                   # a member, including inherited ones
gdpilot api lerp                                # a global function, or a member of any class
gdpilot api --search camera shake
```

### scene

Shows a scene file, or edits it through Godot instead of by hand.

```bash
gdpilot scene level.tscn
gdpilot scene level.tscn --edit edits.json      # or - for stdin, or the JSON itself
gdpilot scene new.tscn --new Node2D --edit '[{"add": "Player", "scene": "res://player.tscn"}]'
```

```json
[
  {"add": "Coin", "type": "Area2D", "parent": "Items", "values": {"position": [40, 80]}, "groups": ["coins"]},
  {"add": "Shape", "type": "CollisionShape2D", "parent": "Items/Coin",
   "values": {"shape": {"new": "CircleShape2D", "radius": 8}}},
  {"set": "Items/Coin", "values": {"script": "res://coin.gd", "value": 5}},
  {"connect": "Items/Coin:body_entered", "to": "Items/Coin", "method": "_on_body_entered"}
]
```

| Step | Fields |
|---|---|
| `add` | `type` (an engine class or `class_name`) or `scene`; optional `parent`, `index`, `values`, `groups` |
| `set` | `values`, `groups` (replaces the node's groups) |
| `rename` | `to` |
| `move` | `parent`, `index` |
| `remove` | |
| `connect`, `disconnect` | `Node:signal`, with `to` and `method` |

Vectors are lists, colors are `"#rrggbb"` or names, enums are constants or editor labels, resources are `res://` paths
or `{"new": "Type", ...}`, and `"shape:radius"` reaches inside a property. Anything else can be
written as Godot text: `{"var": "Transform2D(...)"}`.

- Edits are all or nothing: one mistake, or one value that does not hold, and the file is left alone.
- Renames and moves update node paths, signals and exported nodes. Animation tracks are not
  rewritten; you get a warning for each one that breaks.
- It refuses to save if loading the scene would change something you did not ask for.
- If the scene is open in the editor, the editor will offer to reload it.
- A scene written by hand gets `uid`s on its first edit, as it would when the editor saves it.

Scripts in the scene run `_init` and property setters while it is edited, which the editor avoids.

### run

For you, not your agent: the game opens in a window on your screen, so you can see how it is
coming along. Play, then close the window, and the errors the game hit are listed. It runs as it
would from the editor, with your saves in `user://`.

```bash
gdpilot run                                     # the main scene
gdpilot run --scene level2.tscn
gdpilot run --from to_boss.json                 # play a scenario's inputs first, then hand over
```

It refuses to start when stdin is not a terminal, which is how agents run commands, because it
waits for a person.

#### Recording

With `--record FILE.json`, every key, mouse and gamepad input is saved as a scenario, so `play`
shows the same game again and an agent can find the moment something went wrong.

```bash
gdpilot run --record bug.json
gdpilot run --record jump.json --scene level2.tscn --seed 7
```

Afterwards it replays the recording headless, as `play` will, and compares the game's state with
your session every 10 ticks. If they differ, it says from which tick: the replay is not the game you
played, usually because of [wall-clock time or `randomize()`](#determinism).

- The game runs at real speed with the timestep `play` uses, and with an empty `user://`, as in `play`.
- The window shows the game at its project viewport size, scaled to fit, so the replay sees the same screen.
- If the game quits by itself, the recording expects it to quit at the same tick.
- Ctrl+C in the terminal stops too, and keeps all but the last second or two.
- Errors while you play are reported, and the replay must meet the same ones.
- Not recorded, with a warning: touch, a second gamepad, and buttons without a name. Typed text
  is replayed as keys, without the characters they produce. A press shorter than a tick, such as
  a mouse wheel click, lasts one tick in the replay.

Add `expect` steps to the file to turn what you found into a test. Exit code 1 means errors while you
played, or a replay that differs.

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

Times are physics ticks from 0. `scene` defaults to the main scene. Without `ticks`, a
run ends when every step is settled.

| Step | Meaning |
|---|---|
| `press`, `release` | Hold or let go of an input action |
| `tap` | Press an action for `for` ticks (default 2) |
| `key` | Press a key, mouse or gamepad input by name, such as `K`, `pad:a` or `stick:left` |
| `click` | `[x, y]`, a Control path, or `text:LABEL` for a visible control |
| `move` | Move the mouse to `[x, y]`. `by` sets the motion it reports, for a captured mouse |
| `axis` | Move a gamepad axis (`left_x`, `left_y`, `right_x`, `right_y`, `lt`, `rt`) `to` a value from -1 to 1 |
| `when` | Added to any input above, with `op`, `value` and `within`: waits for the condition, and fails if it never comes true |
| `expect` | `Node/Path:property` with `op` `== != < <= > >=` and `value`, or a path with `exists` / `missing`. `within` retries for that many ticks |
| `then` | Added to an `expect` or `when`: steps that start once it comes true, with `at` counted from that tick |
| `shot` | Save a screenshot named this, to `--shots DIR` (default `shots`). See [Screenshots](#screenshots) |
| `set` | Change `Node/Path:property` to `value` in the running game. See [Starting from another state](#starting-from-another-state) |
| `expect_quit` | `true`: the game must quit, `within` that many ticks |

Paths start at the current scene; `.` is its root, and `/root/Name` reaches autoloads.
Optional: `watch_every`, `hash_every`, `allow_errors` (regexes), `ignore_state` (globs such as `*:wall_clock`),
`set` (see below), `draw_every_frame` (see [Screenshots](#screenshots)), `timeout` (such as `"5m"`, for a scenario that needs longer than `--timeout`).

`==` compares numbers as numbers, also inside arrays and dictionaries, so `1` matches `1.0`.

A run fails on a failed expectation, any engine or script error, a crash, a timeout or a bad exit.
Each run may take `--timeout` (1 minute by default), or the scenario's `timeout` if that is longer.
Raise it for a slow game, such as a 3D game compiling shaders on its first run. A run that times out
reports the tick it had reached.

### Starting from another state

`set` gives nodes other values before the scene's and the autoloads' `_ready`, so variations of a run need no scene of their own:

```json
{
  "set": {"Bot:skill": "weak", "/root/Game:level": 7},
  "steps": [
    {"at": 100, "set": "/root/Game:coins", "value": 500},
    {"at": 101, "expect": "Shop/Buy:disabled", "op": "==", "value": false}
  ]
}
```

- Values are written as in [`scene --edit`](#scene). Your files do not change.
- Use a step for nodes and values that only exist after `_ready`, or that `_ready` overwrites.
- An unknown node or property, or a value that does not hold, fails the run, whatever `allow_errors` says.
- The report lists what was set, because such a run does not prove that playing can reach that state.

## Screenshots

Headless Godot draws nothing, so runs with a `shot` step, and `inspect --shot`, render instead: in a
hidden virtual display that gdpilot starts and stops, never on your screen. It needs `Xvfb` or
`sway` on your `PATH`; on Ubuntu, `apt install xvfb`. Linux only for now.

- Rendering uses the Compatibility renderer, which works without a GPU. Projects made for Forward+
  or Mobile can look different, mostly in 3D lighting and shaders.
- Runs that take screenshots are slower, so only those render; every other run stays headless.
- Only the frames that a screenshot needs are drawn, plus a few before it, so a late screenshot costs
  little. Every frame is drawn while the scene has GPU particles or a `VisibleOnScreenNotifier`, which
  work only then. Set `"draw_every_frame": true` in the scenario for anything else that builds up over
  drawn frames, such as a viewport that is never cleared, or a game that reads its own viewport.
- With `--repeat`, only the first run of each seed saves its pictures.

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

- Screenshots need a virtual display and use the Compatibility renderer: see [Screenshots](#screenshots).
- `run` needs a desktop session; it does not work over SSH or in CI.
- A custom main loop (`application/run/main_loop_type`) is replaced by the runner, so its code does not
  run. gdpilot warns when a project has one.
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
