// Command gdpilot plays scripted tests against a Godot project without a window.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const usage = `gdpilot: headless playtests for Godot projects

  gdpilot play  SCENARIO.json        [flags]   run one scenario
  gdpilot swarm SCENARIO.json|DIR... [flags]   run many in parallel

Exit codes: 0 passed, 1 a run failed or drifted, 2 bad usage or setup.
Run "gdpilot play -h" for flags.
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
	command := args[0]
	if command != "play" && command != "swarm" {
		return false, fmt.Errorf("unknown command %q; use play or swarm", command)
	}
	defaultGodot := os.Getenv("GODOT")
	if defaultGodot == "" {
		defaultGodot = "godot"
	}
	fs := flag.NewFlagSet("gdpilot "+command, flag.ContinueOnError)
	fs.SetOutput(stderr)
	project := fs.String("project", ".", "Godot project directory")
	godot := fs.String("godot", defaultGodot, "Godot binary (or $GODOT)")
	asJSON := fs.Bool("json", false, "print one JSON report on stdout")
	timeout := fs.Duration("timeout", time.Minute, "wall-clock limit per run")
	importTimeout := fs.Duration("import-timeout", 10*time.Minute, "wall-clock limit for the import")
	importMode := fs.String("import", "auto", "refresh the import cache: auto, always or never")
	seeds := fs.String("seeds", "", "override the scenario seed: 7 or 1..20")
	repeat := fs.Int("repeat", 1, "run each seed this many times and compare state")
	jobs := fs.Int("jobs", max(1, runtime.NumCPU()/2), "parallel Godot processes")
	paths, err := parseInterleaved(fs, args[1:])
	if err != nil {
		return false, err
	}
	if len(paths) == 0 || (command == "play" && len(paths) != 1) {
		return false, fmt.Errorf("%s needs a scenario file", command)
	}
	if *repeat < 1 || *jobs < 1 {
		return false, errors.New("--repeat and --jobs must be at least 1")
	}
	if *importMode != "auto" && *importMode != "always" && *importMode != "never" {
		return false, fmt.Errorf("unknown --import %q", *importMode)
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
		if _, err := compileAll(s.AllowErrors); err != nil {
			return false, fmt.Errorf("%s: %w", path, err)
		}
		if seedList == nil {
			work = append(work, Job{path, s})
		}
		for _, seed := range seedList {
			copied := *s
			copied.Seed = seed
			work = append(work, Job{path, &copied})
		}
	}

	e, err := newEngine(*godot, *project, *importTimeout)
	if err != nil {
		return false, err
	}
	defer e.Close()
	if _, err := e.Import(ctx, *importMode); err != nil {
		return false, err
	}
	e.Timeout = *timeout
	rep, err := runAll(ctx, e, work, *repeat, *jobs)
	if err != nil {
		return false, err
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetEscapeHTML(false)
		return rep.OK, enc.Encode(rep)
	}
	printReport(stdout, rep)
	return rep.OK, nil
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

func printReport(w io.Writer, rep *Report) {
	for _, r := range rep.Results {
		word := "PASS"
		if !r.OK {
			word = "FAIL"
		}
		fmt.Fprintf(w, "%s  %s  seed %d  %d ticks in %dms  %s\n", word, r.Scenario, r.Seed, r.Ticks, r.WallMS, r.Status)
		if r.OK {
			continue
		}
		for _, x := range r.Expects {
			if x.OK {
				continue
			}
			detail := x.Reason
			if len(x.Actual) > 0 {
				detail = "got " + string(x.Actual)
			}
			fmt.Fprintf(w, "      step %d: %s: %s\n", x.Index, x.Check, detail)
		}
		for _, x := range r.Errors {
			fmt.Fprintf(w, "      %s at tick %d: %s (%s)\n", x.Kind, x.Tick, x.Message, x.At)
		}
		if len(r.Expects) == 0 && len(r.Errors) == 0 && r.LogTail != "" {
			fmt.Fprintf(w, "%s\n", r.LogTail)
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
