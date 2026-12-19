package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// These cover what the first agent to use gdpilot on its own ran into.

func TestAnchorPresetsLayOutAMenu(t *testing.T) {
	t.Parallel()
	dir := project(t, nil)
	edit(t, dir, true, "menu.tscn", `[
		{"set":".","values":{"anchors_preset":"Full Rect"}},
		{"add":"Box","type":"VBoxContainer","values":{"anchors_preset":"PRESET_CENTER"}},
		{"add":"Start","type":"Button","parent":"Box","values":{"text":"Start"}},
		{"add":"Lost","type":"Label","values":{"text":"Lost","position":[1100,5],"size":[200,30]}}
	]`, "--new", "Control")
	var rep InspectReport
	cli(t, dir, true, &rep, "inspect", "--scene", "menu.tscn")
	for _, n := range rep.View.Nodes {
		switch n.Path {
		case ".":
			if n.Rect[2] != 1152 || n.Rect[3] != 648 {
				t.Errorf("root is %v", n.Rect)
			}
		case "Box/Start":
			if middle := n.Rect[0] + n.Rect[2]/2; middle < 575 || middle > 577 || n.Off != "" {
				t.Errorf("button is not centered: %v %s", n.Rect, n.Off)
			}
		case "Lost":
			if n.Off != "partly" {
				t.Errorf("off screen: %q", n.Off)
			}
		}
	}
}

func TestSceneEditRefusesValuesThatDoNotHold(t *testing.T) {
	t.Parallel()
	dir := project(t, map[string]string{"box.tscn": "[gd_scene format=3]\n\n[node name=\"Box\" type=\"VBoxContainer\"]\n\n[node name=\"Bar\" type=\"ProgressBar\" parent=\".\"]\n"})
	for ops, want := range map[string]string{
		`[{"set":"Bar","values":{"anchors_preset":8}}]`:                 "size_flags",
		`[{"set":"Bar","values":{"value":900}}]`:                        "stays at 100",
		`[{"set":"Bar","values":{"mouse_filter":"FOCUS_ALL"}}]`:         "is not one of Stop",
		`[{"set":"Bar","values":{"process_mode":"MOUSE_FILTER_STOP"}}]`: "is not one of Inherit",
	} {
		if rep := edit(t, dir, false, "box.tscn", ops); !strings.Contains(rep.Error, want) {
			t.Errorf("%s: got %q, want %q", ops, rep.Error, want)
		}
	}
	// The order of values that limit each other does not matter.
	edit(t, dir, true, "box.tscn", `[{"set":"Bar","values":{"value":150,"max_value":200,"mouse_filter":"MOUSE_FILTER_IGNORE"}}]`)
	contains(t, read(t, dir, "box.tscn"), "value = 150.0", "mouse_filter = 2")
}

