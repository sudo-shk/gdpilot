package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func edit(t *testing.T, dir string, wantOK bool, scene, ops string, extra ...string) SceneReport {
	t.Helper()
	var rep SceneReport
	cli(t, dir, wantOK, &rep, append([]string{"scene", scene, "--edit", ops}, extra...)...)
	return rep
}

func read(t *testing.T, dir, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func contains(t *testing.T, text string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if !strings.Contains(text, part) {
			t.Errorf("missing %q in:\n%s", part, text)
		}
	}
}

func TestParseOpsRejectsMistakes(t *testing.T) {
	for input, want := range map[string]string{
		`{}`:                            "must be a JSON list",
		`[]`:                            "empty",
		`[{"ad":"A"}]`:                  "unknown field",
		`[{"add":"A"}]`:                 "either type or scene",
		`[{"add":"A","set":"B"}]`:       "exactly one",
		`[{"remove":"A","parent":"B"}]`: `remove does not take "parent"`,
		`[{"set":"A"}]`:                 "values or groups",
		`[{"set":"A","values":[1]}]`:    "must be an object",
		`[{"connect":"A","to":".","method":"m"}]`: "Node:signal",
		`[{"move":"A"}]`: "parent or index",
	} {
		if _, err := parseOps([]byte(input)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", input, err, want)
		}
	}
}

const linkedScene = `[gd_scene format=3 uid="uid://b2mainabcdefg"]

[ext_resource type="Script" path="res://linked.gd" id="1_mine"]

[node name="Linked" type="Node2D" node_paths=PackedStringArray("target")]
script = ExtResource("1_mine")
target = NodePath("Old")

[node name="Old" type="Node2D" parent="."]

[node name="Child" type="Timer" parent="Old"]

[node name="Box" type="Node2D" parent="."]

[connection signal="timeout" from="Old/Child" to="." method="_on_timeout"]
`

const linkedScript = `extends Node2D
@export var target: Node2D
@export var coded := PackedInt32Array([1, 2])
@export var assigned := 1
func _init() -> void:
	assigned = 5
func _on_timeout() -> void:
	pass
`

func TestSceneEditKeepsReferencesAndIDs(t *testing.T) {
	dir := project(t, map[string]string{"linked.gd": linkedScript, "linked.tscn": linkedScene})
	edit(t, dir, true, "linked.tscn", `[{"rename":"Old","to":"New"},{"move":"New","parent":"Box"}]`)
	text := read(t, dir, "linked.tscn")
	contains(t, text, `uid="uid://b2mainabcdefg"`, `id="1_mine"`, `target = NodePath("Box/New")`,
		`[node name="Child" type="Timer" parent="Box/New"`, `from="Box/New/Child" to="." method="_on_timeout"`)
	for _, leaked := range []string{"coded", "assigned"} {
		if strings.Contains(text, leaked) {
			t.Errorf("%s was saved, though only code sets it:\n%s", leaked, text)
		}
	}
	edit(t, dir, true, "linked.tscn", `[{"set":".","values":{"assigned":9,"coded":[3]}}]`)
	contains(t, read(t, dir, "linked.tscn"), "assigned = 9", "coded = PackedInt32Array(3)")
	var rep CheckReport
	cli(t, dir, true, &rep, "check")
}

func TestSceneEditValues(t *testing.T) {
	dir := project(t, map[string]string{"coin.gd": "class_name Coin\nextends Area2D\n@export var value := 1\n"})
	edit(t, dir, true, "main.tscn", `[
		{"add":"Gold","type":"Coin","parent":"Floor","values":{"value":7,"position":[1,2]},"groups":["coins"]},
		{"add":"Body","type":"CharacterBody2D","values":{"motion_mode":"floating"}},
		{"add":"Shape","type":"CollisionShape2D","parent":"Body","values":{"shape":{"new":"CircleShape2D","radius":4}}},
		{"set":"Body/Shape","values":{"shape:radius":9,"position:y":3}},
		{"set":"Button","values":{"modulate":"#ff0000","text":"Play"}},
		{"add":"Extra","scene":"res://drift.tscn","index":0}
	]`)
	contains(t, read(t, dir, "main.tscn"), "value = 7", "position = Vector2(1, 2)", `groups=["coins"]`, "motion_mode = 1",
		"radius = 9.0", "position = Vector2(0, 3)", "modulate = Color(1, 0, 0, 1)", `text = "Play"`, `[node name="Extra" parent="."`)
}

