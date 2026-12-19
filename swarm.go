package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"sort"
	"sync"
	"time"
)

// Job is one scenario at one seed, run Repeat times to detect drift.
type Job struct {
	Name     string
	Scenario *Scenario
	Shots    string // see RunOptions.Shots
}

// Drift reports that identical runs produced different state.
type Drift struct {
	Scenario string       `json:"scenario"`
	Seed     int64        `json:"seed"`
	Tick     int          `json:"first_differing_tick"`
	Values   []DriftValue `json:"values"`
	Note     string       `json:"note,omitempty"`
}

type DriftValue struct {
	State string          `json:"state"`
	A     json.RawMessage `json:"a"`
	B     json.RawMessage `json:"b"`
}

type Report struct {
	OK      bool      `json:"ok"`
	Runs    int       `json:"runs"`
	Passed  int       `json:"passed"`
	Jobs    int       `json:"jobs"`
	WallMS  int64     `json:"wall_ms"`
	Speedup float64   `json:"speedup"`
	Drift   []Drift   `json:"drift"`
	Results []*Result `json:"results"`
}

// repeatDelay is the extra startup pause, in microseconds, each repeat gets.
// Processes started together run in lockstep and can read the same clock value,
// which would hide state that depends on real time.
const repeatDelay = 7013

func runAll(ctx context.Context, e *Engine, jobs []Job, repeat, workers int, failFast bool) (*Report, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	results := make([]*Result, len(jobs)*repeat)
	next := make(chan int)
	var wg sync.WaitGroup
	start := time.Now()
	for range min(workers, len(results)) {
		wg.Go(func() {
			for i := range next {
				job := jobs[i/repeat]
				res, err := e.Run(ctx, job.Name, job.Scenario, RunOptions{Hash: repeat > 1, Delay: i % repeat * repeatDelay, FailFast: failFast,
					Shots: map[bool]string{true: job.Shots}[i%repeat == 0]})
				if err != nil {
					cancel(err)
					continue
				}
				results[i] = res
			}
		})
	}
feed:
	for i := range results {
		select {
		case next <- i:
		case <-ctx.Done():
			break feed
		}
	}
	close(next)
	wg.Wait()
	if ctx.Err() != nil {
		return nil, context.Cause(ctx)
	}
	wall := time.Since(start)

	rep := &Report{OK: true, Runs: len(results), Jobs: workers, WallMS: wall.Milliseconds(),
		Drift: []Drift{}, Results: results}
	simulated := 0.0
	for _, r := range results {
		simulated += float64(r.Ticks) / float64(e.tps)
		if r.OK {
			rep.Passed++
		}
	}
	rep.Speedup = simulated / wall.Seconds()
	for i, job := range jobs {
		drift, err := findDrift(ctx, e, job, results[i*repeat:(i+1)*repeat])
		if err != nil {
			return nil, err
		}
		if drift != nil {
			rep.Drift = append(rep.Drift, *drift)
		}
	}
	rep.OK = rep.Passed == rep.Runs && len(rep.Drift) == 0
	sort.SliceStable(rep.Results, func(i, j int) bool { return !rep.Results[i].OK && rep.Results[j].OK })
	return rep, nil
}

// findDrift compares state hashes and, on a mismatch, replays twice with a full
// state dump to name the values that differ.
func findDrift(ctx context.Context, e *Engine, job Job, all []*Result) (*Drift, error) {
	// A run cut short by a timeout or a crash has fewer hashes, which is not drift.
	runs := slices.DeleteFunc(slices.Clone(all), func(r *Result) bool {
		return r.Status == "timeout" || r.Status == "crashed"
	})
	if len(runs) < 2 {
		return nil, nil
	}
	at := -1
	for _, r := range runs[1:] {
		if i := firstDifference(runs[0].hashes, r.hashes); i >= 0 && (at < 0 || i < at) {
			at = i
		}
	}
	if at < 0 {
		return nil, nil
	}
	d := &Drift{Scenario: job.Name, Seed: job.Scenario.Seed, Tick: at * job.Scenario.HashEvery, Values: []DriftValue{}}
	a, err := e.Run(ctx, job.Name, job.Scenario, RunOptions{Dump: true, DumpAt: d.Tick})
	if err != nil {
		return nil, err
	}
	b, err := e.Run(ctx, job.Name, job.Scenario, RunOptions{Dump: true, DumpAt: d.Tick, Delay: repeatDelay})
	if err != nil {
		return nil, err
	}
	d.Values = diffState(a.dump, b.dump)
	if len(d.Values) == 0 {
		d.Note = "the runs differed, but the two diagnostic replays matched; the drift is intermittent"
	} else if len(d.Values) > 20 {
		d.Values = d.Values[:20]
		d.Note = "showing the first 20 differing values"
	}
	return d, nil
}

func firstDifference(a, b []string) int {
	for i := range min(len(a), len(b)) {
		if a[i] != b[i] {
			return i
		}
	}
	if len(a) != len(b) {
		return min(len(a), len(b))
	}
	return -1
}

func diffState(a, b map[string]json.RawMessage) []DriftValue {
	out := []DriftValue{}
	for key, value := range a {
		if !bytes.Equal(value, b[key]) {
			out = append(out, DriftValue{key, value, b[key]})
		}
	}
	for key, value := range b {
		if _, ok := a[key]; !ok {
			out = append(out, DriftValue{key, nil, value})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].State < out[j].State })
	return out
}

func shortHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:8])
}
