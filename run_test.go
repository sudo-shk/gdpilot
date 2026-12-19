package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// recorder sets the test up to record on a hidden display. The --from
// scenario plays the part of the person: its input reaches the window, and is
// recorded, as a person's would be.
// env is set for Godot only, as the tests run in parallel.
func recorder(t *testing.T, env ...string) (dir string, godot string) {
	t.Helper()
	if _, err := exec.LookPath("godot"); err != nil {
		t.Skip("godot not installed")
	}
	needScreen(t)
	screen, err := startDisplay(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(screen.Close)
	// The hidden display has no GPU, so the window uses the Compatibility renderer.
	godot = filepath.Join(t.TempDir(), "godot")
	script := "#!/bin/sh\n"
	for _, v := range append(screen.env, env...) {
		name, value, _ := strings.Cut(v, "=")
		script += fmt.Sprintf("export %s='%s'\n", name, value)
	}
	script += "exec godot " + strings.Join(screen.args(), " ") + " \"$@\"\n"
	if err := os.WriteFile(godot, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	dir = project(t, map[string]string{"quitter.gd": "extends Node\n\n\nfunc _unhandled_key_input(event: InputEvent) -> void:\n" +
		"\tif event.is_pressed() and event.keycode == KEY_Q:\n\t\tget_tree().quit()\n"})
	for _, scene := range []string{"main.tscn", "drift.tscn"} {
		edit(t, dir, true, scene, `[{"add":"Quitter","type":"Node","values":{"script":"res://quitter.gd"}}]`)
	}
	var bound map[string]json.RawMessage
	cli(t, dir, true, &bound, "input", "jump", "Space")
	cli(t, dir, true, &bound, "input", "right", "Right", "stick:right")
	return dir, godot
}

func writeFile(t *testing.T, dir, name, text string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRecordReplaysWhatWasPlayed(t *testing.T) {
	t.Parallel()
	dir, godot := recorder(t)
	from := writeFile(t, dir, "from.json", `{"seed":3,"steps":[
		{"at":5,"move":[300,200]},
		{"at":8,"click":"text:Go"},
		{"at":12,"key":"Right","for":40},
		{"at":20,"key":"Space"},
		{"at":30,"key":"K"},
		{"at":35,"key":"pad:a","for":3},
		{"at":40,"axis":"left_x","to":0.5},
		{"at":45,"axis":"left_x","to":0},
		{"at":90,"key":"Q"}
	]}`)
	out := filepath.Join(dir, "played.json")
	var rep SessionReport
	cli(t, dir, true, &rep, "run", "--record", out, "--from", from, "--godot", godot)
	if rep.Ended != "game_quit" || rep.Ticks != 91 || !rep.Replay.Matches || rep.Seed != 3 {
		t.Fatalf("%+v %+v", rep, rep.Replay)
	}
	text := read(t, dir, "played.json")
	contains(t, text, `{"at": 8, "key": "mouse:left", "for": 2}`, `{"at": 12, "key": "Right", "for": 40}`,
		`{"at": 35, "key": "pad:a", "for": 3}`, `{"at": 40, "axis": "left_x", "to": 0.5}`,
		`{"at": 90, "expect_quit": true, "within": 1}`)

	// The file is a scenario: add a check to it, and play checks it.
	text = strings.Replace(text, `"steps": [`, `"steps": [
    {"at": 60, "expect": ".:clicks", "op": "==", "value": 1},
    {"at": 60, "expect": ".:keys", "op": "==", "value": 1},
    {"at": 60, "expect": "Player:jumps", "op": "==", "value": 1},`, 1)
	writeFile(t, dir, "played.json", text)
	var played Report
	cli(t, dir, true, &played, "play", out)
}

func TestRecordReportsAReplayThatDiffers(t *testing.T) {
	t.Parallel()
	dir, godot := recorder(t)
	from := writeFile(t, dir, "from.json", `{"steps":[{"at":5,"key":"Right","for":20},{"at":40,"key":"Q"}]}`)
	var rep SessionReport
	cli(t, dir, false, &rep, "run", "--record", filepath.Join(dir, "drift.json"), "--scene", "drift.tscn", "--from", from, "--godot", godot)
	if rep.Replay == nil || rep.Replay.Matches || rep.Replay.DiffersAt == nil {
		t.Fatalf("%+v", rep.Replay)
	}
}

func TestRunKeepsSaves(t *testing.T) {
	t.Parallel()
	data := t.TempDir()
	dir, godot := recorder(t, "XDG_DATA_HOME="+data)
	from := writeFile(t, dir, "from.json", `{"steps":[{"at":5,"key":"Right","for":20},{"at":40,"key":"Q"}]}`)
	var rep SessionReport
	cli(t, dir, true, &rep, "run", "--from", from, "--godot", godot)
	if rep.Ended != "game_quit" || rep.File != "" || rep.Replay != nil {
		t.Fatalf("%+v", rep)
	}
	// The game's save survives, as it does when the game is run any other way.
	if _, err := os.Stat(filepath.Join(data, "godot/app_userdata/gdpilot Platformer/save")); err != nil {
		t.Error(err)
	}
}

func TestRunRefusesWhatItCannotDo(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "project.godot", "config_version=5\n")
	writeFile(t, dir, "taken.json", "{}")
	// Not parallel: it changes the environment and what TestMain set isTerminal to.
	isTerminal = func() bool { return false }
	defer func() { isTerminal = func() bool { return true } }()
	t.Setenv("DISPLAY", ":0")
	for want, args := range map[string][]string{
		"exists":               {"--record", filepath.Join(dir, "taken.json")},
		"use --record":         {"bug.json"},
		"give it a .json name": {"--record", filepath.Join(dir, "bug.txt")},
		"ask the person":       {},
	} {
		_, err := run(t.Context(), append([]string{"run", "--project", dir}, args...), &bytes.Buffer{}, &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v: got %v, want %q", args, err, want)
		}
	}
	t.Setenv("DISPLAY", "")
	t.Setenv("WAYLAND_DISPLAY", "")
	if _, err := run(t.Context(), []string{"run", "--project", dir}, &bytes.Buffer{}, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "no display") {
		t.Errorf("got %v", err)
	}
}

func TestMoveAndAxisSteps(t *testing.T) {
	t.Parallel()
	for input, want := range map[string]string{
		`{"steps":[{"at":1,"move":[1]}]}`:                      "move takes [x, y]",
		`{"steps":[{"at":1,"move":[1,2],"for":3}]}`:            "for applies to",
		`{"steps":[{"at":1,"key":"A","by":[1,2]}]}`:            "by belongs on a move",
		`{"steps":[{"at":1,"axis":"left"}]}`:                   "unknown axis",
		`{"steps":[{"at":1,"axis":"lt","to":2}]}`:              "from -1 to 1",
		`{"steps":[{"at":1,"axis":"lt"}]}`:                     "from -1 to 1",
		`{"steps":[{"at":1,"move":[1,2],"axis":"lt","to":1}]}`: "exactly one",
	} {
		if _, err := parseScenario([]byte(input)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", input, err, want)
		}
	}
	s, err := parseScenario([]byte(`{"steps":[{"at":1,"move":[1,2],"by":[0,0]},{"at":2,"axis":"rt","to":0.25}]}`))
	if err != nil || s.Ticks != 2 {
		t.Fatalf("%+v %v", s, err)
	}
}

func TestRecordedFileIsReadable(t *testing.T) {
	t.Parallel()
	f := recordedFile{Seed: 4, Ticks: 9, Steps: []json.RawMessage{
		json.RawMessage(`{"at":1,"key":"A","for":2}`), json.RawMessage(`{"at":3,"press":"a,b: \"c\""}`)}}
	data, err := f.encode()
	if err != nil {
		t.Fatal(err)
	}
	want := "{\n  \"seed\": 4,\n  \"ticks\": 9,\n  \"steps\": [\n    {\"at\": 1, \"key\": \"A\", \"for\": 2},\n" +
		"    {\"at\": 3, \"press\": \"a,b: \\\"c\\\"\"}\n  ]\n}\n"
	if string(data) != want {
		t.Fatalf("got\n%s", data)
	}
	if _, err := parseScenario(data); err != nil {
		t.Fatal(err)
	}
}

func TestGamepadAxesReachTheGame(t *testing.T) {
	t.Parallel()
	dir := project(t, nil)
	var bound map[string]json.RawMessage
	cli(t, dir, true, &bound, "input", "right", "stick:right")
	playText(t, dir, true, `{"steps":[
		{"at":5,"axis":"left_x","to":0.75},
		{"at":6,"expect":"Player:velocity:x","op":">","value":100},
		{"at":6,"expect":"Player:velocity:x","op":"<","value":190},
		{"at":10,"axis":"left_x","to":0},
		{"at":11,"expect":"Player:velocity:x","op":"==","value":0}
	]}`)
}
