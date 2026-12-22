package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed runner.gd
var runnerSource []byte

//go:embed scene_edit.gd
var sceneEditSource []byte

//go:embed input_map.gd
var inputMapSource []byte

const protocolVersion = 3

// setFailed starts the runner's message when a set does not work. allow_errors
// cannot hide it: the run would not have tested what the scenario says.
const setFailed = "gdpilot: cannot set "

// Engine runs scenarios against one Godot project.
type Engine struct {
	Godot   string
	Project string
	Timeout time.Duration
	tps     int

	hasMainScene bool
	mainLoop     string // a custom main loop type, which the runner takes the place of
	ownsProject  bool   // the project is a throwaway made by newToolEngine
	runner       string
	tmp          string

	screen     *display // started by the first run that takes screenshots
	screenErr  error
	screenOnce sync.Once
}

type ExpectResult struct {
	Index  int             `json:"-"`
	Step   string          `json:"step"`
	OK     bool            `json:"ok"`
	Tick   int             `json:"tick"`
	Actual json.RawMessage `json:"actual,omitempty"`
	Reason string          `json:"reason,omitempty"`
	Check  string          `json:"check"`
}

type EngineError struct {
	Tick    int    `json:"tick"`
	Kind    string `json:"kind"`
	Message string `json:"message"`
	At      string `json:"at,omitempty"`
	Target  string `json:"target,omitempty"`
}

type Sample struct {
	Tick   int                        `json:"tick"`
	Values map[string]json.RawMessage `json:"values"`
}

// Result is the outcome of one run.
type Result struct {
	Scenario string         `json:"scenario"`
	Seed     int64          `json:"seed"`
	OK       bool           `json:"ok"`
	Status   string         `json:"status"`
	Ticks    int            `json:"ticks"`
	WallMS   int64          `json:"wall_ms"`
	Speedup  float64        `json:"speedup"`
	Expects  []ExpectResult `json:"expects"`
	Errors   []EngineError  `json:"errors"`
	Dropped  int            `json:"errors_dropped,omitempty"`
	Trace    []Sample       `json:"trace,omitempty"`
	Warnings []string       `json:"warnings,omitempty"`
	Set      []string       `json:"set,omitempty"` // what the scenario set, rather than reached by playing
	Shots    []string       `json:"shots,omitempty"`
	LogTail  string         `json:"log_tail,omitempty"`

	hashes []string
	dump   map[string]json.RawMessage
	view   json.RawMessage
	edit   json.RawMessage
}

// wireExpect carries the number the JSON report leaves out.
type wireExpect struct {
	ExpectResult
	Index int `json:"index"`
}

type wireResult struct {
	Protocol   int                        `json:"protocol"`
	Status     string                     `json:"status"`
	Ticks      int                        `json:"ticks"`
	PhysicsTPS int                        `json:"physics_tps"`
	Expects    []wireExpect               `json:"expects"`
	Errors     []EngineError              `json:"errors"`
	Dropped    int                        `json:"errors_dropped"`
	Trace      []Sample                   `json:"trace"`
	Hashes     []string                   `json:"hashes"`
	Recorded   *wireRecording             `json:"recorded"`
	Dump       map[string]json.RawMessage `json:"dump"`
	Inspect    json.RawMessage            `json:"inspect"`
	Edit       json.RawMessage            `json:"edit"`
	Shots      []string                   `json:"shots"`
}

var mainLoopPattern = regexp.MustCompile(`(?m)^run/main_loop_type="([^"]*)"`)

var tpsPattern = regexp.MustCompile(`(?m)^common/physics_ticks_per_second=(\d+)`)

func newEngine(godot, project string, timeout time.Duration) (*Engine, error) {
	project, err := filepath.Abs(project)
	if err != nil {
		return nil, err
	}
	config, err := os.ReadFile(filepath.Join(project, "project.godot"))
	if err != nil {
		return nil, fmt.Errorf("not a Godot project: %w", err)
	}
	bin, err := exec.LookPath(godot)
	if err != nil {
		return nil, err
	}
	e := &Engine{Godot: bin, Project: project, Timeout: timeout, tps: 60}
	if m := tpsPattern.FindSubmatch(config); m != nil {
		if n, err := strconv.Atoi(string(m[1])); err == nil && n > 0 {
			e.tps = n
		}
	}
	e.hasMainScene = bytes.Contains(config, []byte("\nrun/main_scene="))
	if m := mainLoopPattern.FindSubmatch(config); m != nil && string(m[1]) != "SceneTree" {
		e.mainLoop = string(m[1])
	}
	if e.tmp, err = os.MkdirTemp("", "gdpilot-"); err != nil {
		return nil, err
	}
	e.runner = filepath.Join(e.tmp, "runner.gd")
	for name, source := range map[string][]byte{"runner.gd": runnerSource, "scene_edit.gd": sceneEditSource, "input_map.gd": inputMapSource} {
		if err := os.WriteFile(filepath.Join(e.tmp, name), source, 0o644); err != nil {
			e.Close()
			return nil, err
		}
	}
	return e, nil
}

