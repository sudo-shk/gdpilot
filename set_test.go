package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const bot = `extends Node
@export var skill := "strong"
@export_enum("Calm", "Wild") var mood := 0
@export var risk := 5
@export var target: Node
@export_range(0, 10) var level: int = 1:
	set(value):
		level = clampi(value, 0, 10)
var place := Vector2(1, 2)
var ready_with := ""
func _ready() -> void:
	ready_with = "%s %d" % [skill, risk]
`

func botProject(t *testing.T) string {
	dir := project(t, map[string]string{
		"bot.gd":   bot,
		"state.gd": "extends Node\nvar coins := 0\nvar at_ready := 0\nfunc _ready() -> void:\n\tat_ready = coins\n",
	})
	config := read(t, dir, "project.godot")
	writeFile(t, dir, "project.godot", config+"\n[autoload]\n\nState=\"*res://state.gd\"\n")
	edit(t, dir, true, "main.tscn", `[{"add":"Bot","type":"Node","values":{"script":"res://bot.gd"}}]`)
	return dir
}

func TestSetAtTheStart(t *testing.T) {
	t.Parallel()
	dir := botProject(t)
	before := read(t, dir, "main.tscn")
	r := playText(t, dir, true, `{
		"set": {"Bot:skill": "weak", "Bot:risk": 0, "Bot:mood": "Wild", "Bot:target": "Player", "Bot:place:x": 7,
			".:score": 3, "/root/State:coins": 500, "Player:position": [80, 270]},
		"steps": [
			{"at": 0, "expect": "Bot:ready_with", "op": "==", "value": "weak 0"},
			{"at": 0, "expect": "Bot:mood", "op": "==", "value": 1},
			{"at": 0, "expect": "Bot:target", "op": "==", "value": "<CharacterBody2D>"},
			{"at": 0, "expect": "Bot:place", "op": "==", "value": [7, 2]},
			{"at": 0, "expect": ".:score", "op": "==", "value": 3},
			{"at": 0, "expect": "/root/State:at_ready", "op": "==", "value": 500},
			{"at": 0, "expect": "Player:position:x", "op": "==", "value": 80}
		]}`, "--repeat", "2")
	contains(t, strings.Join(r.Set, "\n"), `Bot:skill = "weak" at the start`)
	if read(t, dir, "main.tscn") != before {
		t.Error("the scene file changed")
	}
}

func TestSetStep(t *testing.T) {
	t.Parallel()
	dir := botProject(t)
	// The last step still happens, and the one in then waits for its condition.
	r := playText(t, dir, true, `{"steps": [
		{"at": 5, "set": "/root/State:coins", "value": 500},
		{"at": 5, "expect": "/root/State:coins", "op": "==", "value": 500, "within": 1, "then": [
			{"at": 2, "set": "Bot:place", "value": [3, 4]},
			{"at": 3, "expect": "Bot:place", "op": "==", "value": [3, 4]}
		]},
		{"at": 20, "set": "Bot:risk", "value": 1}
	]}`)
	if r.Ticks != 21 {
		t.Errorf("ended at %d", r.Ticks)
	}
	contains(t, strings.Join(r.Set, "\n"), "Bot:place = [3,4] in steps[1].then[0]")
}

func TestSetFailuresFailTheRun(t *testing.T) {
	t.Parallel()
	dir := botProject(t)
	cases := []struct{ target, value, want string }{
		{"Bott:risk", `1`, "did you mean 'Bot'"},
		{"/root/Stat:coins", `1`, "no node '/root/Stat'"},
		{"Bot:rsk", `1`, "did you mean 'risk'"},
		{"Bot:risk", `"high"`, "risk"},
		{"Bot:level", `99`, "does not accept"},
		{"Bot:place:z", `1`, "cannot set Bot:place:z"},
	}
	// allow_errors must not hide that the scenario did not do what it says.
	tests := filepath.Join(dir, "tests")
	if err := os.Mkdir(tests, 0o755); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{}
	for i, c := range cases {
		start, step := fmt.Sprintf("start%d.json", i), fmt.Sprintf("step%d.json", i)
		writeFile(t, tests, start, `{"allow_errors": [".*"], "set": {"`+c.target+`": `+c.value+`}}`)
		writeFile(t, tests, step, `{"allow_errors": [".*"], "steps": [{"at": 3, "set": "`+c.target+`", "value": `+c.value+`}]}`)
		want[start], want[step] = c.want, c.want
	}
	var rep Report
	cli(t, dir, false, &rep, "play", tests)
	if len(rep.Results) != len(want) {
		t.Fatalf("%d runs, want %d", len(rep.Results), len(want))
	}
	for _, r := range rep.Results {
		name := filepath.Base(r.Scenario)
		if r.OK || len(r.Errors) != 1 || !strings.Contains(r.Errors[0].Message, want[name]) {
			t.Errorf("%s: ok %v, %+v, want %q", name, r.OK, r.Errors, want[name])
		}
		if strings.HasPrefix(name, "start") && r.Status != "set_failed" {
			t.Errorf("%s: %s", name, r.Status)
		}
	}
}

