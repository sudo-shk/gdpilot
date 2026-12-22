---
name: gdpilot
description: Build and test Godot 4 games from the command line, without opening the editor. Use when creating or changing a Godot project (project.godot, .gd, .tscn files), looking up the Godot API, editing scenes, finding script errors, seeing what a running game contains, or proving that gameplay works.
license: MIT
compatibility: Needs gdpilot and Godot 4.5 or newer on PATH.
---

# gdpilot

Run commands from the folder with `project.godot`, or pass `--project DIR`. Add `--json` for
machine-readable output. Exit codes: 0 passed, 1 problems found, 2 bad usage or setup.
If a command or flag described here is missing, gdpilot is older than this file: ask the user to run
`gdpilot update`.

## The loop

1. `gdpilot api NAME`: look up any class or method you are not sure of. It is the documentation of
   the installed Godot version, so trust it over memory.
2. Write `.gd` scripts and `project.godot` directly, as text.
3. `gdpilot scene FILE --edit ...`: change scenes. Do not write `.tscn` files by hand.
4. `gdpilot check`: run it after every change, including the last one. Fix everything before going on.
   `play` only loads the scenes it reaches, so it does not replace `check`.
5. `gdpilot inspect`: see what is really in the running game, and what can be clicked.
6. `gdpilot play FILE.json`: prove that the behaviour works. A clean `check` only shows that the
   game starts.

## Start a project

`project.godot` is the only file a new project needs:

```ini
config_version=5

[application]

config/name="My Game"
run/main_scene="res://main.tscn"

[autoload]

Game="*res://game.gd"
```

Leave out `[autoload]` if you have none. Bind controls with `gdpilot input`, not by hand:

```bash
gdpilot input jump Space W pad:a       # sets all bindings of one action
gdpilot input aim_left Left mouse:right stick:left rstick:left   # left and right stick
```

Gamepad names: `pad:a b x y start back guide lb rb ls rs up down left right` (the last four are the
D-pad), `stick:` and `rstick:` with `up down left right`, and `mouse:left right middle wheel_up
wheel_down back forward`.

```bash
gdpilot input                          # lists every action
```

## Look things up

```bash
gdpilot api Area2D                     # class overview
gdpilot api Sprite2D.position          # one member, inherited ones included
gdpilot api --search camera shake      # when you do not know the name
```

## Edit scenes

```bash
gdpilot scene level.tscn                               # show it
gdpilot scene level.tscn --new Node2D --edit edits.json  # create it
gdpilot scene level.tscn --edit edits.json             # change it
```

Edits are a JSON list, applied in order. One mistake and nothing is saved.

```json
[
  {"add": "Coin", "type": "Area2D", "values": {"position": [40, 80]}, "groups": ["coins"]},
  {"add": "Shape", "type": "CollisionShape2D", "parent": "Coin",
   "values": {"shape": {"new": "CircleShape2D", "radius": 8}}},
  {"add": "Player", "scene": "res://player.tscn"},
  {"set": "Coin", "values": {"script": "res://coin.gd", "modulate": "#ffcc00"}},
  {"set": "Coin/Shape", "values": {"shape:radius": 10}},
  {"connect": "Coin:body_entered", "to": "Coin", "method": "_on_body_entered"},
  {"rename": "Coin", "to": "Coin1"},
  {"move": "Coin1", "index": 0},
  {"remove": "Coin1"}
]
```

- `.` is the root node. `type` also accepts your own `class_name`.
- Write the script, with its exported variables and signal handlers, before the edit that uses it.
- Vectors are lists, colors are `"#rrggbb"` or names, and resources are `res://` paths or
  `{"new": "Type", ...}`. Enums take the constant from `gdpilot api`, like `"MOUSE_FILTER_IGNORE"`.
  Anything else: `{"var": "Transform2D(...)"}`.
- Any property in the editor's inspector works, including `unique_name_in_owner` and
  `theme_override_font_sizes/font_size`, even the few that `gdpilot api` does not list.
- For menus, give the root Control `"anchors_preset": "PRESET_FULL_RECT"` and a container inside it
  `"PRESET_CENTER"`. Children of containers are placed by the container, so use `size_flags_*` there.

## See the running game

```bash
gdpilot inspect                        # actions, clickable controls, node tree, what is off screen
gdpilot inspect --find enemy           # filter by name, script, group or class
gdpilot inspect --node Player          # variables, methods, signals, connections
gdpilot inspect play.json --at 200     # after playing a scenario's inputs up to tick 200
gdpilot inspect --shot menu.png        # also save a screenshot, then look at it
```

## Prove that it works