func (e *Engine) Close() {
	if e.screen != nil {
		e.screen.Close()
	}
	os.RemoveAll(e.tmp)
	if e.ownsProject {
		os.RemoveAll(e.Project)
	}
}

// exec runs Godot and returns its combined output.
func (e *Engine) exec(ctx context.Context, env []string, args ...string) (string, error) {
	return e.execFor(ctx, e.Timeout, env, args...)
}

// execFor is exec with its own time limit; 0 means none.
func (e *Engine) execFor(ctx context.Context, timeout time.Duration, env []string, args ...string) (string, error) {
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, e.Godot, args...)
	cmd.Dir = e.Project
	cmd.Env = append(os.Environ(), env...)
	cmd.WaitDelay = 2 * time.Second
	killGroup(cmd)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	return ansi.ReplaceAllString(out.String(), ""), err
}

var ansi = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)

var importError = regexp.MustCompile(`^(?:USER )?ERROR: |Failed loading resource|Cannot open file`)

// Import refreshes Godot's import cache and returns the errors it reported.
// mode is auto, always or never. The errors are kept beside the stamp, so a
// skipped import still reports what the last one found.
func (e *Engine) Import(ctx context.Context, mode string) ([]string, error) {
	if mode == "never" {
		return nil, nil
	}
	stamp, err := e.stampPath()
	if err != nil {
		return nil, err
	}
	if mode == "auto" && !e.stale(stamp) {
		if data, err := os.ReadFile(stamp); err == nil {
			var kept []string
			if json.Unmarshal(data, &kept) == nil {
				return kept, nil
			}
		}
	}
	out, err := e.exec(ctx, []string{"GODOT_MCP_RUNTIME=0"},
		"--headless", "--recovery-mode", "--path", e.Project, "--import")
	if err != nil {
		return nil, fmt.Errorf("import failed: %w\n%s", err, tail(out, 20))
	}
	found := []string{}
	for line := range strings.Lines(out) {
		if line = strings.TrimSpace(line); importError.MatchString(line) {
			found = append(found, line)
		}
	}
	data, err := json.Marshal(found)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(stamp), 0o755); err != nil {
		return nil, err
	}
	return found, os.WriteFile(stamp, data, 0o644)
}

func (e *Engine) stampPath() (string, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(cache, "gdpilot", shortHash(e.Project)+".imported"), nil
}

// stale reports whether any project file or directory changed since the last import.
func (e *Engine) stale(stamp string) bool {
	info, err := os.Stat(stamp)
	if err != nil {
		return true
	}
	if _, err := os.Stat(filepath.Join(e.Project, ".godot")); err != nil {
		return true
	}
	errChanged := errors.New("changed")
	err = filepath.WalkDir(e.Project, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && path != e.Project && strings.HasPrefix(d.Name(), ".") {
			return filepath.SkipDir
		}
		if path == e.Project {
			return nil // touched whenever .godot or .git is
		}
		if fi, err := d.Info(); err == nil && fi.ModTime().After(info.ModTime()) {
			return errChanged
		}
		return nil
	})
	return err != nil
}

// RunOptions are the extras a run can ask the in-game runner for.
type RunOptions struct {
	Hash    bool            `json:"hash"`              // record state checkpoints; slow for large games
	DumpAt  int             `json:"dump_at,omitempty"` // capture full state at this tick, if Dump
	Dump    bool            `json:"dump"`
	Delay   int             `json:"delay_usec,omitempty"` // see repeatDelay
	Inspect *InspectRequest `json:"inspect,omitempty"`
	Edit    *SceneRequest   `json:"edit,omitempty"`
	Input   *InputRequest   `json:"input,omitempty"`
	// FailFast ends the run at the first failed step.
	FailFast bool `json:"fail_fast"`
	// AutoEnd ends the run when every step is settled; Run sets it.
	AutoEnd bool     `json:"auto_end"`
	Check   []string `json:"check,omitempty"` // load these files instead of playing
	// Shots is where screenshots go: the path up to the shot's name. Empty skips them.
	Shots string `json:"shot_prefix,omitempty"`
	// Live hands the game to a person in a window until they close it.
	Live bool `json:"live,omitempty"`
	// Record, with Live, records their input. It needs what a replay has too:
	// the fixed timestep and an empty user:// directory.
	Record bool `json:"record,omitempty"`
}

