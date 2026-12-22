package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

// Scenario is a scripted playtest. Ticks are physics ticks, counted from 0.
type Scenario struct {
	Scene       string   `json:"scene,omitempty"`
	Seed        int64    `json:"seed"`
	Ticks       int      `json:"ticks"`
	Steps       []Step   `json:"steps,omitempty"`
	Watch       []string `json:"watch,omitempty"`
	WatchEvery  int      `json:"watch_every,omitempty"`
	HashEvery   int      `json:"hash_every"`
	AllowErrors []string `json:"allow_errors,omitempty"`
	IgnoreState []string `json:"ignore_state,omitempty"`
	Timeout     string   `json:"timeout,omitempty"`
	// Set gives nodes other values before the scene's _ready, as Node:property.
	Set map[string]json.RawMessage `json:"set,omitempty"`
	// DrawAll renders every frame of a run with screenshots, not only those they need.
	DrawAll bool `json:"draw_every_frame,omitempty"`

	timeout time.Duration // the wall-clock limit this scenario needs, if more than --timeout
	autoEnd bool          // no ticks given: stop when every step is settled
	shots   bool          // some step takes a screenshot, so the game must render
	all     []*Step       // every step, nested ones included, by Index
}

// Step is one input or one expectation; exactly one of the kinds is set.
type Step struct {
	At      int             `json:"at"`
	Press   string          `json:"press,omitempty"`
	Release string          `json:"release,omitempty"`
	Tap     string          `json:"tap,omitempty"`
	Key     string          `json:"key,omitempty"`
	Click   json.RawMessage `json:"click,omitempty"`
	Move    []float64       `json:"move,omitempty"`
	By      []float64       `json:"by,omitempty"`
	Axis    string          `json:"axis,omitempty"`
	To      *float64        `json:"to,omitempty"`
	For     int             `json:"for,omitempty"`
	Expect  string          `json:"expect,omitempty"`
	When    string          `json:"when,omitempty"`
	Quit    bool            `json:"expect_quit,omitempty"`
	Shot    string          `json:"shot,omitempty"`
	Set     string          `json:"set,omitempty"`
	Op      string          `json:"op,omitempty"`
	Value   json.RawMessage `json:"value,omitempty"`
	Within  int             `json:"within,omitempty"`
	// Then runs once an expect or when comes true, with At counted from there.
	Then  []Step `json:"then,omitempty"`
	Index int    `json:"index"`

	path string // where the step is in the file, like steps[2].then[0]
}

func loadScenario(path string) (*Scenario, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	s, err := parseScenario(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return s, nil
}

func parseScenario(data []byte) (*Scenario, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields() // a typo must not silently skip a check
	var s Scenario
	if err := dec.Decode(&s); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("unexpected content after the scenario object")
	}
	if s.Ticks < 0 || s.HashEvery < 0 || s.WatchEvery < 0 {
		return nil, errors.New("ticks, hash_every and watch_every must not be negative")
	}
	if s.Timeout != "" {
		var err error
		if s.timeout, err = time.ParseDuration(s.Timeout); err != nil || s.timeout <= 0 {
			return nil, fmt.Errorf("timeout %q is not a duration; write it like \"90s\" or \"5m\"", s.Timeout)
		}
	}
	for target := range s.Set {
		if err := validateSet(target); err != nil {
			return nil, err
		}
	}
	s.autoEnd = s.Ticks == 0
	end, err := s.prepare(s.Steps, "steps", s.Ticks)
	if err != nil {
		return nil, err
	}
	if s.Ticks == 0 {
		s.Ticks = max(end, 1)
	} else if end > s.Ticks {
		return nil, fmt.Errorf("a step runs until tick %d but ticks is %d", end, s.Ticks)
	}
	if _, err := compileAll(s.AllowErrors); err != nil {
		return nil, err
	}
	if s.HashEvery == 0 {
		s.HashEvery = 10
	}
	if s.WatchEvery == 0 {
		s.WatchEvery = 10
	}
	return &s, nil
}

