// Command gdpilot plays scripted tests against a Godot project without a window.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const usage = `gdpilot: build and test Godot games without opening the editor

  gdpilot check   [FILE...]              [flags]   find broken scripts, scenes and resources
  gdpilot inspect [SCENARIO.json]        [flags]   show what is in the running game
  gdpilot scene   FILE.tscn              [flags]   show or edit a scene
  gdpilot api     NAME                   [flags]   look up the installed Godot's documentation
  gdpilot input   [ACTION KEY...]        [flags]   list or set keyboard, mouse and gamepad bindings
  gdpilot play    SCENARIO.json          [flags]   run one scripted playtest
  gdpilot swarm   SCENARIO.json|DIR...   [flags]   run many in parallel
  gdpilot run                            [flags]   play the game yourself; --record FILE.json saves it for play
  gdpilot skill                          [flags]   print or --install instructions for agents
  gdpilot update                         [flags]   install the latest release; --check only looks

Every command takes --project DIR and --json. "gdpilot version" prints the version.
Exit codes: 0 passed, 1 problems found, 2 bad usage or setup.
Run "gdpilot COMMAND -h" for flags.
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ok, err := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	switch {
	case errors.Is(err, flag.ErrHelp):
	case err != nil:
		fmt.Fprintln(os.Stderr, "gdpilot:", err)
		os.Exit(2)
	case !ok:
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) (bool, error) {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Fprint(stdout, usage)
		return true, nil
	}
	if args[0] == "--version" || args[0] == "version" {
		fmt.Fprintln(stdout, "gdpilot", buildVersion())
		return true, nil
	}
	commands := map[string]func(context.Context, *common, []string) (bool, error){
		"check": runCheck, "inspect": runInspect, "play": runPlay, "swarm": runPlay,
		"scene": runScene, "api": runAPI, "skill": runSkill, "input": runInput, "run": runGame,
		"update": runUpdate,
	}
	command, ok := commands[args[0]]
	if !ok {
		return false, fmt.Errorf("unknown command %q; use check, inspect, scene, api, input, play, swarm, run, skill or update", args[0])
	}
	return command(ctx, newCommon(args[0], stdout, stderr), args[1:])
}

// common holds the flags and setup every command shares.
type common struct {
	name          string
	fs            *flag.FlagSet
	stdout        io.Writer
	stderr        io.Writer
	project       *string
	godot         *string
	asJSON        *bool
	timeout       *time.Duration
	importTimeout *time.Duration
	importMode    *string
}

