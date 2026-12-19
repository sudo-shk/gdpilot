package main

import (
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// needScreen skips a test when no virtual display can be started, unless
// GDPILOT_NEED_SCREEN is set, as it is in CI.
func needScreen(t *testing.T) {
	t.Helper()
	for _, bin := range []string{"Xvfb", "sway"} {
		if _, err := exec.LookPath(bin); err == nil {
			return
		}
	}
	if os.Getenv("GDPILOT_NEED_SCREEN") != "" {
		t.Fatal(noDisplay)
	}
	t.Skip(noDisplay)
}

func pngSize(t *testing.T, file string) (int, int) {
	t.Helper()
	f, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	img, err := png.Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	return img.Bounds().Dx(), img.Bounds().Dy()
}

func TestScreenshots(t *testing.T) {
	t.Parallel()
	needScreen(t)
	dir := project(t, nil)
	// Collision shapes are not drawn, so the player needs something to see.
	edit(t, dir, true, "main.tscn", `[{"add":"Look","type":"ColorRect","parent":"Player","values":{"size":[20,40],"color":"red"}}]`)
	shots := filepath.Join(t.TempDir(), "out")
	r := playText(t, dir, true, `{"steps":[
		{"at":5,"shot":"start"},
		{"at":10,"press":"right"},
		{"at":60,"expect":"Player:position:x","op":">","value":100,"then":[{"at":0,"shot":"moved"}]}
	]}`, "--shots", shots, "--repeat", "2")
	if len(r.Shots) != 2 || filepath.Base(r.Shots[1]) != "scenario-moved.png" {
		t.Fatalf("%v", r.Shots)
	}
	for _, file := range r.Shots {
		if w, h := pngSize(t, file); w != 1152 || h != 648 {
			t.Errorf("%s is %dx%d", file, w, h)
		}
	}
	// The second picture must show the player somewhere else.
	a, _ := os.ReadFile(r.Shots[0])
	b, _ := os.ReadFile(r.Shots[1])
	if string(a) == string(b) {
		t.Error("both screenshots are the same")
	}

	file := filepath.Join(t.TempDir(), "now.png")
	var rep InspectReport
	cli(t, dir, true, &rep, "inspect", "--at", "20", "--shot", file)
	if w, h := pngSize(t, file); w != 1152 || h != 648 || rep.Tick != 20 {
		t.Errorf("%dx%d at tick %d", w, h, rep.Tick)
	}
}

func TestShotNamesAndSeeds(t *testing.T) {
	t.Parallel()
	if _, err := parseScenario([]byte(`{"steps":[{"at":1,"shot":"a b"}]}`)); err == nil || !strings.Contains(err.Error(), "letters, digits") {
		t.Errorf("%v", err)
	}
	if _, err := parseScenario([]byte(`{"steps":[{"at":1,"shot":"a","within":3}]}`)); err == nil || !strings.Contains(err.Error(), "only at") {
		t.Errorf("%v", err)
	}
	s, err := parseScenario([]byte(`{"ticks":5,"steps":[{"at":4,"shot":"end"}]}`))
	if err != nil || !s.shots {
		t.Fatalf("%v", err)
	}
	if _, err := parseScenario([]byte(`{"ticks":4,"steps":[{"at":4,"shot":"end"}]}`)); err == nil {
		t.Error("a shot at the last tick is never drawn")
	}
	dir := t.TempDir()
	work := []Job{{Name: "tests/jump.json", Scenario: &Scenario{Seed: 3, shots: true}}, {Name: "b.json", Scenario: &Scenario{}}}
	if err := nameShots(work, dir, true); err != nil || work[0].Shots != filepath.Join(dir, "jump-seed3")+"-" || work[1].Shots != "" {
		t.Errorf("%+v %v", work, err)
	}
}
