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
	"slices"
	"strings"
)

// InspectRequest asks the runner to describe the game on the last tick.
type InspectRequest struct {
	Node string `json:"node"`
	Find string `json:"find"`
	Max  int    `json:"max"`
}

type InspectReport struct {
	OK       bool          `json:"ok"`
	Status   string        `json:"status"`
	Tick     int           `json:"tick"`
	Errors   []EngineError `json:"errors"`
	View     *View         `json:"view,omitempty"`
	Warnings []string      `json:"warnings,omitempty"`
	Log      string        `json:"log_tail,omitempty"`
}

type View struct {
	Scene    string      `json:"scene,omitempty"`
	Viewport []float64   `json:"viewport,omitempty"`
	Actions  []string    `json:"actions,omitempty"`
	Controls []Clickable `json:"controls,omitempty"`
	Nodes    []NodeBrief `json:"nodes,omitempty"`
	Omitted  int         `json:"omitted,omitempty"`
	Detail   *NodeDetail `json:"detail,omitempty"`
	Missing  string      `json:"missing,omitempty"`
}

type Clickable struct {
	Click    string    `json:"click"`
	Type     string    `json:"type"`
	Text     string    `json:"text,omitempty"`
	Rect     []float64 `json:"rect"`
	Disabled bool      `json:"disabled,omitempty"`
}

type NodeBrief struct {
	Path     string    `json:"path"`
	Type     string    `json:"type"`
	Depth    int       `json:"depth"`
	Script   string    `json:"script,omitempty"`
	Text     string    `json:"text,omitempty"`
	Position []float64 `json:"position,omitempty"`
	Hidden   bool      `json:"hidden,omitempty"`
	Rect     []float64 `json:"rect,omitempty"`
	Off      string    `json:"off_screen,omitempty"`
}

type NodeDetail struct {
	NodeBrief
	Variables   map[string]json.RawMessage `json:"variables"`
	Changed     map[string]json.RawMessage `json:"changed_properties"`
	Groups      []string                   `json:"groups"`
	Children    []string                   `json:"children"`
	Methods     []string                   `json:"methods"`
	Signals     []string                   `json:"signals"`
	Connections []string                   `json:"connections"`
}

func runInspect(ctx context.Context, c *common, args []string) (bool, error) {
	at := c.fs.Int("at", -1, "physics tick to inspect (default: end of the scenario, or 30)")
	scene := c.fs.String("scene", "", "scene to run (default: the scenario's, or the main scene)")
	node := c.fs.String("node", "", "describe this one node in full")
	find := c.fs.String("find", "", "list only nodes whose name, script, group or class matches")
	limit := c.fs.Int("max", 150, "most nodes to list")
	shot := c.fs.String("shot", "", "also save a screenshot of that moment to this PNG file")
	paths, err := c.parse(args)
	if err != nil {
		return false, err
	}
	if len(paths) > 1 {
		return false, errors.New("inspect takes at most one scenario")
	}
	if *node != "" && *find != "" {
		return false, errors.New("use either --node or --find")
	}
	if *limit < 1 {
		return false, errors.New("--max must be at least 1")
	}
	s := &Scenario{Ticks: 30, HashEvery: 1}
	if len(paths) == 1 {
		if s, err = loadScenario(paths[0]); err != nil {
			return false, err
		}
		s.Watch = nil
	}
	if *at >= 0 {
		s.Ticks, s.autoEnd = *at, false
	}
	e, _, err := c.engine(ctx)
	if err != nil {
		return false, err
	}
	defer e.Close()
	if *scene != "" {
		res, err := resPaths(e.Project, []string{*scene})
		if err != nil {
			return false, err
		}
		s.Scene = res[0]
	}
	opts := RunOptions{Inspect: &InspectRequest{*node, *find, *limit}}
	if *shot != "" {
		if !strings.EqualFold(filepath.Ext(*shot), ".png") {
			return false, errors.New("--shot needs a .png file name")
		}
		// The frame drawn after the tick before shows the moment inspected.
		s.Steps = append(s.Steps, Step{At: max(s.Ticks-1, 0), Shot: "inspect", Index: len(s.all), path: "--shot"})
		s.all = append(s.all, &s.Steps[len(s.Steps)-1])
		s.Ticks, s.shots, s.autoEnd = max(s.Ticks, 1), true, false
		opts.Shots = filepath.Join(e.tmp, "") + string(filepath.Separator)
	}
	r, err := e.Run(ctx, "inspect", s, opts)
	if err != nil {
		return false, err
	}
	if *shot != "" {
		// The scenario's own shot steps may have saved files too.
		i := slices.IndexFunc(r.Shots, func(f string) bool { return filepath.Base(f) == "inspect.png" })
		if i < 0 {
			return false, fmt.Errorf("no screenshot was taken: the run ended with %s%s", r.Status, strings.Join(append([]string{""}, r.Warnings...), "\n"))
		}
		if err := moveFile(r.Shots[i], *shot); err != nil {
			return false, err
		}
	}
	// A step that failed on the way does not make the view wrong.
	rep := &InspectReport{OK: r.Status == "completed" && len(r.Errors) == 0 && r.Dropped == 0, Status: r.Status, Tick: r.Ticks, Errors: r.Errors, Warnings: r.Warnings}
	if r.Status == "completed" {
		rep.View = &View{}
		if err := json.Unmarshal(r.view, rep.View); err != nil {
			return false, fmt.Errorf("unreadable inspection: %w", err)
		}
		rep.OK = rep.OK && rep.View.Missing == ""
	} else {
		rep.Log = r.LogTail
	}
	if *c.asJSON {
		return rep.OK, c.writeJSON(rep)
	}
	printInspect(c.stdout, rep, *find)
	return rep.OK, nil
}