func newCommon(name string, stdout, stderr io.Writer) *common {
	defaultGodot := os.Getenv("GODOT")
	if defaultGodot == "" {
		defaultGodot = "godot"
	}
	fs := flag.NewFlagSet("gdpilot "+name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	return &common{stderr: stderr,
		name: name, fs: fs, stdout: stdout,
		project:       fs.String("project", ".", "Godot project directory"),
		godot:         fs.String("godot", defaultGodot, "Godot binary (or $GODOT)"),
		asJSON:        fs.Bool("json", false, "print one JSON report on stdout"),
		timeout:       fs.Duration("timeout", time.Minute, "wall-clock limit per Godot run"),
		importTimeout: fs.Duration("import-timeout", 10*time.Minute, "wall-clock limit for the import"),
		importMode:    fs.String("import", "auto", "refresh the import cache: auto, always or never"),
	}
}

func (c *common) parse(args []string) ([]string, error) {
	paths, err := parseInterleaved(c.fs, args)
	if err != nil {
		return nil, err
	}
	if m := *c.importMode; m != "auto" && m != "always" && m != "never" {
		return nil, fmt.Errorf("unknown --import %q; use auto, always or never", m)
	}
	return paths, nil
}

// engine opens the project with a fresh import. The caller closes it.
func (c *common) engine(ctx context.Context) (*Engine, []string, error) {
	e, err := newEngine(*c.godot, *c.project, *c.importTimeout)
	if err != nil {
		return nil, nil, err
	}
	importErrors, err := e.Import(ctx, *c.importMode)
	if err != nil {
		e.Close()
		return nil, nil, err
	}
	e.Timeout = *c.timeout
	if e.mainLoop != "" && c.name != "scene" && c.name != "input" && c.name != "api" {
		fmt.Fprintf(c.stderr, "gdpilot: warning: this project replaces the main loop with %s, and gdpilot "+
			"replaces it too, so code in %s does not run\n", e.mainLoop, e.mainLoop)
	}
	return e, importErrors, nil
}

func (c *common) writeJSON(value any) error {
	enc := json.NewEncoder(c.stdout)
	enc.SetEscapeHTML(false)
	return enc.Encode(value)
}

func runPlay(ctx context.Context, c *common, args []string) (bool, error) {
	seeds := c.fs.String("seeds", "", "override the scenario seed: 7 or 1..20")
	repeat := c.fs.Int("repeat", 1, "run each seed this many times and compare state")
	failFast := c.fs.Bool("fail-fast", false, "end each run at its first failed step")
	jobs := c.fs.Int("jobs", max(1, runtime.NumCPU()/2), "parallel Godot processes")
	shots := c.fs.String("shots", "shots", "folder for the screenshots that shot steps take")
	paths, err := c.parse(args)
	if err != nil {
		return false, err
	}
	if len(paths) == 0 {
		return false, fmt.Errorf("%s needs a scenario file or folder", c.name)
	}
	if *repeat < 1 || *jobs < 1 {
		return false, errors.New("--repeat and --jobs must be at least 1")
	}
	seedList, err := parseSeeds(*seeds)
	if err != nil {
		return false, err
	}
	if paths, err = expandPaths(paths); err != nil {
		return false, err
	}
	var work []Job
	for _, path := range paths {
		s, err := loadScenario(path)
		if err != nil {
			return false, err
		}
		if seedList == nil {
			work = append(work, Job{Name: path, Scenario: s})
		}
		for _, seed := range seedList {
			copied := *s
			copied.Seed = seed
			work = append(work, Job{Name: path, Scenario: &copied})
		}
	}
	if err := nameShots(work, *shots, seedList != nil); err != nil {
		return false, err
	}
	e, _, err := c.engine(ctx)
	if err != nil {
		return false, err
	}
	defer e.Close()
	rep, err := runAll(ctx, e, work, *repeat, *jobs, *failFast)
	if err != nil {
		return false, err
	}
	if *c.asJSON {
		return rep.OK, c.writeJSON(rep)
	}
	printReport(c.stdout, rep, c.name == "swarm")
	return rep.OK, nil
}

// nameShots gives each run that takes screenshots its own file names, such as
// shots/jump-seed3-landed.png, and makes the folder.
func nameShots(work []Job, dir string, bySeed bool) error {
	made := false
	for i := range work {
		if !work[i].Scenario.shots {
			continue
		}
		if !made {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return err
			}
			made = true
		}
		abs, err := filepath.Abs(dir)
		if err != nil {
			return err
		}
		name := strings.TrimSuffix(filepath.Base(work[i].Name), filepath.Ext(work[i].Name))
		if bySeed {
			name += fmt.Sprintf("-seed%d", work[i].Scenario.Seed)
		}
		work[i].Shots = filepath.Join(abs, name) + "-"
	}
	return nil
}

// printTrace shows how the watched values changed before the first failure.
func printTrace(w io.Writer, trace []Sample, failed int) {
	var lines []string
	last := map[string]string{}
	for _, sample := range trace {
		if failed >= 0 && sample.Tick > failed {
			break
		}
		var changes []string
		for _, key := range slices.Sorted(maps.Keys(sample.Values)) {
			if value := string(sample.Values[key]); last[key] != value {
				last[key] = value
				changes = append(changes, key+" = "+value)
			}
		}
		if len(changes) > 0 {
			lines = append(lines, fmt.Sprintf("        tick %d  %s", sample.Tick, strings.Join(changes, "  ")))
		}
	}
	if len(lines) == 0 {
		return
	}
	every := "each tick"
	if len(trace) > 1 && trace[1].Tick-trace[0].Tick > 1 {
		every = fmt.Sprintf("every %d ticks", trace[1].Tick-trace[0].Tick)
	}
	fmt.Fprintf(w, "      watched values before the first failure, read %s (--json has all):\n", every)
	for _, line := range lines[max(0, len(lines)-12):] {
		fmt.Fprintln(w, line)
	}
}

