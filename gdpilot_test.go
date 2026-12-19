package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseScenarioRejectsMistakes(t *testing.T) {
	cases := map[string]string{
		`{"stepz":[]}`:         "unknown field",
		`{"steps":[{"at":1}]}`: "exactly one",
		`{"steps":[{"at":1,"tap":"a","press":"b"}]}`:             "exactly one",
		`{"steps":[{"at":1,"expect":"A:b","op":"=","value":1}]}`: "unknown op",
		`{"steps":[{"at":1,"expect":"A:b","op":"=="}]}`:          "needs a value",
		`{"steps":[{"at":1,"expect":"A","op":"==","value":1}]}`:  "needs a property",
		`{"steps":[{"at":1,"click":[1]}]}`:                       "click takes",
		`{"ticks":5,"steps":[{"at":9,"press":"a"}]}`:             "ticks is 5",
		`{} {}`: "unexpected content",
	}
	for input, want := range cases {
		if _, err := parseScenario([]byte(input)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", input, err, want)
		}
	}
}

func TestParseScenarioInfersTicks(t *testing.T) {
	s, err := parseScenario([]byte(`{"steps":[{"at":5,"tap":"a"},{"at":6,"expect":"A:b","op":"==","value":1,"within":10}]}`))
	if err != nil || s.Ticks != 16 || s.Steps[0].For != 2 {
		t.Fatalf("got %+v, %v", s, err)
	}
}

func TestParseSeeds(t *testing.T) {
	if got, err := parseSeeds("3..5"); err != nil || len(got) != 3 || got[2] != 5 {
		t.Fatalf("got %v, %v", got, err)
	}
	for _, bad := range []string{"x", "5..3", "1.."} {
		if _, err := parseSeeds(bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

// report runs the CLI against the fixture game with a real Godot.
func report(t *testing.T, wantOK bool, args ...string) Report {
	t.Helper()
	if _, err := exec.LookPath("godot"); err != nil {
		t.Skip("godot not installed")
	}
	var out, errOut bytes.Buffer
	ok, err := run(t.Context(), append(args, "--project", "testdata/platformer", "--json"), &out, &errOut)
	if err != nil {
		t.Fatalf("%v\n%s", err, errOut.String())
	}
	var rep Report
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	if ok != wantOK || rep.OK != wantOK {
		t.Fatalf("ok = %v, want %v\n%s", ok, wantOK, out.String())
	}
	return rep
}

func TestPlaythroughPassesAcrossSeedsWithoutDrift(t *testing.T) {
	rep := report(t, true, "swarm", "testdata/scenarios", "--seeds", "1..5", "--repeat", "3")
	if rep.Runs != 15 || rep.Passed != 15 {
		t.Fatalf("passed %d of %d", rep.Passed, rep.Runs)
	}
}

func TestScriptErrorFailsRun(t *testing.T) {
	r := report(t, false, "play", "testdata/bad/script_error.json").Results[0]
	if len(r.Errors) != 1 || r.Errors[0].At != "res://broken.gd:7" {
		t.Fatalf("errors: %+v", r.Errors)
	}
}

func TestWrongChecksExplainThemselves(t *testing.T) {
	r := report(t, false, "play", "testdata/bad/wrong_checks.json").Results[0]
	if !strings.Contains(r.Expects[0].Reason, "'hp' not found") || string(r.Expects[1].Actual) != "0" {
		t.Fatalf("expects: %+v", r.Expects)
	}
	if len(r.Errors) == 0 || !strings.Contains(r.Errors[0].Message, "unknown input action 'jmp'") {
		t.Fatalf("errors: %+v", r.Errors)
	}
}

func TestHangTimesOut(t *testing.T) {
	r := report(t, false, "play", "testdata/bad/hang.json", "--timeout", "3s").Results[0]
	if r.Status != "timeout" {
		t.Fatalf("status %s", r.Status)
	}
	if len(r.Warnings) == 0 || !strings.Contains(r.Warnings[0], "stopped after 3s at about tick 0 of 20") {
		t.Fatalf("no hint to raise --timeout: %q", r.Warnings)
	}
}

func TestTimeoutSaysHowFarItGot(t *testing.T) {
	r := report(t, false, "play", "testdata/bad/slow.json", "--timeout", "4s").Results[0]
	if r.Status != "timeout" || r.Ticks < 10 || len(r.Expects) != 1 || !r.Expects[0].OK {
		t.Fatalf("status %s at tick %d, expects %+v", r.Status, r.Ticks, r.Expects)
	}
	contains(t, strings.Join(r.Warnings, "\n"), fmt.Sprintf("at about tick %d of 600", r.Ticks), `"timeout": "5m"`)
}

func TestScenarioCanAskForMoreTime(t *testing.T) {
	file := filepath.Join(t.TempDir(), "slow.json")
	if err := os.WriteFile(file, []byte(`{"scene":"res://slow.tscn","ticks":40,"timeout":"1m"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	report(t, true, "play", file, "--timeout", "1s")
	if _, err := parseScenario([]byte(`{"timeout":"5"}`)); err == nil || !strings.Contains(err.Error(), `"5m"`) {
		t.Errorf("a timeout without a unit was accepted: %v", err)
	}
}

func TestInspectShotSaysWhyItTimedOut(t *testing.T) {
	if _, err := exec.LookPath("godot"); err != nil {
		t.Skip("godot not installed")
	}
	shot := filepath.Join(t.TempDir(), "x.png")
	_, err := run(t.Context(), []string{"inspect", "--project", "testdata/platformer", "--scene", "slow.tscn",
		"--at", "600", "--shot", shot, "--timeout", "3s"}, &bytes.Buffer{}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "--timeout 5m") {
		t.Fatalf("got %v", err)
	}
}

func TestMissingSceneFails(t *testing.T) {
	if r := report(t, false, "play", "testdata/bad/no_scene.json").Results[0]; r.Status != "scene_failed" {
		t.Fatalf("status %s", r.Status)
	}
}

func TestDriftNamesTheValue(t *testing.T) {
	rep := report(t, false, "play", "testdata/bad/drift.json", "--repeat", "2")
	if len(rep.Drift) != 1 || len(rep.Drift[0].Values) != 2 ||
		rep.Drift[0].Values[0].State != "/root/Main:model" || rep.Drift[0].Values[1].State != "/root/Main:wall_clock" {
		t.Fatalf("drift: %+v", rep.Drift)
	}
}

func TestWarnsAboutACustomMainLoop(t *testing.T) {
	dir := project(t, map[string]string{"loop.gd": "class_name MyLoop\nextends SceneTree\n"})
	config := filepath.Join(dir, "project.godot")
	data, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	data = []byte(strings.Replace(string(data), "[application]\n", "[application]\n\nrun/main_loop_type=\"MyLoop\"\n", 1))
	if err := os.WriteFile(config, data, 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr strings.Builder
	if _, err := run(context.Background(), []string{"check", "--project", dir}, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	contains(t, stderr.String(), "replaces the main loop with MyLoop")
}