func printInspect(w io.Writer, rep *InspectReport, find string) {
	for _, x := range rep.Errors {
		fmt.Fprintf(w, "%s at tick %d: %s%s\n", x.Kind, x.Tick, x.Message, at(x.At))
	}
	for _, text := range rep.Warnings {
		fmt.Fprintf(w, "warning: %s\n", text)
	}
	v := rep.View
	switch {
	case v == nil:
		fmt.Fprintf(w, "could not inspect: %s\n%s\n", rep.Status, rep.Log)
	case v.Missing != "":
		fmt.Fprintf(w, "node not found at tick %d: %s\n", rep.Tick, v.Missing)
	case v.Detail != nil:
		printDetail(w, v.Detail)
	default:
		printView(w, rep.Tick, v, find)
	}
}

func printView(w io.Writer, tick int, v *View, find string) {
	fmt.Fprintf(w, "%s at tick %d, viewport %s\n", v.Scene, tick, numbers(v.Viewport))
	if len(v.Actions) > 0 {
		fmt.Fprintf(w, "\nactions: %s\n", strings.Join(v.Actions, ", "))
	}
	if len(v.Controls) > 0 {
		fmt.Fprintln(w, "\nclickable:")
	}
	for _, x := range v.Controls {
		fmt.Fprintf(w, "  %q  %s  %s", x.Click, x.Type, numbers(x.Rect))
		if x.Disabled {
			fmt.Fprint(w, "  disabled")
		}
		fmt.Fprintln(w)
	}
	fmt.Fprintln(w, "\nnodes:")
	for _, n := range v.Nodes {
		if find != "" {
			n.Depth = 0 // matches are scattered, so show whole paths
		}
		printBrief(w, strings.Repeat("  ", n.Depth+1), n)
	}
	if v.Omitted > 0 {
		fmt.Fprintf(w, "  ... %d more; raise --max, or use --find or --node\n", v.Omitted)
	}
}

func printBrief(w io.Writer, indent string, n NodeBrief) {
	name := n.Path
	if n.Depth > 0 {
		name = name[strings.LastIndex(name, "/")+1:]
	}
	fmt.Fprintf(w, "%s%s  %s", indent, name, n.Type)
	if n.Script != "" {
		fmt.Fprintf(w, "  %s", n.Script)
	}
	if len(n.Position) > 0 {
		fmt.Fprintf(w, "  at %s", numbers(n.Position))
	}
	if n.Text != "" {
		fmt.Fprintf(w, "  %q", n.Text)
	}
	if len(n.Rect) > 0 {
		fmt.Fprintf(w, "  rect %s", numbers(n.Rect))
	}
	if n.Off != "" {
		fmt.Fprintf(w, "  %s OFF SCREEN", strings.ToUpper(n.Off))
	}
	if n.Hidden {
		fmt.Fprint(w, "  hidden")
	}
	fmt.Fprintln(w)
}

func printDetail(w io.Writer, d *NodeDetail) {
	printBrief(w, "", d.NodeBrief)
	values := func(title string, m map[string]json.RawMessage) {
		if len(m) == 0 {
			return
		}
		fmt.Fprintf(w, "\n%s:\n", title)
		for _, key := range slices.Sorted(maps.Keys(m)) {
			fmt.Fprintf(w, "  %s = %s\n", key, shorten(m[key]))
		}
	}
	list := func(title string, items []string) {
		if len(items) > 0 {
			fmt.Fprintf(w, "\n%s:\n  %s\n", title, strings.Join(items, "\n  "))
		}
	}
	values("script variables", d.Variables)
	values("changed properties", d.Changed)
	list("groups", d.Groups)
	list("children", d.Children)
	list("methods", d.Methods)
	list("signals", d.Signals)
	list("connections", d.Connections)
}

func shorten(raw json.RawMessage) string {
	runes := []rune(string(bytes.TrimSpace(raw)))
	if len(runes) > 200 {
		return string(runes[:200]) + "... (--json shows all)"
	}
	return string(runes)
}

func numbers(values []float64) string {
	parts := make([]string, len(values))
	for i, v := range values {
		parts[i] = strings.TrimSuffix(strings.TrimRight(fmt.Sprintf("%.2f", v), "0"), ".")
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

// moveFile moves a file, also from one file system to another.
func moveFile(from, to string) error {
	if os.Rename(from, to) == nil {
		return nil
	}
	data, err := os.ReadFile(from)
	if err != nil {
		return err
	}
	return os.WriteFile(to, data, 0o644)
}
