package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

// wireRecording is the input the runner recorded, already written as steps.
type wireRecording struct {
	Steps   []json.RawMessage `json:"steps"`
	Skipped map[string]int    `json:"skipped"`
}

// SessionReport describes one session of a person playing.
type SessionReport struct {
	OK      bool    `json:"ok"`
	File    string  `json:"file,omitempty"` // the recording, with --record
	Seed    int64   `json:"seed"`
	Ticks   int     `json:"ticks"`
	Seconds float64 `json:"seconds"`
	Inputs  int     `json:"inputs,omitempty"`
	// Ended is closed (the player closed the window), game_quit, interrupted
	// (Ctrl+C) or crashed.
	Ended   string         `json:"ended"`
	Errors  []EngineError  `json:"errors"`
	Skipped map[string]int `json:"not_recorded,omitempty"`
	Replay  *ReplayCheck   `json:"replay,omitempty"`
	LogTail string         `json:"log_tail,omitempty"`

	hashes []string // state checkpoints of the session
}

// ReplayCheck compares a headless replay of the file with the session.
type ReplayCheck struct {
	Matches bool   `json:"matches"`
	Status  string `json:"status"`
	// DiffersAt is the first checkpoint where the game's state differed, if any.
	DiffersAt *int     `json:"differs_at_tick,omitempty"`
	Problems  []string `json:"problems,omitempty"`
}

func runGame(ctx context.Context, c *common, args []string) (bool, error) {
	file := c.fs.String("record", "", "save what the player does to this .json scenario, which play replays")
	scene := c.fs.String("scene", "", "scene to start in (default: the --from scenario's, or the main scene)")
	from := c.fs.String("from", "", "play this scenario's inputs first, then hand over to the player")
	seed := c.fs.Int64("seed", 0, "random seed (default: the --from scenario's, or a new one)")
	force := c.fs.Bool("force", false, "with --record, replace the file if it exists")
	paths, err := c.parse(args)
	if err != nil {
		return false, err
	}
	if len(paths) > 0 {
		return false, fmt.Errorf("run takes no %q; to save the session, use --record %s", paths[0], paths[0])
	}
	record := *file != ""
	if record {
		if !strings.EqualFold(filepath.Ext(*file), ".json") {
			return false, fmt.Errorf("%s: the recording is a scenario, so give it a .json name", *file)
		}
		if _, err := os.Stat(*file); err == nil && !*force {
			return false, fmt.Errorf("%s exists; choose another name, or pass --force to replace it", *file)
		}
	}
	if err := needDesktop(); err != nil {
		return false, err
	}
	if !isTerminal() {
		return false, errors.New("run waits for a person to play the game and close its window, and nobody is at a " +
			"terminal to do that (stdin is not one). An agent should ask the person to run it in their own terminal")
	}
	s := &Scenario{HashEvery: 10}
	if *from != "" {
		if s, err = loadScenario(*from); err != nil {
			return false, err
		}
		s.Watch, s.Ticks = nil, 0
	}
	seedSet := false
	c.fs.Visit(func(f *flag.Flag) { seedSet = seedSet || f.Name == "seed" })
	if seedSet {
		s.Seed = *seed
	} else if *from == "" {
		s.Seed = rand.Int64N(1_000_000)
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

	note := "Ctrl+C here also stops."
	if record {
		note = "Ctrl+C here also stops, and keeps what was recorded."
	}
	fmt.Fprintln(c.stderr, "gdpilot: play in the game window, and close it when you are done. "+note)
	rep, recorded, err := e.Session(ctx, s, record)
	if err != nil {
		return false, err
	}
	rep.OK = len(rep.Errors) == 0 && rep.Ended != "crashed"
	if record {
		rep.File = *file
		if err := os.WriteFile(*file, recorded, 0o644); err != nil {
			return false, err
		}
		replay, err := parseScenario(recorded)
		if err != nil {
			return false, fmt.Errorf("the recording in %s does not load as a scenario, which is a bug in gdpilot: %w", *file, err)
		}
		if rep.Ended != "interrupted" && rep.Ended != "crashed" {
			// A replay can take longer than the session on a slow headless machine.
			e.Timeout = max(*c.timeout, 2*time.Duration(rep.Seconds*float64(time.Second)))
			if rep.Replay, err = e.checkReplay(ctx, *file, replay, rep); err != nil {
				return false, err
			}
		}
		rep.OK = rep.OK && rep.Replay != nil && rep.Replay.Matches
	}
	if *c.asJSON {
		return rep.OK, c.writeJSON(rep)
	}
	printSession(c.stdout, rep)
	return rep.OK, nil
}

// isTerminal reports whether a person could be at the keyboard. Agents and
// scripts usually run commands with stdin from /dev/null or a pipe.
var isTerminal = func() bool {
	in, err := os.Stdin.Stat()
	if err != nil || in.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	null, err := os.Stat(os.DevNull)
	return err != nil || !os.SameFile(in, null)
}

// needDesktop fails early when there is no screen for the window to open on.
func needDesktop() error {
	if runtime.GOOS != "linux" && runtime.GOOS != "freebsd" {
		return nil
	}
	if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
		return errors.New("run opens a window for a person to play in, but there is no display " +
			"($DISPLAY and $WAYLAND_DISPLAY are empty); run it in a desktop session, not over SSH or in CI")
	}
	return nil
}

