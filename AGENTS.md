# Working on gdpilot

This file is for changing gdpilot itself. To use gdpilot on a game, read `skills/gdpilot/SKILL.md`.

## Commands

```bash
mise exec -- go build -o gdpilot .
mise exec -- go vet . && mise exec -- gofmt -l .
mise exec -- go test -count=1 .      # needs godot on PATH; tests run in parallel
```

## Layout

- `main.go`: flags and commands. Each command has its own file: `check.go`, `inspect.go`, `scene.go`, `api.go`, `input.go`, `skill.go`, `run.go`, `update.go`, and `swarm.go` for `play` and `swarm`.
- `engine.go`: starts Godot, isolates `user://`, imports, and reads results. `display.go`: the hidden
  display that screenshots render to.
- `runner.gd`: runs inside the game as its main loop. Go passes it JSON and reads JSON back; change `protocolVersion` and `PROTOCOL` together.
- `scene_edit.gd`: scene reading and editing. `input_map.gd`: key bindings. `docs.gd`: exports Godot's documentation.
- `testdata/platformer`: the game the tests play. `testdata/bad`: scenarios that must fail.
  Tests call `t.Parallel()`: never `t.Setenv` or change a global in one. A test that changes the
  fixture works on `project(t, ...)`, a copy; one that only reads it uses `fixture(t)`.
- `demo/`: the recording in the README. `vhs demo/demo.tape` makes it again; do that when the output it shows changes.

## Rules

- Never add files to the user's project, except what Godot's import writes and what the user asked for.
- Report failure when unsure. A wrong "passed" is the worst bug this tool can have.
- Error messages should say what to do next; agents act on them.
- Only the Go standard library. GDScript must work on Godot 4.5 and newer.
- When behaviour changes, update `README.md` and `SKILL.md`. Tests parse their JSON examples.