// launched is what one Godot process left behind. wire is nil if it wrote no result.
type launched struct {
	wire   *wireResult
	out    string
	wall   time.Duration
	runErr error
}

// launch runs the runner in its own process with its own user:// directory.
// mode replaces --headless; nil opens a window on the user's own display.
func (e *Engine) launch(ctx context.Context, timeout time.Duration, s *Scenario, opts RunOptions, mode, modeEnv []string) (*launched, error) {
	dir, err := os.MkdirTemp(e.tmp, "run-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	input := struct {
		*Scenario
		RunOptions
	}{s, opts}
	data, err := json.Marshal(input)
	if err != nil {
		return nil, err
	}
	scenarioPath, resultPath := filepath.Join(dir, "scenario.json"), filepath.Join(dir, "result.json")
	if err := os.WriteFile(scenarioPath, data, 0o644); err != nil {
		return nil, err
	}
	env := []string{"GDPILOT_SCENARIO=" + scenarioPath, "GDPILOT_RESULT=" + resultPath, "GODOT_MCP_RUNTIME=0"}
	args := append(mode, "--no-header", "--path", e.Project, "--script", e.runner)
	if !opts.Live || opts.Record {
		env = append(env, isolatedEnv(dir)...)
		args = append(args, "--fixed-fps", strconv.Itoa(e.tps))
	}
	env = append(env, modeEnv...)
	start := time.Now()
	out, runErr := e.execFor(ctx, timeout, env, args...)
	l := &launched{out: out, wall: time.Since(start), runErr: runErr}
	raw, readErr := os.ReadFile(resultPath)
	if readErr != nil {
		return l, nil
	}
	l.wire = &wireResult{}
	if err := json.Unmarshal(raw, l.wire); err != nil {
		return nil, fmt.Errorf("unreadable runner result: %w", err)
	}
	if l.wire.Protocol != protocolVersion {
		return nil, fmt.Errorf("runner speaks protocol %d, expected %d", l.wire.Protocol, protocolVersion)
	}
	return l, nil
}