// prepare validates steps and everything nested in them, numbers them, and
// returns the last tick they could need. limit is the scenario's ticks, if known.
func (s *Scenario) prepare(steps []Step, name string, limit int) (int, error) {
	end := 0
	for i := range steps {
		step := &steps[i]
		step.path = fmt.Sprintf("%s[%d]", name, i)
		step.Index = len(s.all)
		s.shots = s.shots || step.Shot != ""
		s.all = append(s.all, step)
		after, err := s.prepare(step.Then, step.path+".then", 0)
		if err != nil {
			return 0, err
		}
		if step.When != "" && step.Within == 0 && limit > 0 {
			step.Within = limit - step.At - max(step.holds(), after)
		}
		last, err := step.validate()
		if err != nil {
			return 0, fmt.Errorf("%s: %w", step.path, err)
		}
		end = max(end, last, step.At+step.Within+after)
	}
	return end, nil
}

var shotName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// axisNames are the gamepad axes an axis step moves; runner.gd has them too.
var axisNames = []string{"left_x", "left_y", "right_x", "right_y", "lt", "rt"}

// holds is how many ticks an input stays down.
func (s *Step) holds() int {
	if s.Tap == "" && s.Key == "" && len(s.Click) == 0 {
		return 0
	}
	if s.For == 0 {
		return 2
	}
	return s.For
}

// input names the step's input, for messages.
func (s *Step) input() string {
	for _, kind := range [][2]string{{"press", s.Press}, {"release", s.Release}, {"tap", s.Tap}, {"key", s.Key}, {"click", string(s.Click)}, {"axis", s.Axis}} {
		if kind[1] != "" {
			return kind[0] + " " + kind[1]
		}
	}
	if s.Move != nil {
		return fmt.Sprintf("move %v", s.Move)
	}
	return ""
}

// validateTest checks the op and value of an expect or a when.
func (s *Step) validateTest(target string) error {
	switch s.Op {
	case "exists", "missing":
		if len(s.Value) > 0 {
			return fmt.Errorf("op %q takes no value", s.Op)
		}
	case "==", "!=", "<", "<=", ">", ">=":
		if len(s.Value) == 0 {
			return fmt.Errorf("op %q needs a value", s.Op)
		}
		if !strings.Contains(target, ":") {
			return fmt.Errorf("%q needs a property, like Player:position:y", target)
		}
	default:
		return fmt.Errorf("unknown op %q; use == != < <= > >= exists missing", s.Op)
	}
	return nil
}

func validateSet(target string) error {
	if node, property, _ := strings.Cut(target, ":"); node == "" || property == "" {
		return fmt.Errorf("set %q needs a node and a property, like Player:health; the scene's root is \".\"", target)
	}
	return nil
}

// changes lists what the scenario sets, which playing did not reach.
func (s *Scenario) changes() []string {
	var out []string
	for _, target := range slices.Sorted(maps.Keys(s.Set)) {
		out = append(out, target+" = "+compact(s.Set[target])+" at the start")
	}
	for _, step := range s.all {
		if step.Set != "" {
			out = append(out, step.Set+" = "+compact(step.Value)+" in "+step.path)
		}
	}
	return out
}

func compact(raw json.RawMessage) string {
	var out bytes.Buffer
	if json.Compact(&out, raw) != nil {
		return string(raw)
	}
	return out.String()
}

