package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// cli runs a command on a project with a real Godot and decodes its report.
func cli(t *testing.T, project string, wantOK bool, out any, args ...string) {
	t.Helper()
	if _, err := exec.LookPath("godot"); err != nil {
		t.Skip("godot not installed")
	}
	var stdout, stderr bytes.Buffer
	ok, err := run(t.Context(), append(args, "--project", project, "--json"), &stdout, &stderr)
	if err != nil {
		t.Fatalf("%v\n%s", err, stderr.String())
	}
	if ok != wantOK {
		t.Fatalf("ok = %v, want %v\n%s", ok, wantOK, stdout.String())
	}
	if err := json.Unmarshal(stdout.Bytes(), out); err != nil {
		t.Fatal(err)
	}
}

// project copies the fixture game and adds files to it.
func project(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	sources, err := filepath.Glob("testdata/platformer/*.*")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range sources {
		data, err := os.ReadFile(path)
		if err != nil {
			continue // .godot is a directory
		}
		files := filepath.Join(dir, filepath.Base(path))
		if err := os.WriteFile(files, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func find(rep CheckReport, phase, at, message string) bool {
	for _, f := range rep.Findings {
		if f.Phase == phase && strings.Contains(f.At+" "+f.File, at) && strings.Contains(f.Message, message) {
			return true
		}
	}
	return false
}

func TestCheckPassesCleanProject(t *testing.T) {
	t.Parallel()
	var rep CheckReport
	cli(t, project(t, nil), true, &rep, "check")
	if rep.Files != 10 || !rep.Booted {
		t.Fatalf("%+v", rep)
	}
}

func TestCheckFindsEveryBrokenFileAtOnce(t *testing.T) {
	t.Parallel()
	dir := project(t, map[string]string{
		"syntax.gd":  "extends Node\nfunc _ready() -> void\n\tpass\n",
		"unknown.gd": "extends Node\n\n\nfunc _ready() -> void:\n\tnot_a_function()\n",
		"types.gd":   "extends Node\nvar n: int = \"text\"\n",
		"lost.tscn":  "[gd_scene format=3]\n\n[ext_resource type=\"PackedScene\" path=\"res://missing.tscn\" id=\"1\"]\n\n[node name=\"Lost\" type=\"Node\"]\n\n[node name=\"Child\" parent=\".\" instance=ExtResource(\"1\")]\n",
	})
	var rep CheckReport
	cli(t, dir, false, &rep, "check")
	for _, want := range [][2]string{
		{"syntax.gd:3", "Parse Error"}, {"unknown.gd:5", "not_a_function"}, {"types.gd:2", "int"}, {"lost.tscn:7", "missing.tscn"},
	} {
		if !find(rep, "load", want[0], want[1]) {
			t.Errorf("no finding for %v in %+v", want, rep.Findings)
		}
	}
	if !rep.Booted {
		t.Error("unrelated broken files stopped the main scene")
	}
}

func TestCheckReportsBootErrors(t *testing.T) {
	t.Parallel()
	dir := project(t, map[string]string{
		"boom.gd":   "extends Node\nfunc _ready() -> void:\n\tpush_error(\"kaboom\")\n",
		"boom.tscn": "[gd_scene format=3]\n\n[ext_resource type=\"Script\" path=\"res://boom.gd\" id=\"1\"]\n\n[node name=\"Boom\" type=\"Node\"]\nscript = ExtResource(\"1\")\n",
	})
	var rep CheckReport
	cli(t, dir, false, &rep, "check", "--boot", "boom.tscn")
	if !find(rep, "boot", "boom.gd:3", "kaboom") {
		t.Fatalf("%+v", rep.Findings)
	}
	cli(t, dir, true, &rep, "check", "--boot", "boom.tscn", "--allow", "^kaboom$")
}

// Adding a class_name between runs needs a fresh import before others see it.
func TestCheckSeesNewGlobalClass(t *testing.T) {
	t.Parallel()
	dir := project(t, nil)
	var rep CheckReport
	cli(t, dir, true, &rep, "check")
	for name, text := range map[string]string{
		"hero.gd": "class_name Hero\nextends Node\n",
		"uses.gd": "extends Node\nvar hero: Hero\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cli(t, dir, true, &rep, "check")
}

func TestCheckRejectsPathsOutsideTheProject(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"../x.gd", "res://../x.gd", "/etc/hostname", "absent.gd"} {
		if _, err := resPaths(t.TempDir(), []string{path}); err == nil {
			t.Errorf("%s was accepted", path)
		}
	}
}

func TestInspectListsWhatCanBeUsed(t *testing.T) {
	t.Parallel()
	var rep InspectReport
	cli(t, fixture(t), true, &rep, "inspect")
	v := rep.View
	if v.Scene != "res://main.tscn" || len(v.Actions) != 2 || len(v.Controls) != 1 || v.Controls[0].Click != "text:Go" {
		t.Fatalf("%+v", v)
	}
	cli(t, fixture(t), true, &rep, "inspect", "--max", "2")
	if len(rep.View.Nodes) != 2 || rep.View.Omitted != 6 {
		t.Fatalf("listed %d, omitted %d", len(rep.View.Nodes), rep.View.Omitted)
	}
}

func TestInspectFind(t *testing.T) {
	t.Parallel()
	for find, want := range map[string]string{"player": "Player", "staticbody2d": "Floor", "Button": "Button", "physicsbody2d": "Floor"} {
		var rep InspectReport
		cli(t, fixture(t), true, &rep, "inspect", "--find", find)
		if len(rep.View.Nodes) == 0 || rep.View.Nodes[0].Path != want {
			t.Errorf("%s: %+v", find, rep.View.Nodes)
		}
	}
}

func TestInspectNodeAfterScenario(t *testing.T) {
	t.Parallel()
	var rep InspectReport
	cli(t, fixture(t), true, &rep, "inspect", "testdata/scenarios/playthrough.json", "--node", "Player")
	if d := rep.View.Detail; d == nil || string(d.Variables["jumps"]) != "1" || len(d.Methods) != 1 {
		t.Fatalf("%+v", d)
	}
	cli(t, fixture(t), false, &rep, "inspect", "--node", "Nobody")
}
