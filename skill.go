package main

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

//go:embed skills/gdpilot/SKILL.md
var skillSource []byte

// runSkill prints the instructions for agents, or installs them in a project.
func runSkill(_ context.Context, c *common, args []string) (bool, error) {
	install := c.fs.Bool("install", false, "write the skill into the project instead of printing it")
	var dirs stringList
	c.fs.Var(&dirs, "dir", "skills folder to install into, relative to --project; repeat it or separate folders with commas (default .agents/skills, and .claude/skills if .claude exists)")
	force := c.fs.Bool("force", false, "replace an installed skill that differs")
	rest, err := c.parse(args)
	if err != nil {
		return false, err
	}
	if len(rest) > 0 {
		return false, errors.New("skill takes no arguments")
	}
	if !*install {
		_, err := c.stdout.Write(skillSource)
		return true, err
	}
	var bases []string
	for _, d := range dirs {
		for _, part := range strings.Split(d, ",") {
			if part = strings.TrimSpace(part); part != "" {
				bases = append(bases, part)
			}
		}
	}
	if len(dirs) == 0 {
		bases = defaultSkillDirs(*c.project)
	} else if len(bases) == 0 {
		return false, errors.New("--dir is empty; give a folder such as .claude/skills")
	}
	// Check every copy before writing any, so one edited copy leaves all of them as they were.
	var paths, statuses, differ []string
	for _, base := range bases {
		if !filepath.IsAbs(base) {
			base = filepath.Join(*c.project, base)
		}
		path := filepath.Join(base, "gdpilot", "SKILL.md")
		if slices.Contains(paths, path) {
			continue
		}
		status := "installed"
		if old, err := os.ReadFile(path); err == nil {
			if bytes.Equal(old, skillSource) {
				status = "already up to date:"
			} else if *force {
				status = "replaced"
			} else {
				differ = append(differ, path)
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
		paths, statuses = append(paths, path), append(statuses, status)
	}
	if len(differ) > 0 {
		return false, fmt.Errorf("%s differs from this version (edited, or from another gdpilot); nothing was written. Use --force to replace it", strings.Join(differ, " and "))
	}
	for _, path := range paths {
		if err := replaceFile(path, skillSource); err != nil {
			return false, err
		}
	}
	if *c.asJSON {
		return true, c.writeJSON(map[string]any{"ok": true, "paths": paths})
	}
	for i, path := range paths {
		fmt.Fprintln(c.stdout, statuses[i], path)
	}
	return true, nil
}

// defaultSkillDirs is the open standard's folder, plus the folders of agents
// that read their own and are already set up in the project.
func defaultSkillDirs(project string) []string {
	dirs := []string{filepath.Join(".agents", "skills")}
	if info, err := os.Stat(filepath.Join(project, ".claude")); err == nil && info.IsDir() {
		dirs = append(dirs, filepath.Join(".claude", "skills"))
	}
	return dirs
}