// Session opens the game in a window on the user's screen until the player
// closes it. With record, it also returns what they did as a scenario file.
func (e *Engine) Session(ctx context.Context, s *Scenario, record bool) (*SessionReport, []byte, error) {
	l, err := e.launch(ctx, 0, s, RunOptions{Live: true, Record: record, Hash: record}, nil, nil)
	if err != nil {
		return nil, nil, err
	}
	rep := &SessionReport{Seed: s.Seed, Errors: []EngineError{}, Seconds: l.wall.Round(100 * time.Millisecond).Seconds()}
	switch {
	case l.wire != nil && l.wire.Status == "scene_failed":
		return nil, nil, fmt.Errorf("could not load the scene %q; check the path, or run gdpilot check", s.Scene)
	case l.wire != nil && l.wire.Status == "set_failed":
		var why []string
		for _, x := range l.wire.Errors {
			if strings.HasPrefix(x.Message, setFailed) {
				why = append(why, strings.TrimPrefix(x.Message, "gdpilot: "))
			}
		}
		return nil, nil, errors.New(strings.Join(why, "; "))
	case l.wire == nil && errors.Is(ctx.Err(), context.Canceled):
		return nil, nil, errors.New("stopped before the game started")
	case l.wire == nil:
		return nil, nil, fmt.Errorf("the game did not start. Run gdpilot check to find "+
			"errors; if Godot could not open a window, run the game once from the editor. Godot said:\n%s", tail(l.out, 20))
	}
	wire := l.wire
	rep.Ticks, rep.Ended, rep.hashes = wire.Ticks, wire.Status, wire.Hashes
	if wire.Status == "running" {
		// The last progress the runner saved, a second or two before the end.
		rep.Ended = "crashed"
		if errors.Is(ctx.Err(), context.Canceled) {
			rep.Ended = "interrupted"
		} else {
			rep.LogTail = tail(l.out, 40)
		}
	}
	allowed, err := compileAll(s.AllowErrors)
	if err != nil {
		return nil, nil, err
	}
	for _, x := range wire.Errors {
		if x.Kind != "warning" && (!matchesAny(allowed, x.Message) || strings.HasPrefix(x.Message, setFailed)) {
			rep.Errors = append(rep.Errors, x)
		}
	}
	if !record {
		return rep, nil, nil
	}
	rec := wire.Recorded
	if rec == nil {
		return nil, nil, errors.New("the runner sent no recording, which is a bug in gdpilot")
	}
	rep.Inputs, rep.Skipped = len(rec.Steps), rec.Skipped
	if len(rep.Skipped) == 0 {
		rep.Skipped = nil
	}
	steps := slices.Clone(rec.Steps)
	// Inputs held when the session ended last until then, or one tick more.
	ticks := wire.Ticks
	for _, raw := range steps {
		var step Step
		if err := json.Unmarshal(raw, &step); err != nil {
			return nil, nil, fmt.Errorf("unreadable recorded step %s: %w", raw, err)
		}
		ticks = max(ticks, step.At+step.For)
	}
	if wire.Status == "game_quit" {
		// The game quits at the end of the tick that asks it to.
		steps = append(steps, json.RawMessage(fmt.Sprintf(`{"at":%d,"expect_quit":true,"within":1}`, max(0, wire.Ticks-1))))
		ticks = 0
	}
	file := recordedFile{Scene: s.Scene, Seed: s.Seed, Ticks: ticks, AllowErrors: s.AllowErrors, IgnoreState: s.IgnoreState, Set: s.Set, Steps: steps}
	if s.HashEvery != 10 {
		file.HashEvery = s.HashEvery
	}
	data, err := file.encode()
	if err != nil {
		return nil, nil, err
	}
	return rep, data, nil
}

// checkReplay plays the recording headless, as play will, and compares the
// game's state with the session's at every checkpoint.
func (e *Engine) checkReplay(ctx context.Context, name string, s *Scenario, session *SessionReport) (*ReplayCheck, error) {
	r, err := e.Run(ctx, name, s, RunOptions{Hash: true})
	if err != nil {
		return nil, err
	}
	check := &ReplayCheck{Status: r.Status}
	var problems []string
	// A replay that ends early shows in its status, below.
	if i := firstDifference(session.hashes, r.hashes); i >= 0 && i < min(len(session.hashes), len(r.hashes)) {
		tick := i * s.HashEvery
		check.DiffersAt = &tick
		problems = append(problems, fmt.Sprintf("the game's state differs from tick %d (%.1fs in): positions, velocities or script variables", tick, float64(tick)/float64(e.tps)))
	}
	for _, x := range r.Expects {
		if !x.OK {
			problems = append(problems, x.Check+": "+x.Reason)
		}
	}
	if r.Status != "completed" && r.Status != "quit_as_expected" {
		problems = append(problems, "the replay ended with "+r.Status)
	}
	// The replay must meet the same errors, no more and no fewer.
	key := func(x EngineError) string { return x.Kind + ": " + x.Message + at(x.At) }
	seen := map[string]int{}
	for _, x := range session.Errors {
		seen[key(x)]++
	}
	for _, x := range r.Errors {
		seen[key(x)]--
	}
	for _, text := range slices.Sorted(maps.Keys(seen)) {
		if n := seen[text]; n > 0 {
			problems = append(problems, "the replay did not hit "+text)
		} else if n < 0 {
			problems = append(problems, "only the replay hit "+text)
		}
	}
	check.Matches, check.Problems = len(problems) == 0, problems
	return check, nil
}