```json
{
  "seed": 1,
  "watch": ["Player:position"],
  "steps": [
    {"at": 5, "click": "text:Start"},
    {"at": 30, "press": "move_right"},
    {"at": 30, "when": "Player:position:x", "op": ">", "value": 370, "within": 90, "tap": "jump"},
    {"at": 61, "expect": "Player:position:y", "op": "<", "value": 200, "within": 100},
    {"at": 120, "release": "move_right"},
    {"at": 120, "expect": "/root/Game:score", "op": ">=", "value": 1, "within": 60},
    {"at": 180, "expect": "/root/GameOver", "op": "exists", "within": 600, "then": [
      {"at": 5, "click": "text:Restart"},
      {"at": 10, "expect": "/root/Game:score", "op": "==", "value": 0, "within": 30}
    ]}
  ]
}
```

- Times are physics ticks, normally 60 per second.
- Inputs: `press` and `release` hold an action until you let go. `tap` (an action), `key` (a key such as
  `"Space"`, or any name `gdpilot input` takes, like `"pad:a"`) and `click` (`"text:LABEL"`, a node path or `[x, y]`) last `for`
  ticks, 2 by default.
- `op` is `==`, `!=`, `<`, `<=`, `>`, `>=`, or `exists` and `missing`, which take no `value`.
- `when` makes an input wait for the game. Use it for jumps and anything else that depends on
  position, instead of working out ticks. If it never comes true, the run fails.
- Paths start below the current scene's root. The root itself is `.`, so its score is `.:score`.
  `/root/Name` reaches autoloads.
- `value` is JSON: vectors are `[x, y]`. For anything else, `gdpilot inspect --node` shows how it is written.
  Numbers compare as numbers, also inside arrays and dictionaries, so `1` matches `1.0`.
- `move` (`[x, y]`) moves the mouse, and `axis` (`left_x`, `left_y`, `right_x`, `right_y`, `lt`, `rt`)
  moves a gamepad axis `to` a value from -1 to 1. Recordings use them.
- `then` holds steps that start once an `expect` or `when` comes true, with `at` counted from that
  moment. Use it whenever the order of events matters. It can be nested.
- `{"at": 60, "shot": "level1"}` saves `shots/<scenario>-level1.png` (set the folder with `--shots`).
  Look at every new screen and after visual changes: positions and sizes alone do not show overlap,
  unreadable colors or something drawn in the wrong place.
- `"set": {"Bot:skill": "weak", "/root/Game:level": 7}` beside `steps` changes values before `_ready`, and the
  step `{"at": 100, "set": "/root/Game:coins", "value": 500}` changes one later. Values are written as in
  scene edits. Such a run does not prove that playing can reach that state.
- If a screenshot misses an effect that builds up over frames, add `"draw_every_frame": true` to the scenario.
- `{"at": 5, "click": "text:Quit"}, {"at": 5, "expect_quit": true, "within": 30}` checks that the game quits.
- A run ends as soon as every step is settled, so a generous `within` costs nothing when things work.
  Set `"ticks"` to run for an exact time.
- `within` waits for something to become true. Prefer it to guessing an exact tick.
- When a run fails, the `watch` values before the failure are printed, read every `watch_every`
  ticks (10 by default). `--fail-fast` stops at the first
  failed step. `inspect` the same scenario with `--at` to look around at that moment.
- `gdpilot play FILE --repeat 3` compares positions, velocities and script variables between
  identical runs, and names what differs.
- `gdpilot swarm tests/` runs every scenario in a folder in parallel, each with its own seed. Add
  `--seeds 1..20` to run each with many seeds instead. `play` takes folders too, and prints every run.
- Each run may take `--timeout` (1 minute by default). A slow game, such as a 3D game compiling
  shaders on its first run, needs more: `"timeout": "5m"` in the scenario, or `--timeout 5m`.
- For long or repetitive scenarios, generate the JSON with a script.

## Let a person play

Feel, difficulty and bugs a person has seen need a person. `gdpilot run` opens the game for them and
waits until they close it, so you cannot run it yourself. To get something you can reproduce, ask
them to run this in their terminal:

```bash
gdpilot run --record bug.json              # add --from setup.json to start where a scenario ends
```

It saves their input as a scenario, then checks that a replay matches what they played. Then
`gdpilot play bug.json` and `gdpilot inspect bug.json --at TICK` show what happened, and `expect`
steps added to the file turn it into a test. If it says REPLAY DIFFERS, fix that first: see Traps.

## Traps

- Seed your own generators with `rng.seed = randi()`. `rng.randomize()` makes runs impossible to repeat.
- Count `delta` for cooldowns and timers. `Time.get_ticks_msec()` is wrong here, because tests run
  faster than real time.
- Give nodes made in code a `name`, or they can only be found as `@Node@12`.
- A gamepad cannot press menu buttons until you bind it: `gdpilot input ui_accept Enter Space "Kp Enter" pad:a`.
  This replaces all of Godot's bindings for `ui_accept`, so list every one you want to keep.
- Screenshots need Xvfb or sway installed, and use the Compatibility renderer, so 3D lighting and
  shaders can look different from the editor. Layout and text are reliable.