func TestInputWaitsForCondition(t *testing.T) {
	t.Parallel()
	dir := project(t, nil)
	path := filepath.Join(dir, "when.json")
	write := func(text string) {
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"ticks":120,"steps":[
		{"at":5,"press":"right"},
		{"at":5,"when":"Player:position:x","op":">","value":100,"tap":"jump"},
		{"at":110,"expect":"Player:jumps","op":"==","value":1}
	]}`)
	var rep Report
	cli(t, dir, true, &rep, "play", path)
	if x := rep.Results[0].Expects[0]; x.Step != "steps[1]" || x.Tick < 15 || x.Tick > 30 {
		t.Errorf("fired at %+v", x)
	}
	// A condition that never comes true is a failure, not a skipped input.
	write(`{"watch":["Player:position:x"],"steps":[
		{"at":5,"when":"Player:position:x","op":">","value":9999,"within":20,"tap":"jump"},
		{"at":60,"expect":"Player:jumps","op":"==","value":1}
	]}`)
	cli(t, dir, false, &rep, "play", path)
	if len(rep.Results[0].Expects) != 2 {
		t.Errorf("%+v", rep.Results[0].Expects)
	}
	rep = Report{}
	cli(t, dir, false, &rep, "play", path, "--fail-fast")
	if r := rep.Results[0]; r.Status != "stopped_at_failure" || r.Ticks != 25 || len(r.Expects) != 1 {
		t.Errorf("%+v", r)
	}
	var out strings.Builder
	printReport(&out, &rep, false)
	contains(t, out.String(), "steps[0] at tick 25: tap jump when Player:position:x > 9999", "tick 0  Player:position:x = 50")
}

func TestWhenNeedsALimit(t *testing.T) {
	t.Parallel()
	for input, want := range map[string]string{
		`{"steps":[{"at":1,"when":"A:b","op":">","value":1,"tap":"x"}]}`:            "needs within",
		`{"steps":[{"at":1,"when":"A:b","op":">","value":1,"within":5}]}`:           "exactly one",
		`{"steps":[{"at":1,"when":"A:b","op":"~","value":1,"within":5,"tap":"x"}]}`: "unknown op",
		`{"steps":[{"at":1,"when":"A:b","op":"exists","within":5,"expect":"A"}]}`:   "when applies to inputs",
	} {
		if _, err := parseScenario([]byte(input)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", input, err, want)
		}
	}
}

func TestInputBindings(t *testing.T) {
	t.Parallel()
	dir := project(t, nil)
	var rep struct{ Actions map[string][]string }
	var any map[string]json.RawMessage
	cli(t, dir, true, &any, "input", "jump", "Space", "pad:a")
	cli(t, dir, true, &any, "input", "dash", "Shift", "mouse:right", "stick:left")
	cli(t, dir, true, &any, "input", "unused", "Q")
	cli(t, dir, true, &any, "input", "unused", "--remove")
	cli(t, dir, true, &rep, "input")
	if got := rep.Actions; len(got) != 3 || strings.Join(got["jump"], " ") != "Space pad:a" ||
		strings.Join(got["dash"], " ") != "Shift mouse:right stick:left" {
		t.Fatalf("%v", got)
	}
	// The binding must work as a real key press, not only look right.
	path := filepath.Join(dir, "key.json")
	if err := os.WriteFile(path, []byte(`{"steps":[{"at":10,"key":"Space"},{"at":20,"expect":"Player:jumps","op":"==","value":1}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	var played Report
	cli(t, dir, true, &played, "play", path)
}

func TestGamepadAndMouseReachTheGame(t *testing.T) {
	t.Parallel()
	dir := project(t, nil)
	var any map[string]json.RawMessage
	cli(t, dir, true, &any, "input", "jump", "pad:a", "mouse:right")
	cli(t, dir, true, &any, "input", "right", "rstick:right")
	path := filepath.Join(dir, "pad.json")
	if err := os.WriteFile(path, []byte(`{"watch":["Playr:position","Player:jumps"],"steps":[
		{"at":10,"key":"pad:a"},
		{"at":12,"expect":"Player:jumps","op":"==","value":1},
		{"at":80,"key":"mouse:right"},
		{"at":82,"expect":"Player:jumps","op":"==","value":2},
		{"at":100,"key":"rstick:right","for":30},
		{"at":131,"expect":"Player:position:x","op":">","value":140},
		{"at":131,"expect":"Player:velocity:x","op":"==","value":0,"within":3}
	]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	var rep Report
	cli(t, dir, true, &rep, "play", path)
	if w := rep.Results[0].Warnings; len(w) != 1 || !strings.Contains(w[0], "Playr") {
		t.Errorf("%v", w)
	}
}

func TestEnterPressesTheFocusedButton(t *testing.T) {
	t.Parallel()
	dir := project(t, map[string]string{"menu.gd": "extends Control\nvar started := 0\nfunc _ready() -> void:\n\t$Start.grab_focus()\nfunc _on_start() -> void:\n\tstarted += 1\n"})
	edit(t, dir, true, "menu.tscn", `[
		{"set":".","values":{"script":"res://menu.gd"}},
		{"add":"Start","type":"Button","values":{"text":"Start"}},
		{"connect":"Start:pressed","to":".","method":"_on_start"}
	]`, "--new", "Control")
	path := filepath.Join(dir, "press.json")
	press := func(inputs ...string) {
		t.Helper()
		for _, input := range inputs {
			text := `{"scene":"res://menu.tscn","steps":[{"at":5,` + input + `},{"at":10,"expect":".:started","op":"==","value":1}]}`
			if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
			var rep Report
			cli(t, dir, true, &rep, "play", path)
		}
	}
	// With Godot's own bindings, whose device ids depend on the version.
	press(`"key":"Enter"`, `"key":"Space"`, `"tap":"ui_accept"`)
	// As the skill advises, since ui_accept has no gamepad button by default.
	var any map[string]json.RawMessage
	cli(t, dir, true, &any, "input", "ui_accept", "Enter", "Space", "pad:a")
	press(`"key":"Enter"`, `"key":"pad:a"`)
}

// inspect drops expectations, which used to shift the step numbers and crash.
func TestInspectScenarioMixingExpectAndWhen(t *testing.T) {
	t.Parallel()
	dir := project(t, nil)
	path := filepath.Join(dir, "mixed.json")
	if err := os.WriteFile(path, []byte(`{"steps":[
		{"at":5,"expect":"Player","op":"exists"},
		{"at":10,"when":"Player","op":"exists","within":20,"tap":"jump"}
	]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	var rep InspectReport
	cli(t, dir, true, &rep, "inspect", path, "--node", "Player")
	if string(rep.View.Detail.Variables["jumps"]) != "1" {
		t.Errorf("%+v", rep.View.Detail)
	}
}

func TestSetInputLeavesTheRestAlone(t *testing.T) {
	t.Parallel()
	const config = "; a comment with { and \"\nconfig_version=5\n\n[input]\n\na={\n\"x\": \"}\"\n}\nab={\n}\n\n[rendering]\n\nmethod=\"mobile\"\n"
	for _, c := range []struct{ action, value, want string }{
		{"a", "1", "; a comment with { and \"\nconfig_version=5\n\n[input]\n\na=1\nab={\n}\n\n[rendering]\n\nmethod=\"mobile\"\n"},
		{"b", "1", "; a comment with { and \"\nconfig_version=5\n\n[input]\n\na={\n\"x\": \"}\"\n}\nab={\n}\nb=1\n\n[rendering]\n\nmethod=\"mobile\"\n"},
		{"ab", "", "; a comment with { and \"\nconfig_version=5\n\n[input]\n\na={\n\"x\": \"}\"\n}\n\n[rendering]\n\nmethod=\"mobile\"\n"},
	} {
		got, _, err := setInput(config, c.action, c.value)
		if err != nil || got != c.want {
			t.Errorf("%s=%s: %v\n%s", c.action, c.value, err, got)
		}
	}
	if got, _, _ := setInput("config_version=5\n", "a", "1"); got != "config_version=5\n\n[input]\n\na=1\n" {
		t.Errorf("new section: %q", got)
	}
}

func TestChangedUIActionsAreListed(t *testing.T) {
	t.Parallel()
	dir := project(t, nil)
	var listed struct{ Actions map[string][]string }
	cli(t, dir, true, &listed, "input")
	if _, ok := listed.Actions["ui_accept"]; ok {
		t.Fatalf("Godot's own actions should not be listed: %v", listed.Actions)
	}
	var any map[string]json.RawMessage
	cli(t, dir, true, &any, "input", "ui_accept", "Enter", "Kp Enter", "pad:a")
	cli(t, dir, true, &listed, "input")
	if got := strings.Join(listed.Actions["ui_accept"], " "); got != "Enter Kp Enter pad:a" {
		t.Errorf("ui_accept: %q", got)
	}
	var rep InspectReport
	cli(t, dir, true, &rep, "inspect")
	if !slices.Contains(rep.View.Actions, "ui_accept") || slices.Contains(rep.View.Actions, "ui_cancel") {
		t.Errorf("%v", rep.View.Actions)
	}
}
