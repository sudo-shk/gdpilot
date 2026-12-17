package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Op is one edit; exactly one of the kinds is set.
type Op struct {
	Add        string          `json:"add,omitempty"`
	Set        string          `json:"set,omitempty"`
	Remove     string          `json:"remove,omitempty"`
	Rename     string          `json:"rename,omitempty"`
	Move       string          `json:"move,omitempty"`
	Connect    string          `json:"connect,omitempty"`
	Disconnect string          `json:"disconnect,omitempty"`
	Type       string          `json:"type,omitempty"`
	Scene      string          `json:"scene,omitempty"`
	Parent     string          `json:"parent,omitempty"`
	Index      *int            `json:"index,omitempty"`
	Values     json.RawMessage `json:"values,omitempty"`
	Groups     *[]string       `json:"groups,omitempty"`
	To         string          `json:"to,omitempty"`
	Method     string          `json:"method,omitempty"`
}

type SceneRequest struct {
	Path  string `json:"path"`
	New   string `json:"new"`
	Ops   []Op   `json:"ops"`
	Out   string `json:"out"`
	Force bool   `json:"force"`
}

type SceneReport struct {
	OK       bool     `json:"ok"`
	Scene    string   `json:"scene"`
	Saved    bool     `json:"saved"`
	Error    string   `json:"error,omitempty"`
	Op       *int     `json:"failed_op,omitempty"`
	Warnings []string `json:"warnings"`
	*SceneView
}

type SceneView struct {
	Nodes       []SceneNode `json:"nodes"`
	Connections []string    `json:"connections"`
}

type SceneNode struct {
	Path       string                     `json:"path"`
	Type       string                     `json:"type,omitempty"`
	Instance   string                     `json:"instance,omitempty"`
	Groups     []string                   `json:"groups,omitempty"`
	Properties map[string]json.RawMessage `json:"properties"`
}