// recordedFile is a recording as written to disk: a plain scenario.
type recordedFile struct {
	Scene       string                     `json:"scene,omitempty"`
	Seed        int64                      `json:"seed"`
	Ticks       int                        `json:"ticks,omitempty"`
	HashEvery   int                        `json:"hash_every,omitempty"`
	AllowErrors []string                   `json:"allow_errors,omitempty"`
	IgnoreState []string                   `json:"ignore_state,omitempty"`
	Set         map[string]json.RawMessage `json:"set,omitempty"`
	Steps       []json.RawMessage          `json:"steps,omitempty"` // written by encode
}

// encode writes one step per line, so a person or an agent can read and edit it.
func (f recordedFile) encode() ([]byte, error) {
	head := f
	head.Steps = nil
	data, err := json.MarshalIndent(head, "", "  ")
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	b.Write(data[:len(data)-2]) // up to the closing brace
	b.WriteString(",\n  \"steps\": [")
	for i, step := range f.Steps {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString("\n    ")
		b.Write(spaced(step))
	}
	b.WriteString("\n  ]\n}\n")
	return b.Bytes(), nil
}

// spaced puts a space after the colons and commas of compact JSON.
func spaced(compact []byte) []byte {
	var out []byte
	quoted, escaped := false, false
	for _, ch := range compact {
		out = append(out, ch)
		switch {
		case escaped:
			escaped = false
		case quoted && ch == '\\':
			escaped = true
		case ch == '"':
			quoted = !quoted
		case !quoted && (ch == ':' || ch == ','):
			out = append(out, ' ')
		}
	}
	return out
}

func printSession(w io.Writer, rep *SessionReport) {
	how := map[string]string{"closed": "until you closed the window", "game_quit": "until the game quit",
		"interrupted": "until Ctrl+C", "crashed": "until the game crashed"}[rep.Ended]
	if rep.File == "" {
		fmt.Fprintf(w, "played %s, %s\n", time.Duration(rep.Seconds*float64(time.Second)).Round(time.Second), how)
	} else {
		fmt.Fprintf(w, "recorded %d ticks (%.1fs), %d inputs, seed %d, %s\n", rep.Ticks, rep.Seconds, rep.Inputs, rep.Seed, how)
		fmt.Fprintf(w, "      saved %s\n", rep.File)
	}
	for _, x := range rep.Errors {
		fmt.Fprintf(w, "      %s at tick %d: %s%s\n", x.Kind, x.Tick, x.Message, at(x.At))
	}
	for _, what := range slices.Sorted(maps.Keys(rep.Skipped)) {
		fmt.Fprintf(w, "      not recorded, so the replay goes without it: %s (%d times)\n", what, rep.Skipped[what])
	}
	if rep.LogTail != "" {
		fmt.Fprintf(w, "%s\n", rep.LogTail)
	}
	if rep.File == "" {
		switch {
		case len(rep.Errors) > 0:
			fmt.Fprintf(w, "%d errors while you played. To give an agent the same game, play again with --record FILE.json.\n", len(rep.Errors))
		case rep.Ended != "crashed":
			fmt.Fprintln(w, "no errors")
		}
		return
	}
	switch {
	case rep.Replay == nil && rep.Ended == "interrupted":
		fmt.Fprintf(w, "REPLAY NOT CHECKED: the last second or two may be missing. Run gdpilot play %s to see whether it plays the same.\n", rep.File)
	case rep.Replay == nil:
		fmt.Fprintf(w, "REPLAY NOT CHECKED: the game crashed while you played. Run gdpilot play %s to see whether the replay crashes too.\n", rep.File)
	case rep.Replay.Matches && len(rep.Errors) > 0:
		fmt.Fprintf(w, "REPLAY MATCHES, errors included: gdpilot play %s shows them again.\n", rep.File)
	case rep.Replay.Matches:
		fmt.Fprintf(w, "REPLAY MATCHES: gdpilot play %s plays what you played.\n", rep.File)
	default:
		fmt.Fprintf(w, "REPLAY DIFFERS from what you played, so gdpilot play %s does not show the same game:\n", rep.File)
		for _, text := range rep.Replay.Problems {
			fmt.Fprintf(w, "      %s\n", text)
		}
		fmt.Fprintf(w, "      gdpilot play %s --repeat 3 names values that change from run to run. Common causes: wall-clock time or\n", rep.File)
		fmt.Fprintln(w, "      randomize() in game code (see Determinism in the README), or input the game reads in a way a replay cannot send.")
	}
}
