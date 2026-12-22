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

const painter = `extends Node2D
var ticks := 0
var drawn := 0
var on_screen := false
func _ready() -> void:
	var rect := ColorRect.new()
	rect.size = Vector2(300, 300)
	rect.material = ShaderMaterial.new()
	rect.material.shader = Shader.new()
	rect.material.shader.code = "shader_type canvas_item; void fragment() { COLOR = vec4(fract(TIME * 0.1), 0.0, 0.0, 1.0); }"
	add_child(rect)
	if FileAccess.file_exists("res://notify"):
		var notifier := VisibleOnScreenNotifier2D.new()
		notifier.position = Vector2(50, 50)
		notifier.screen_entered.connect(func() -> void: on_screen = true)
		add_child(notifier)
func _physics_process(_delta: float) -> void:
	ticks += 1
	drawn = Engine.get_frames_drawn()
	position.x = ticks
`

// Only the frames that a shot needs are drawn, and the pictures stay the same.
func TestShotsSkipOtherFrames(t *testing.T) {
	t.Parallel()
	needScreen(t)
	dir := project(t, map[string]string{
		"main.gd":   painter,
		"main.tscn": "[gd_scene format=3]\n\n[ext_resource type=\"Script\" path=\"res://main.gd\" id=\"1\"]\n\n[node name=\"Main\" type=\"Node2D\"]\nscript = ExtResource(\"1\")\n",
	})
	shoot := func(all, drawn string) []string {
		return playText(t, dir, true, `{"draw_every_frame":`+all+`,"steps":[
			{"at":0,"shot":"first"},
			{"at":200,"shot":"a"},
			{"at":200,"shot":"b"},
			{"at":250,"expect":".:ticks","op":">=","value":300,"within":100,"then":[{"at":0,"shot":"late"}]},
			{"at":310,"expect":".:drawn","op":"`+drawn+`","value":100}
		]}`, "--shots", filepath.Join(t.TempDir(), "out")).Shots
	}
	few, all := shoot("false", "<"), shoot("true", ">")
	if len(few) != 4 || len(all) != 4 {
		t.Fatalf("%v %v", few, all)
	}
	for i := range few {
		a, _ := os.ReadFile(few[i])
		b, _ := os.ReadFile(all[i])
		if len(a) == 0 || string(a) != string(b) {
			t.Errorf("%s differs from the one taken while drawing every frame", filepath.Base(few[i]))
		}
	}
	// A screen notifier can change the game, and works only while frames are drawn.
	writeFile(t, dir, "notify", "")
	playText(t, dir, true, `{"steps":[
		{"at":20,"expect":".:on_screen","op":"==","value":true},
		{"at":200,"expect":".:drawn","op":">","value":100},
		{"at":201,"shot":"end"}
	]}`, "--shots", filepath.Join(t.TempDir(), "out"))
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