func parseOps(data []byte) ([]Op, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var ops []Op
	if err := dec.Decode(&ops); err != nil {
		return nil, fmt.Errorf("edits must be a JSON list of steps: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("unexpected content after the list of edits")
	}
	if len(ops) == 0 {
		return nil, errors.New("the list of edits is empty")
	}
	for i, op := range ops {
		if err := op.validate(); err != nil {
			return nil, fmt.Errorf("edits[%d]: %w", i, err)
		}
	}
	return ops, nil
}

func (op Op) validate() error {
	kinds := map[string]string{"add": op.Add, "set": op.Set, "remove": op.Remove, "rename": op.Rename,
		"move": op.Move, "connect": op.Connect, "disconnect": op.Disconnect}
	maps.DeleteFunc(kinds, func(_, v string) bool { return v == "" })
	if len(kinds) != 1 {
		return errors.New("needs exactly one of add, set, remove, rename, move, connect, disconnect")
	}
	kind := slices.Collect(maps.Keys(kinds))[0]
	given := map[string]bool{"type": op.Type != "", "scene": op.Scene != "", "parent": op.Parent != "",
		"index": op.Index != nil, "values": op.Values != nil, "groups": op.Groups != nil,
		"to": op.To != "", "method": op.Method != ""}
	allowed := map[string][]string{
		"add": {"type", "scene", "parent", "index", "values", "groups"}, "set": {"values", "groups"},
		"rename": {"to"}, "move": {"parent", "index"}, "connect": {"to", "method"}, "disconnect": {"to", "method"},
	}[kind]
	for _, field := range slices.Sorted(maps.Keys(given)) {
		if given[field] && !slices.Contains(allowed, field) {
			return fmt.Errorf("%s does not take %q", kind, field)
		}
	}
	if op.Values != nil {
		var values map[string]json.RawMessage
		if json.Unmarshal(op.Values, &values) != nil || values == nil {
			return errors.New("values must be an object of property names and values")
		}
	}
	if op.Index != nil && *op.Index < 0 {
		return errors.New("index must not be negative")
	}
	switch kind {
	case "add":
		if given["type"] == given["scene"] {
			return errors.New("add needs either type or scene")
		}
	case "set":
		if !given["values"] && !given["groups"] {
			return errors.New("set needs values or groups")
		}
	case "rename":
		if !given["to"] {
			return errors.New("rename needs to")
		}
	case "move":
		if !given["parent"] && !given["index"] {
			return errors.New("move needs parent or index")
		}
	case "connect", "disconnect":
		if !given["to"] || !given["method"] {
			return fmt.Errorf("%s needs to and method", kind)
		}
		if i := strings.LastIndex(kinds[kind], ":"); i < 1 || i == len(kinds[kind])-1 {
			return fmt.Errorf("%s takes Node:signal, like Button:pressed or .:ready", kind)
		}
	}
	return nil
}

func runScene(ctx context.Context, c *common, args []string) (bool, error) {
	edit := c.fs.String("edit", "", "JSON list of edits, a file holding one, or - for stdin")
	create := c.fs.String("new", "", "create the scene with a root node of this type")
	dryRun := c.fs.Bool("dry-run", false, "apply the edits without saving them")
	force := c.fs.Bool("force", false, "save even if loading the scene changes other parts of it")
	paths, err := c.parse(args)
	if err != nil {
		return false, err
	}
	if len(paths) != 1 {
		return false, errors.New("scene needs one scene file")
	}
	req := &SceneRequest{New: *create, Force: *force, Ops: []Op{}}
	if *edit != "" {
		data := []byte(*edit)
		if *edit == "-" {
			data, err = io.ReadAll(os.Stdin)
		} else if !strings.HasPrefix(strings.TrimSpace(*edit), "[") {
			data, err = os.ReadFile(*edit)
		}
		if err != nil {
			return false, err
		}
		if req.Ops, err = parseOps(data); err != nil {
			return false, err
		}
	}
	writing := *edit != "" || *create != ""
	e, _, err := c.engine(ctx)
	if err != nil {
		return false, err
	}
	defer e.Close()
	if req.Path, err = resPath(e.Project, paths[0]); err != nil {
		return false, err
	}
	target := filepath.Join(e.Project, strings.TrimPrefix(req.Path, "res://"))
	original, readErr := os.ReadFile(target)
	if writing && filepath.Ext(target) != ".tscn" {
		return false, errors.New("only .tscn scenes can be edited")
	}
	if *create != "" && readErr == nil {
		return false, fmt.Errorf("%s already exists", req.Path)
	}
	if *create == "" && readErr != nil {
		return false, readErr
	}
	req.Out = filepath.Join(e.tmp, "edited.tscn")
	r, err := e.Run(ctx, "scene", &Scenario{Ticks: 1, HashEvery: 1}, RunOptions{Edit: req})
	if err != nil {
		return false, err
	}
	rep := &SceneReport{Scene: req.Path, Warnings: []string{}}
	var reply struct {
		Error    string            `json:"error"`
		Op       *int              `json:"op"`
		Warnings []string          `json:"warnings"`
		View     *SceneView        `json:"view"`
		UID      string            `json:"uid"`
		UIDs     map[string]string `json:"uids"`
	}
	if r.Status != "completed" {
		rep.Error = "Godot did not finish: " + r.Status + "\n" + r.LogTail
	} else if err := json.Unmarshal(r.edit, &reply); err != nil {
		return false, fmt.Errorf("unreadable scene result: %w", err)
	} else {
		rep.Error, rep.Op, rep.SceneView = reply.Error, reply.Op, reply.View
		rep.Warnings = append(rep.Warnings, reply.Warnings...)
		if rep.Error == "" && rep.SceneView == nil {
			rep.Error = "the scene editor did not run"
		}
		for _, x := range r.Errors {
			// Errors in game code have a res:// position. Without one it is the
			// scene editor itself that broke, and its result cannot be trusted.
			if x.Kind == "script" && x.At == "" && rep.Error == "" {
				rep.Error = "internal error, please report it: " + x.Message
			}
		}
		if reply.Op == nil { // a failed edit already quotes its engine errors
			for _, x := range r.Errors {
				rep.Warnings = append(rep.Warnings, strings.TrimSpace("engine: "+x.Message+" "+x.At))
			}
		}
	}
	rep.OK = rep.Error == ""
	if rep.OK && writing && !*dryRun {
		saved, err := os.ReadFile(req.Out)
		if err != nil {
			return false, err
		}
		if err := replaceFile(target, restoreIDs(original, saved, reply.UID, reply.UIDs)); err != nil {
			return false, err
		}
		rep.Saved = true
	}
	if *c.asJSON {
		return rep.OK, c.writeJSON(rep)
	}
	printScene(c.stdout, rep, *dryRun && writing)
	return rep.OK, nil
}

var (
	sceneHeader = regexp.MustCompile(`(?m)^\[gd_scene[^\]\n]*\]`)
	extLine     = regexp.MustCompile(`(?m)^\[ext_resource [^\n]*\]`)
	extUse      = regexp.MustCompile(`ExtResource\("([^"\n]*)"\)`)
	attribute   = regexp.MustCompile(` (uid|path|id)="([^"]*)"`)
)

// restoreIDs puts back what Godot only keeps when the editor saves: the scene's
// uid, the uids of its dependencies, and stable resource ids.
func restoreIDs(original, saved []byte, newUID string, uids map[string]string) []byte {
	read := func(line []byte) map[string]string {
		out := map[string]string{}
		for _, m := range attribute.FindAllSubmatch(line, -1) {
			out[string(m[1])] = string(m[2])
		}
		return out
	}
	old := map[string]map[string]string{}
	taken := map[string]bool{}
	for _, line := range extLine.FindAll(original, -1) {
		attrs := read(line)
		old[attrs["path"]] = attrs
		taken[attrs["id"]] = true
	}
	uid := read(sceneHeader.Find(original))["uid"]
	if uid == "" {
		uid = newUID
	}
	ids := map[string]string{}
	saved = extLine.ReplaceAllFunc(saved, func(line []byte) []byte {
		attrs := read(line)
		id, uid := attrs["id"], uids[attrs["path"]]
		if was, ok := old[attrs["path"]]; ok {
			id = was["id"]
			if was["uid"] != "" {
				uid = was["uid"]
			}
		} else {
			for taken[id] {
				id += "_"
			}
		}
		ids[attrs["id"]] = id
		text := strings.Replace(string(line), ` id="`+attrs["id"]+`"`, ` id="`+id+`"`, 1)
		if attrs["uid"] == "" && uid != "" {
			text = strings.Replace(text, ` path="`, ` uid="`+uid+`" path="`, 1)
		}
		return []byte(text)
	})
	saved = extUse.ReplaceAllFunc(saved, func(use []byte) []byte {
		if id, ok := ids[string(extUse.FindSubmatch(use)[1])]; ok {
			return []byte(`ExtResource("` + id + `")`)
		}
		return use
	})
	done := false
	return sceneHeader.ReplaceAllFunc(saved, func(line []byte) []byte {
		if done || read(line)["uid"] != "" {
			return line
		}
		done = true
		return []byte(strings.TrimSuffix(string(line), "]") + ` uid="` + uid + `"]`)
	})
}

// replaceFile swaps the content in one step, so a crash cannot leave half a file.
func replaceFile(path string, data []byte) error {
	mode := os.FileMode(0o644)
	if info, err := os.Stat(path); err == nil {
		mode = info.Mode().Perm()
	}
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".gdpilot-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if err = errors.Join(err, tmp.Chmod(mode), tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func printScene(w io.Writer, rep *SceneReport, dryRun bool) {
	if rep.SceneView != nil && !rep.Saved { // after a save, the edits are already known
		for _, n := range rep.Nodes {
			depth := 0
			name := n.Path
			if n.Path != "." {
				depth = strings.Count(n.Path, "/") + 1
				name = n.Path[strings.LastIndex(n.Path, "/")+1:]
			}
			indent := strings.Repeat("  ", depth)
			fmt.Fprintf(w, "%s%s", indent, name)
			for _, part := range []string{n.Type, n.Instance} {
				if part != "" {
					fmt.Fprintf(w, "  %s", part)
				}
			}
			if len(n.Groups) > 0 {
				fmt.Fprintf(w, "  groups: %s", strings.Join(n.Groups, ", "))
			}
			fmt.Fprintln(w)
			for _, key := range slices.Sorted(maps.Keys(n.Properties)) {
				fmt.Fprintf(w, "%s    %s = %s\n", indent, key, shorten(n.Properties[key]))
			}
		}
		for _, link := range rep.Connections {
			fmt.Fprintf(w, "signal %s\n", link)
		}
	}
	for _, text := range rep.Warnings {
		fmt.Fprintf(w, "warning: %s\n", text)
	}
	switch {
	case rep.Op != nil:
		fmt.Fprintf(w, "FAIL  edits[%d]: %s\nnothing was saved\n", *rep.Op, rep.Error)
	case !rep.OK:
		fmt.Fprintf(w, "FAIL  %s\n", rep.Error)
	case rep.Saved:
		fmt.Fprintf(w, "saved %s\n", rep.Scene)
	case dryRun:
		fmt.Fprintln(w, "dry run: nothing was saved")
	}
}