func TestSceneEditIsAllOrNothing(t *testing.T) {
	dir := project(t, nil)
	before := read(t, dir, "main.tscn")
	for ops, want := range map[string]string{
		`[{"remove":"Coin"},{"set":"Playr","values":{"position":[1,2]}}]`:  "did you mean 'Player'",
		`[{"set":"Player","values":{"positon":[1,2]}}]`:                    "did you mean 'position'",
		`[{"set":"Player","values":{"position":"left"}}]`:                  "expected [x, y]",
		`[{"set":"Player/Shape","values":{"shape":{"new":"BoxShape3D"}}}]`: "expected a Shape2D",
		`[{"set":"Player","values":{"script":"res://absent.gd"}}]`:         "no resource at",
		`[{"add":"X","type":"CharacterBody"}]`:                             "did you mean 'CharacterBody",
		`[{"add":"Coin","type":"Node"}]`:                                   "already has a child",
		`[{"connect":"Button:presed","to":".","method":"_ready"}]`:         "did you mean 'pressed'",
		`[{"connect":"Button:pressed","to":".","method":"nope"}]`:          "no method 'nope'",
		`[{"move":"Player","parent":"Player/Shape"}]`:                      "inside itself",
		`[{"remove":"."}]`: "root node",
	} {
		rep := edit(t, dir, false, "main.tscn", ops)
		if rep.Op == nil || !strings.Contains(rep.Error, want) {
			t.Errorf("%s: got %q, want %q", ops, rep.Error, want)
		}
	}
	edit(t, dir, true, "main.tscn", `[{"remove":"Coin"}]`, "--dry-run")
	if read(t, dir, "main.tscn") != before {
		t.Error("the scene changed")
	}
}

func TestSceneEditWarnsAboutAnimationTracks(t *testing.T) {
	dir := project(t, map[string]string{"anim.tscn": `[gd_scene format=3]

[sub_resource type="Animation" id="a"]
tracks/0/type = "value"
tracks/0/path = NodePath("Door:position")
tracks/0/interp = 1
tracks/0/keys = {"times": PackedFloat32Array(0), "transitions": PackedFloat32Array(1), "update": 0, "values": [Vector2(0, 0)]}

[sub_resource type="AnimationLibrary" id="l"]
_data = {&"open": SubResource("a")}

[node name="Root" type="Node2D"]

[node name="Door" type="Node2D" parent="."]

[node name="Player" type="AnimationPlayer" parent="."]
libraries = {&"": SubResource("l")}
`})
	rep := edit(t, dir, true, "anim.tscn", `[{"rename":"Door","to":"Gate"}]`)
	contains(t, strings.Join(rep.Warnings, "\n"), "open/Door:position")
	contains(t, read(t, dir, "anim.tscn"), `NodePath("Door:position")`)
}

// A whole game from an empty directory, with no editor and no hand-written scene.
func TestBuildGameFromNothing(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	dir := t.TempDir()
	write := func(name, text string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("project.godot", "config_version=5\n\n[application]\n\nrun/main_scene=\"res://levels/one.tscn\"\n")
	write("level.gd", "extends Node2D\nvar count := 0\nfunc _on_go() -> void:\n\tcount += 1\n\t$Label.text = str(count)\n")
	edit(t, dir, true, "levels/one.tscn", `[
		{"set":".","values":{"script":"res://level.gd"}},
		{"add":"Label","type":"Label"},
		{"add":"Go","type":"Button","values":{"text":"Go","position":[200,100],"size":[80,40]}},
		{"connect":"Go:pressed","to":".","method":"_on_go"}
	]`, "--new", "Node2D")
	contains(t, read(t, dir, "levels/one.tscn"), `uid="uid://`, `[node name="One" type="Node2D"`)
	var checked CheckReport
	cli(t, dir, true, &checked, "check")
	write("play.json", `{"steps":[{"at":5,"click":"text:Go"},{"at":10,"expect":"Label:text","op":"==","value":"1"}]}`)
	var played Report
	cli(t, dir, true, &played, "play", filepath.Join(dir, "play.json"))
}

func TestAPI(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	for name, want := range map[string]string{
		"CharacterBody2D.move_and_slide": "CharacterBody2D.move_and_slide",
		"Sprite2D.position":              "Node2D.position", // inherited
		"lerp":                           "@GlobalScope.lerp",
		"@export_range":                  "@GDScript.@export_range",
	} {
		var rep APIReport
		cli(t, "testdata/platformer", true, &rep, "api", name)
		if len(rep.Members) == 0 || rep.Members[0].Name != want || rep.Members[0].Summary == "" {
			t.Errorf("%s: %+v", name, rep.Members)
		}
	}
	var rep APIReport
	cli(t, "testdata/platformer", true, &rep, "api", "timer")
	if rep.Class == nil || rep.Class.Name != "Timer" || len(rep.Class.Signals) != 1 {
		t.Errorf("%+v", rep.Class)
	}
	rep = APIReport{}
	cli(t, "testdata/platformer", false, &rep, "api", "CharacterBody2D.move_and_slid")
	if len(rep.Suggestions) == 0 || rep.Suggestions[0] != "CharacterBody2D.move_and_slide" {
		t.Errorf("%v", rep.Suggestions)
	}
	cli(t, "testdata/platformer", true, &rep, "api", "--search", "camera", "shake")
}

func TestPlainText(t *testing.T) {
	in := "\n\t\tUse [method Node.add_child] with [param node] and [Node2D].\n\t\t[codeblocks]\n\t\t[gdscript]\n\t\tif ok:\n\t\t\tgo()\n\t\t[/gdscript]\n\t\t[csharp]\n\t\tGo();\n\t\t[/csharp]\n\t\t[/codeblocks]\n\t"
	got := plainText(in)
	contains(t, got, "Use `Node.add_child()` with `node` and Node2D.", "if ok:\n\tgo()")
	if strings.Contains(got, "Go();") {
		t.Errorf("C# was kept: %s", got)
	}
}
