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
	"strconv"
	"strings"
	"time"
)

//go:embed runner.gd
var runnerSource []byte

const protocolVersion = 1

// Engine runs scenarios against one Godot project.
type Engine struct {
	Godot   string
	Project string
	Timeout time.Duration
	tps     int
	runner  string
	tmp     string
}

type ExpectResult struct {
	Index  int             `json:"index"`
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
	At      string `json:"at"`
}

type Sample struct {
	Tick   int             `json:"tick"`
	Values json.RawMessage `json:"values"`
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
	LogTail  string         `json:"log_tail,omitempty"`

	hashes []string
	dump   map[string]json.RawMessage
}

type wireResult struct {
	Protocol   int                        `json:"protocol"`
	Status     string                     `json:"status"`
	Ticks      int                        `json:"ticks"`
	PhysicsTPS int                        `json:"physics_tps"`
	Expects    []ExpectResult             `json:"expects"`
	Errors     []EngineError              `json:"errors"`
	Dropped    int                        `json:"errors_dropped"`
	Trace      []Sample                   `json:"trace"`
	Hashes     []string                   `json:"hashes"`
	Dump       map[string]json.RawMessage `json:"dump"`
}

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
	if e.tmp, err = os.MkdirTemp("", "gdpilot-"); err != nil {
		return nil, err
	}
	e.runner = filepath.Join(e.tmp, "runner.gd")
	if err := os.WriteFile(e.runner, runnerSource, 0o644); err != nil {
		e.Close()
		return nil, err
	}
	return e, nil
}

func (e *Engine) Close() { os.RemoveAll(e.tmp) }

// exec runs Godot and returns its combined output.
func (e *Engine) exec(ctx context.Context, env []string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, e.Timeout)
	defer cancel()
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

// Import refreshes Godot's import cache. mode is auto, always or never.
func (e *Engine) Import(ctx context.Context, mode string) (bool, error) {
	if mode == "never" {
		return false, nil
	}
	stamp, err := e.stampPath()
	if err != nil {
		return false, err
	}
	if mode == "auto" && !e.stale(stamp) {
		return false, nil
	}
	out, err := e.exec(ctx, []string{"GODOT_MCP_RUNTIME=0"},
		"--headless", "--recovery-mode", "--path", e.Project, "--import")
	if err != nil {
		return true, fmt.Errorf("import failed: %w\n%s", err, tail(out, 20))
	}
	if err := os.MkdirAll(filepath.Dir(stamp), 0o755); err != nil {
		return true, err
	}
	return true, os.WriteFile(stamp, []byte(e.Project), 0o644)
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

// Run plays one scenario in its own process with its own user:// directory.
// hash records state checkpoints, which is slow for large games; dumpAt >= 0 also captures the full state at that tick.
func (e *Engine) Run(ctx context.Context, name string, s *Scenario, hash bool, dumpAt int) (*Result, error) {
	dir, err := os.MkdirTemp(e.tmp, "run-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	input := struct {
		*Scenario
		Hash   bool `json:"hash"`
		DumpAt int  `json:"dump_at"`
	}{s, hash, dumpAt}
	data, err := json.Marshal(input)
	if err != nil {
		return nil, err
	}
	scenarioPath, resultPath := filepath.Join(dir, "scenario.json"), filepath.Join(dir, "result.json")
	if err := os.WriteFile(scenarioPath, data, 0o644); err != nil {
		return nil, err
	}
	env := append(isolatedEnv(dir),
		"GDPILOT_SCENARIO="+scenarioPath, "GDPILOT_RESULT="+resultPath, "GODOT_MCP_RUNTIME=0")

	start := time.Now()
	out, runErr := e.exec(ctx, env, "--headless", "--no-header",
		"--fixed-fps", strconv.Itoa(e.tps), "--path", e.Project, "--script", e.runner)
	wall := time.Since(start)

	res := &Result{Scenario: name, Seed: s.Seed, WallMS: wall.Milliseconds(),
		Expects: []ExpectResult{}, Errors: []EngineError{}}
	if errors.Is(ctx.Err(), context.Canceled) {
		return nil, ctx.Err()
	}
	raw, readErr := os.ReadFile(resultPath)
	if readErr != nil {
		res.Status, res.LogTail = "crashed", tail(out, 40)
		if errors.Is(runErr, context.DeadlineExceeded) {
			res.Status = "timeout"
		}
		return res, nil
	}
	var wire wireResult
	if err := json.Unmarshal(raw, &wire); err != nil {
		return nil, fmt.Errorf("unreadable runner result: %w", err)
	}
	if wire.Protocol != protocolVersion {
		return nil, fmt.Errorf("runner speaks protocol %d, expected %d", wire.Protocol, protocolVersion)
	}
	res.Status, res.Ticks, res.Dropped = wire.Status, wire.Ticks, wire.Dropped
	res.Trace, res.hashes, res.dump = wire.Trace, wire.Hashes, wire.Dump
	res.Speedup = float64(wire.Ticks) / float64(e.tps) / wall.Seconds()
	res.OK = wire.Status == "completed" && wire.Dropped == 0
	if runErr != nil {
		// The scenario finished but the process did not exit cleanly.
		res.OK, res.Status = false, "bad_exit: "+runErr.Error()
	}
	for _, x := range wire.Expects {
		x.Check = s.Steps[x.Index].describe()
		res.OK = res.OK && x.OK
		res.Expects = append(res.Expects, x)
	}
	allowed, err := compileAll(s.AllowErrors)
	if err != nil {
		return nil, err
	}
	for _, x := range wire.Errors {
		if x.Kind == "warning" || matchesAny(allowed, x.Message) {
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
	text := fmt.Sprintf("%s %s", s.Expect, s.Op)
	if len(s.Value) > 0 {
		text += " " + string(s.Value)
	}
	if s.Within > 0 {
		return fmt.Sprintf("%s (ticks %d-%d)", text, s.At, s.At+s.Within)
	}
	return fmt.Sprintf("%s (tick %d)", text, s.At)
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
	return []string{
		"XDG_DATA_HOME=" + filepath.Join(dir, "data"),
		"XDG_CONFIG_HOME=" + filepath.Join(dir, "config"),
		"XDG_CACHE_HOME=" + filepath.Join(dir, "cache"),
	}
}
