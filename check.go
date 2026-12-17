package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// checked are the files Godot can load and report problems for.
var checked = map[string]bool{".gd": true, ".tscn": true, ".scn": true, ".tres": true, ".gdshader": true}

// located matches scene errors, which carry their position in the text.
var located = regexp.MustCompile(`^(res://\S+:\d+) - (.*)`)

type Finding struct {
	Phase   string `json:"phase"`          // import, load or boot
	File    string `json:"file,omitempty"` // the file being loaded
	At      string `json:"at,omitempty"`   // where the engine points
	Message string `json:"message"`
}

type CheckReport struct {
	OK       bool      `json:"ok"`
	Files    int       `json:"files"`
	Booted   bool      `json:"booted"`
	Findings []Finding `json:"findings"`
	LogTail  string    `json:"log_tail,omitempty"`
}

func runCheck(ctx context.Context, c *common, args []string) (bool, error) {
	boot := c.fs.String("boot", "main", "scene to run after loading: main, none or a res:// path")
	ticks := c.fs.Int("ticks", 60, "physics ticks to run the boot scene for")
	addons := c.fs.Bool("addons", false, "also check res://addons")
	var allow stringList
	c.fs.Var(&allow, "allow", "ignore errors matching this regex (repeatable)")
	paths, err := c.parse(args)
	if err != nil {
		return false, err
	}
	allowed, err := compileAll(allow)
	if err != nil {
		return false, err
	}
	if *ticks < 1 {
		return false, fmt.Errorf("--ticks must be at least 1")
	}
	e, importErrors, err := c.engine(ctx)
	if err != nil {
		return false, err
	}
	defer e.Close()
	var files []string
	if len(paths) == 0 {
		files, err = projectFiles(e.Project, *addons)
	} else {
		files, err = resPaths(e.Project, paths)
	}
	if err != nil {
		return false, err
	}

	rep := &CheckReport{Files: len(files), Findings: []Finding{}}
	seen := map[[2]string]bool{}
	explained := map[string]bool{}
	add := func(f Finding) {
		if m := located.FindStringSubmatch(f.Message); m != nil && f.At == "" {
			f.At, f.Message = m[1], m[2]
		}
		// This only repeats that the file above did not load.
		if strings.HasPrefix(f.Message, "Failed to load script") && explained[f.File] {
			return
		}
		explained[f.File] = true
		key := [2]string{f.At, f.Message}
		if f.At == "" {
			key[0] = f.File
		}
		if !seen[key] && !matchesAny(allowed, f.Message) {
			seen[key] = true
			rep.Findings = append(rep.Findings, f)
		}
	}
	for _, message := range importErrors {
		add(Finding{Phase: "import", Message: message})
	}
	collect := func(phase, file string, r *Result) {
		for _, x := range r.Errors {
			target := x.Target
			if target == "" {
				target = file
			}
			add(Finding{phase, target, x.At, x.Message})
		}
		if r.Dropped > 0 {
			add(Finding{Phase: phase, File: file, Message: fmt.Sprintf("%d more errors not shown", r.Dropped)})
		}
		if r.Status != "completed" {
			if at := strings.LastIndex(r.LogTail, "GDPILOT_CHECK "); at >= 0 {
				file, _, _ = strings.Cut(r.LogTail[at+len("GDPILOT_CHECK "):], "\n")
			}
			add(Finding{Phase: phase, File: file, Message: "Godot did not finish: " + r.Status})
			rep.LogTail = r.LogTail
		}
	}
	if len(files) > 0 {
		r, err := e.Run(ctx, "check", &Scenario{Ticks: 1, HashEvery: 1}, RunOptions{Check: files})
		if err != nil {
			return false, err
		}
		collect("load", "", r)
	}
	if *boot != "none" && (*boot != "main" || e.hasMainScene) {
		s := &Scenario{Ticks: *ticks, HashEvery: 1}
		name := "main scene"
		if *boot != "main" {
			scene, err := resPaths(e.Project, []string{*boot})
			if err != nil {
				return false, err
			}
			s.Scene, name = scene[0], scene[0]
		}
		r, err := e.Run(ctx, "boot", s, RunOptions{})
		if err != nil {
			return false, err
		}
		collect("boot", name, r)
		rep.Booted = r.Status == "completed"
	}
	rep.OK = len(rep.Findings) == 0
	if *c.asJSON {
		return rep.OK, c.writeJSON(rep)
	}
	printCheck(c.stdout, rep)
	return rep.OK, nil
}

func printCheck(w io.Writer, rep *CheckReport) {
	for _, f := range rep.Findings {
		where := f.At
		if where == "" {
			where = f.File
		}
		fmt.Fprintf(w, "%-6s %s: %s\n", f.Phase, where, f.Message)
		if f.File != "" && f.At != "" && !strings.HasPrefix(f.At, f.File) {
			fmt.Fprintf(w, "       while loading %s\n", f.File)
		}
	}
	if rep.LogTail != "" {
		fmt.Fprintln(w, rep.LogTail)
	}
	word := "PASS"
	if !rep.OK {
		word = "FAIL"
	}
	fmt.Fprintf(w, "%s  %d files loaded, booted: %t, %d problems\n", word, rep.Files, rep.Booted, len(rep.Findings))
}

// projectFiles lists loadable files, skipping what Godot itself skips.
func projectFiles(root string, addons bool) ([]string, error) {
	var out []string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path == root {
				return nil
			}
			_, ignored := os.Stat(filepath.Join(path, ".gdignore"))
			_, nested := os.Stat(filepath.Join(path, "project.godot"))
			if strings.HasPrefix(d.Name(), ".") || ignored == nil || nested == nil ||
				(!addons && path == filepath.Join(root, "addons")) {
				return filepath.SkipDir
			}
			return nil
		}
		if checked[filepath.Ext(path)] {
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			out = append(out, "res://"+filepath.ToSlash(rel))
		}
		return nil
	})
	return out, err
}

// resPaths accepts existing files as res://, project-relative or absolute paths.
func resPaths(root string, paths []string) ([]string, error) {
	var out []string
	for _, p := range paths {
		res, err := resPath(root, p)
		if err != nil {
			return nil, err
		}
		if _, err := os.Stat(filepath.Join(root, strings.TrimPrefix(res, "res://"))); err != nil {
			return nil, fmt.Errorf("%s: no such file in the project", p)
		}
		out = append(out, res)
	}
	return out, nil
}

// resPath is resPaths for one file that need not exist yet.
func resPath(root, p string) (string, error) {
	rel, isRes := strings.CutPrefix(p, "res://")
	if !isRes && filepath.IsAbs(p) {
		var err error
		if rel, err = filepath.Rel(root, p); err != nil {
			return "", err
		}
	}
	if !filepath.IsLocal(rel) {
		return "", fmt.Errorf("%s is outside the project", p)
	}
	return "res://" + filepath.ToSlash(filepath.Clean(rel)), nil
}

type stringList []string

func (l *stringList) String() string     { return strings.Join(*l, ", ") }
func (l *stringList) Set(v string) error { *l = append(*l, v); return nil }
