package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const quitter = `extends Node2D
var phase := "title"
var ticks := 0
func _physics_process(_delta: float) -> void:
	ticks += 1
	if phase == "play" and ticks == 40:
		phase = "over"
func _unhandled_key_input(event: InputEvent) -> void:
	if not event.is_pressed():
		return
	if event.keycode == KEY_S:
		phase = "play"
		ticks = 0
	if event.keycode == KEY_Q:
		get_tree().quit()
`

func playText(t *testing.T, dir string, wantOK bool, text string, extra ...string) *Result {
	t.Helper()
	path := filepath.Join(dir, "scenario.json")
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	var rep Report
	cli(t, dir, wantOK, &rep, append([]string{"play", path}, extra...)...)
	return rep.Results[0]
}

func quitterProject(t *testing.T) string {
	return project(t, map[string]string{
		"main.gd":   quitter,
		"main.tscn": "[gd_scene format=3]\n\n[ext_resource type=\"Script\" path=\"res://main.gd\" id=\"1\"]\n\n[node name=\"Main\" type=\"Node2D\"]\nscript = ExtResource(\"1\")\n",
	})
}

func TestThenFollowsWhatCameTrue(t *testing.T) {
	t.Parallel()
	dir := quitterProject(t)
	r := playText(t, dir, true, `{"steps":[
		{"at":5,"key":"S"},
		{"at":5,"expect":".:phase","op":"==","value":"over","within":2000,"then":[
			{"at":3,"key":"S"},
			{"at":4,"expect":".:phase","op":"==","value":"play","then":[
				{"at":0,"when":".:ticks","op":">=","value":10,"within":20,"key":"Q"},
				{"at":0,"expect_quit":true,"within":40}
			]}
		]}
	]}`, "--repeat", "3")
	if r.Status != "quit_as_expected" || r.Ticks > 70 {
		t.Errorf("%s after %d ticks", r.Status, r.Ticks)
	}
	var steps []string
	for _, x := range r.Expects {
		steps = append(steps, x.Step)
	}
	if got := strings.Join(steps, " "); got != "steps[1] steps[1].then[1] steps[1].then[1].then[0] steps[1].then[1].then[1]" {
		t.Errorf("settled: %s", got)
	}
}

func TestThenStepsFailAndAreSkipped(t *testing.T) {
	t.Parallel()
	dir := quitterProject(t)
	r := playText(t, dir, false, `{"steps":[
		{"at":5,"expect":".:phase","op":"==","value":"title","then":[{"at":2,"expect":".:phase","op":"==","value":"nope"}]},
		{"at":5,"expect":".:phase","op":"==","value":"over","within":10,"then":[{"at":2,"key":"S"}]}
	]}`)
	var failed []string
	for _, x := range r.Expects {
		if !x.OK {
			failed = append(failed, x.Step+" "+x.Check)
		}
	}
	contains(t, strings.Join(failed, "\n"), "steps[0].then[0]", "after steps[0] came true", "steps[1] .:phase", "its 1 then steps did not run")
}

func TestExpectQuit(t *testing.T) {
	t.Parallel()
	dir := quitterProject(t)
	playText(t, dir, true, `{"steps":[{"at":5,"key":"Q"},{"at":5,"expect_quit":true,"within":10}]}`)
	// Not quitting, quitting too soon, and quitting before other steps all fail.
	r := playText(t, dir, false, `{"steps":[{"at":5,"expect_quit":true,"within":10}]}`)
	if r.Expects[0].Reason != "the game did not quit" {
		t.Errorf("%+v", r.Expects)
	}
	if r := playText(t, dir, false, `{"steps":[{"at":5,"key":"Q"},{"at":30,"expect_quit":true,"within":10}]}`); r.Status != "quit_early" {
		t.Errorf("%s", r.Status)
	}
	playText(t, dir, false, `{"steps":[{"at":5,"key":"Q"},{"at":5,"expect_quit":true,"within":10},{"at":40,"expect":".","op":"exists"}]}`)
}

func TestRunsEndWhenSettledUnlessTicksAreGiven(t *testing.T) {
	t.Parallel()
	dir := quitterProject(t)
	const step = `"steps":[{"at":5,"expect":".","op":"exists","within":500}]}`
	if r := playText(t, dir, true, `{`+step); r.Ticks != 5 {
		t.Errorf("ended at %d", r.Ticks)
	}
	if r := playText(t, dir, true, `{"ticks":600,`+step); r.Ticks != 600 {
		t.Errorf("ended at %d", r.Ticks)
	}
}

func TestInspectFollowsThen(t *testing.T) {
	t.Parallel()
	dir := quitterProject(t)
	path := filepath.Join(dir, "then.json")
	if err := os.WriteFile(path, []byte(`{"steps":[{"at":5,"expect":".","op":"exists","then":[{"at":2,"key":"S"}]}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	var rep InspectReport
	cli(t, dir, true, &rep, "inspect", path, "--node", ".", "--at", "20")
	if got := string(rep.View.Detail.Variables["phase"]); got != `"play"` || rep.Tick != 20 {
		t.Errorf("%s at %d", got, rep.Tick)
	}
}

func TestParseThen(t *testing.T) {
	t.Parallel()
	s, err := parseScenario([]byte(`{"steps":[{"at":5,"expect":"A","op":"exists","within":10,"then":[{"at":7,"tap":"x","for":3}]}]}`))
	if err != nil || s.Ticks != 25 || s.all[1].path != "steps[0].then[0]" {
		t.Fatalf("%+v, %v", s, err)
	}
	for input, want := range map[string]string{
		`{"steps":[{"at":1,"tap":"x","then":[{"at":1,"tap":"y"}]}]}`:                              "then belongs on",
		`{"steps":[{"at":1,"expect_quit":true,"then":[{"at":1,"tap":"y"}]}]}`:                     "then belongs on",
		`{"steps":[{"at":1,"expect_quit":true,"value":1}]}`:                                       "only at and within",
		`{"steps":[{"at":1,"expect":"A","op":"exists","then":[{"at":1,"expect":"B","op":"?"}]}]}`: "steps[0].then[0]: unknown op",
		`{"ticks":10,"steps":[{"at":5,"expect":"A","op":"exists","then":[{"at":9,"tap":"y"}]}]}`:  "ticks is 10",
	} {
		if _, err := parseScenario([]byte(input)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", input, err, want)
		}
	}
}