func TestParseSet(t *testing.T) {
	t.Parallel()
	for input, want := range map[string]string{
		`{"set":{"Bot":1}}`:                                                 "needs a node and a property",
		`{"set":{":risk":1}}`:                                               "needs a node and a property",
		`{"steps":[{"at":1,"set":"Bot","value":1}]}`:                        "needs a node and a property",
		`{"steps":[{"at":1,"set":"Bot:risk"}]}`:                             "set needs a value",
		`{"steps":[{"at":1,"set":"Bot:risk","value":1,"within":5}]}`:        "in the then of an expect",
		`{"steps":[{"at":1,"set":"Bot:risk","value":1,"tap":"a"}]}`:         "exactly one",
		`{"ticks":3,"steps":[{"at":3,"set":"Bot:risk","value":1}]}`:         "ticks is 3",
		`{"steps":[{"at":1,"set":"Bot:risk","value":1,"then":[{"at":1}]}]}`: "exactly one",
	} {
		if _, err := parseScenario([]byte(input)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", input, err, want)
		}
	}
}

func TestRecordKeepsWhatWasSet(t *testing.T) {
	t.Parallel()
	dir, godot := recorder(t)
	from := writeFile(t, dir, "from.json", `{"set":{".:score":3},"steps":[{"at":5,"set":"Player:jumps","value":4},{"at":40,"key":"Q"}]}`)
	out := filepath.Join(dir, "played.json")
	var rep SessionReport
	cli(t, dir, true, &rep, "run", "--record", out, "--from", from, "--godot", godot)
	s, err := loadScenario(out)
	if err != nil || !rep.Replay.Matches || string(s.Set[".:score"]) != "3" || s.Steps[0].Set != "Player:jumps" {
		t.Fatalf("%v %+v\n%s", err, rep.Replay, read(t, dir, "played.json"))
	}
}

// A project's warning settings apply to the scripts gdpilot injects.
func TestWarningsAsErrors(t *testing.T) {
	t.Parallel()
	config := "config_version=5\n\n[application]\n\nrun/main_scene=\"res://main.tscn\"\n\n[debug]\n\n"
	for name := range strings.FieldsSeq(`unassigned_variable unassigned_variable_op_assign unused_variable
		unused_local_constant unused_private_class_variable unused_parameter unused_signal shadowed_variable
		shadowed_variable_base_class shadowed_global_identifier unreachable_code unreachable_pattern
		standalone_expression standalone_ternary incompatible_ternary untyped_declaration inferred_declaration
		unsafe_property_access unsafe_method_access unsafe_cast unsafe_call_argument unsafe_void_return
		return_value_discarded static_called_on_instance missing_tool redundant_static_unload redundant_await
		missing_await assert_always_true assert_always_false integer_division narrowing_conversion
		int_as_enum_without_cast int_as_enum_without_match enum_variable_without_default empty_file
		deprecated_keyword confusable_identifier confusable_local_declaration confusable_local_usage
		confusable_capture_reassignment confusable_temporary_modification`) {
		config += "gdscript/warnings/" + name + "=2\n"
	}
	dir := t.TempDir()
	writeFile(t, dir, "project.godot", config)
	writeFile(t, dir, "main.tscn", "[gd_scene format=3]\n\n[node name=\"Main\" type=\"Node2D\"]\n")
	var rep CheckReport
	cli(t, dir, true, &rep, "check")
	playText(t, dir, true, `{"set":{".:rotation":1},"steps":[{"at":1,"key":"K"},{"at":2,"expect":".:rotation","op":"==","value":1}]}`)
	edit(t, dir, true, "main.tscn", `[{"add":"Child","type":"Node"}]`)
	var out map[string]json.RawMessage
	cli(t, dir, true, &out, "input", "jump", "Space")
	// The project's own code still answers to its settings.
	writeFile(t, dir, "loose.gd", "extends Node\nvar x = 1\n")
	cli(t, dir, false, &rep, "check")
}