// Run plays one scenario headless, or rendered if it takes screenshots.
func (e *Engine) Run(ctx context.Context, name string, s *Scenario, opts RunOptions) (*Result, error) {
	opts.AutoEnd = s.autoEnd
	mode, env := []string{"--headless"}, []string(nil)
	if s.shots {
		// Every run of such a scenario renders, so repeats stay comparable.
		e.screenOnce.Do(func() { e.screen, e.screenErr = startDisplay(e.tmp) })
		if e.screenErr != nil {
			return nil, e.screenErr
		}
		mode, env = e.screen.args(), e.screen.env
	}
	timeout := max(e.Timeout, s.timeout)
	l, err := e.launch(ctx, timeout, s, opts, mode, env)
	if err != nil {
		return nil, err
	}
	out, runErr, wall := l.out, l.runErr, l.wall
	res := &Result{Scenario: name, Seed: s.Seed, WallMS: wall.Milliseconds(), Set: s.changes(),
		Expects: []ExpectResult{}, Errors: []EngineError{}}
	if errors.Is(ctx.Err(), context.Canceled) {
		return nil, ctx.Err()
	}
	timedOut := errors.Is(runErr, context.DeadlineExceeded)
	if l.wire == nil {
		res.Status, res.LogTail = "crashed", tail(out, 40)
		if timedOut {
			res.Status = "timeout"
			res.Warnings = append(res.Warnings, fmt.Sprintf("stopped after %s before its first tick, while the game was loading its scene or running _ready. If it is just slow (big scenes, shader compilation on a first run), add --timeout 5m or \"timeout\": \"5m\" to the scenario", timeout))
		}
		return res, nil
	}
	wire := *l.wire
	// A run cut short leaves the progress it wrote last, marked running.
	cut := wire.Status == "running"
	res.Status, res.Ticks, res.Dropped = wire.Status, wire.Ticks, wire.Dropped
	res.Trace, res.hashes, res.dump = wire.Trace, wire.Hashes, wire.Dump
	res.view, res.edit, res.Shots = wire.Inspect, wire.Edit, wire.Shots
	for _, path := range s.Watch {
		if !cut && !slices.ContainsFunc(wire.Trace, func(x Sample) bool { v, ok := x.Values[path]; return ok && string(v) != "null" }) {
			res.Warnings = append(res.Warnings, fmt.Sprintf("watched %q was never found: either the game never reached that scene, or the path is wrong (the scene's root is \".\", so .:score)", path))
		}
	}
	res.Speedup = float64(wire.Ticks) / float64(e.tps) / wall.Seconds()
	res.OK = (wire.Status == "completed" || wire.Status == "quit_as_expected") && wire.Dropped == 0
	switch {
	case timedOut:
		res.OK, res.Status = false, "timeout"
		res.Warnings = append(res.Warnings, fmt.Sprintf("stopped after %s at about tick %d of %d. If the game is just slow (shader compilation on a first run, big scenes), add --timeout 5m or \"timeout\": \"5m\" to the scenario. If it is stuck, gdpilot inspect SCENARIO --at %d shows it just before", timeout, wire.Ticks, s.Ticks, wire.Ticks))
	case cut:
		res.OK, res.Status = false, "crashed"
		if runErr != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("the game ended at about tick %d without finishing the run: %v", wire.Ticks, runErr))
		}
	case runErr != nil:
		// The scenario finished but the process did not exit cleanly.
		res.OK, res.Status = false, "bad_exit: "+runErr.Error()
	}
	for _, wired := range wire.Expects {
		x := wired.ExpectResult
		x.Index = wired.Index
		step := s.all[x.Index]
		x.Step, x.Check = step.path, step.describe()
		if n := len(step.Then); n > 0 && !x.OK {
			x.Check += fmt.Sprintf(", so its %d then steps did not run", n)
		}
		res.OK = res.OK && x.OK
		res.Expects = append(res.Expects, x)
	}
	allowed, err := compileAll(s.AllowErrors)
	if err != nil {
		return nil, err
	}
	for _, x := range wire.Errors {
		if x.Kind == "warning" || matchesAny(allowed, x.Message) && !strings.HasPrefix(x.Message, setFailed) {
			continue
		}
		res.OK = false
		res.Errors = append(res.Errors, x)
	}
	if !res.OK {
		res.LogTail = tail(out, 40)
	}
	return res, nil
}

func (s Step) describe() string {
	text := fmt.Sprintf("%s %s", s.Expect+s.When, s.Op)
	if s.When != "" {
		text = s.input() + " when " + text
	}
	if len(s.Value) > 0 {
		text += " " + compact(s.Value)
	}
	if s.Quit {
		text = "the game quits"
	}
	if s.Shot != "" {
		text = "screenshot " + s.Shot
	}
	after := ""
	if i := strings.LastIndex(s.path, ".then"); i >= 0 {
		after = " after " + s.path[:i] + " came true"
	}
	if s.Within > 0 {
		return fmt.Sprintf("%s (ticks %d-%d%s)", text, s.At, s.At+s.Within, after)
	}
	return fmt.Sprintf("%s (tick %d%s)", text, s.At, after)
}

func compileAll(patterns []string) ([]*regexp.Regexp, error) {
	var out []*regexp.Regexp
	for _, p := range patterns {
		re, err := regexp.Compile(p)
		if err != nil {
			return nil, fmt.Errorf("allow_errors: %w", err)
		}
		out = append(out, re)
	}
	return out, nil
}

func matchesAny(res []*regexp.Regexp, text string) bool {
	for _, re := range res {
		if re.MatchString(text) {
			return true
		}
	}
	return false
}

func tail(text string, n int) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	return strings.Join(lines[max(0, len(lines)-n):], "\n")
}

// isolatedEnv points user://, config and caches at dir.
func isolatedEnv(dir string) []string {
	switch runtime.GOOS {
	case "windows":
		return []string{
			"APPDATA=" + filepath.Join(dir, "data"),
			"LOCALAPPDATA=" + filepath.Join(dir, "cache"),
		}
	case "darwin":
		return []string{"HOME=" + dir}
	}
	return []string{
		"XDG_DATA_HOME=" + filepath.Join(dir, "data"),
		"XDG_CONFIG_HOME=" + filepath.Join(dir, "config"),
		"XDG_CACHE_HOME=" + filepath.Join(dir, "cache"),
	}
}