// at formats a position, which engine errors do not always have.
func at(position string) string {
	if position == "" {
		return ""
	}
	return " (" + position + ")"
}

// parseInterleaved accepts flags before and after positional arguments.
func parseInterleaved(fs *flag.FlagSet, args []string) ([]string, error) {
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		if fs.NArg() == 0 {
			return positional, nil
		}
		positional = append(positional, fs.Arg(0))
		args = fs.Args()[1:]
	}
}

func parseSeeds(text string) ([]int64, error) {
	if text == "" {
		return nil, nil
	}
	from, to, isRange := strings.Cut(text, "..")
	first, err := strconv.ParseInt(from, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("bad --seeds %q; use 7 or 1..20", text)
	}
	last := first
	if isRange {
		if last, err = strconv.ParseInt(to, 10, 64); err != nil || last < first || last-first >= 100000 {
			return nil, fmt.Errorf("bad --seeds %q; use 7 or 1..20", text)
		}
	}
	var out []int64
	for seed := first; seed <= last; seed++ {
		out = append(out, seed)
	}
	return out, nil
}

func printReport(w io.Writer, rep *Report, summarize bool) {
	passed := map[string]int{}
	var order []string
	shotsOf := map[string][]string{}
	setIn := map[string][]string{}
	for _, r := range rep.Results {
		if r.OK && summarize {
			if passed[r.Scenario]++; passed[r.Scenario] == 1 {
				order = append(order, r.Scenario)
			}
			setIn[r.Scenario] = r.Set
			shotsOf[r.Scenario] = append(shotsOf[r.Scenario], r.Shots...)
			continue
		}
		word := "PASS"
		if !r.OK {
			word = "FAIL"
		}
		fmt.Fprintf(w, "%s  %s  seed %d  %d ticks in %dms  %s\n", word, r.Scenario, r.Seed, r.Ticks, r.WallMS, r.Status)
		for _, file := range r.Shots {
			fmt.Fprintf(w, "      shot %s\n", file)
		}
		if len(r.Set) > 0 {
			fmt.Fprintf(w, "      set by the scenario, not reached by playing: %s\n", strings.Join(r.Set, ", "))
		}
		if r.OK {
			for _, text := range r.Warnings {
				fmt.Fprintf(w, "      warning: %s\n", text)
			}
			continue
		}
		failed := -1
		for _, x := range r.Expects {
			if x.OK {
				continue
			}
			if failed < 0 || x.Tick < failed {
				failed = x.Tick
			}
			detail := x.Reason
			if len(x.Actual) > 0 {
				detail = "got " + string(x.Actual)
			}
			fmt.Fprintf(w, "      %s at tick %d: %s: %s\n", x.Step, x.Tick, x.Check, detail)
		}
		for _, x := range r.Errors {
			fmt.Fprintf(w, "      %s at tick %d: %s%s\n", x.Kind, x.Tick, x.Message, at(x.At))
		}
		for _, text := range r.Warnings {
			fmt.Fprintf(w, "      warning: %s\n", text)
		}
		printTrace(w, r.Trace, failed)
		if failed < 0 && len(r.Errors) == 0 && r.LogTail != "" {
			fmt.Fprintf(w, "%s\n", r.LogTail)
		}
	}
	for _, name := range order {
		fmt.Fprintf(w, "PASS  %s  %d runs\n", name, passed[name])
		if len(setIn[name]) > 0 {
			fmt.Fprintf(w, "      set by the scenario, not reached by playing: %s\n", strings.Join(setIn[name], ", "))
		}
		for _, file := range shotsOf[name] {
			fmt.Fprintf(w, "      shot %s\n", file)
		}
	}
	for _, d := range rep.Drift {
		fmt.Fprintf(w, "DRIFT %s  seed %d  first seen at tick %d  %s\n", d.Scenario, d.Seed, d.Tick, d.Note)
		for _, v := range d.Values {
			fmt.Fprintf(w, "      %s: %s vs %s\n", v.State, v.A, v.B)
		}
	}
	fmt.Fprintf(w, "%d/%d passed, %d drifted, %dms, %.0fx real time\n",
		rep.Passed, rep.Runs, len(rep.Drift), rep.WallMS, rep.Speedup)
}