// validate checks one step, fills defaults and returns the last tick it needs.
func (s *Step) validate() (int, error) {
	kinds := 0
	for _, set := range []bool{s.Press != "", s.Release != "", s.Tap != "", s.Key != "", len(s.Click) > 0, s.Move != nil, s.Axis != "", s.Expect != "", s.Quit, s.Shot != "", s.Set != ""} {
		if set {
			kinds++
		}
	}
	if kinds != 1 {
		return 0, errors.New("needs exactly one of press, release, tap, key, click, move, axis, set, expect, expect_quit, shot")
	}
	if s.By != nil && s.Move == nil {
		return 0, errors.New("by belongs on a move")
	}
	if s.To != nil && s.Axis == "" {
		return 0, errors.New("to belongs on an axis")
	}
	if s.At < 0 || s.For < 0 || s.Within < 0 {
		return 0, errors.New("at, for and within must not be negative")
	}
	if len(s.Then) > 0 && (s.Expect == "" && s.When == "" || s.Quit) {
		return 0, errors.New("then belongs on an expect or a when")
	}
	if s.Shot != "" {
		if !shotName.MatchString(s.Shot) {
			return 0, errors.New("a shot's name uses only letters, digits, - and _")
		}
		if s.For != 0 || s.When != "" || s.Op != "" || len(s.Value) > 0 || s.Within != 0 {
			return 0, errors.New("shot takes only at")
		}
		return s.At + 1, nil // it is saved after that tick is drawn
	}
	if s.Set != "" {
		if s.For != 0 || s.When != "" || s.Op != "" || s.Within != 0 {
			return 0, errors.New("set takes only at and value; to wait for a condition, put it in the then of an expect")
		}
		if len(s.Value) == 0 {
			return 0, errors.New("set needs a value")
		}
		return s.At + 1, validateSet(s.Set) // it happens during that tick
	}
	if s.Quit {
		if s.For != 0 || s.When != "" || s.Op != "" || len(s.Value) > 0 {
			return 0, errors.New("expect_quit takes only at and within")
		}
		return s.At + s.Within, nil
	}
	if s.Expect != "" {
		if s.For != 0 {
			return 0, errors.New("for applies to inputs; use within on an expect")
		}
		if s.When != "" {
			return 0, errors.New("when applies to inputs; use within on an expect")
		}
		if err := s.validateTest(s.Expect); err != nil {
			return 0, err
		}
		return s.At + s.Within, nil
	}
	if s.When != "" {
		if err := s.validateTest(s.When); err != nil {
			return 0, err
		}
		if s.Within <= 0 {
			return 0, errors.New("when needs within, or a later ticks for the whole scenario, to know how long to wait")
		}
	} else if s.Op != "" || len(s.Value) > 0 || s.Within != 0 {
		return 0, errors.New("op, value and within only apply to expect and when")
	}
	if s.Move != nil {
		if len(s.Move) != 2 || s.By != nil && len(s.By) != 2 {
			return 0, errors.New("move takes [x, y], and by, if given, [dx, dy]")
		}
	}
	if s.Axis != "" {
		if !slices.Contains(axisNames, s.Axis) {
			return 0, fmt.Errorf("unknown axis %q; use %s", s.Axis, strings.Join(axisNames, ", "))
		}
		if s.To == nil || *s.To < -1 || *s.To > 1 {
			return 0, errors.New("axis needs to, from -1 to 1")
		}
	}
	if s.Press != "" || s.Release != "" || s.Move != nil || s.Axis != "" {
		if s.For != 0 {
			return 0, errors.New("for applies to tap, key and click")
		}
		return s.At + s.Within, nil
	}
	if len(s.Click) > 0 {
		var point [2]float64
		var name string
		var raw []float64
		if json.Unmarshal(s.Click, &name) != nil &&
			(json.Unmarshal(s.Click, &raw) != nil || len(raw) != len(point)) {
			return 0, errors.New("click takes [x, y], a Control node path or text:LABEL")
		}
	}
	s.For = s.holds()
	return s.At + s.Within + s.For, nil
}

// expandPaths turns files and directories into a sorted list of scenario files.
func expandPaths(args []string) ([]string, error) {
	var out []string
	for _, arg := range args {
		info, err := os.Stat(arg)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			out = append(out, arg)
			continue
		}
		found, err := filepath.Glob(filepath.Join(arg, "*.json"))
		if err != nil {
			return nil, err
		}
		if len(found) == 0 {
			return nil, fmt.Errorf("no .json scenarios in %s", arg)
		}
		sort.Strings(found)
		out = append(out, found...)
	}
	return out, nil
}
