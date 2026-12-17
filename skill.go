package main

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

//go:embed skills/gdpilot/SKILL.md
var skillSource []byte

// runSkill prints the instructions for agents, or installs them in a project.
func runSkill(_ context.Context, c *common, args []string) (bool, error) {
	install := c.fs.Bool("install", false, "write the skill into the project instead of printing it")
	dir := c.fs.String("dir", filepath.Join(".agents", "skills"), "skills folder to install into, relative to --project")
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
	base := *dir
	if !filepath.IsAbs(base) {
		base = filepath.Join(*c.project, base)
	}
	path := filepath.Join(base, "gdpilot", "SKILL.md")
	status := "installed"
	if old, err := os.ReadFile(path); err == nil {
		if bytes.Equal(old, skillSource) {
			status = "already up to date:"
		} else if !*force {
			return false, fmt.Errorf("%s differs from this version; use --force to replace it", path)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if err := replaceFile(path, skillSource); err != nil {
		return false, err
	}
	if *c.asJSON {
		return true, c.writeJSON(map[string]any{"ok": true, "path": path})
	}
	fmt.Fprintln(c.stdout, status, path)
	return true, nil
}
