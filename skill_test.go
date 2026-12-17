package main

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestDocumentedExamplesAreValid(t *testing.T) {
	block := regexp.MustCompile("(?s)```json\n(.*?)```")
	for _, name := range []string{"README.md", "skills/gdpilot/SKILL.md"} {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		found := block.FindAllSubmatch(data, -1)
		if len(found) < 2 {
			t.Errorf("%s: only %d examples", name, len(found))
		}
		for _, m := range found {
			if m[1][0] == '[' {
				_, err = parseOps(m[1])
			} else {
				_, err = parseScenario(m[1])
			}
			if err != nil {
				t.Errorf("%s: %v\n%s", name, err, m[1])
			}
		}
	}
}

func TestSkillFollowsTheStandard(t *testing.T) {
	text := string(skillSource)
	description := regexp.MustCompile(`(?m)^description: (.*)$`).FindStringSubmatch(text)
	if !strings.HasPrefix(text, "---\nname: gdpilot\n") || description == nil || len(description[1]) > 1024 {
		t.Error("bad frontmatter")
	}
	if n := strings.Count(text, "\n"); n > 200 {
		t.Errorf("%d lines; keep it short", n)
	}
}

func TestSkillInstall(t *testing.T) {
	dir := t.TempDir()
	install := func(extra ...string) error {
		_, err := run(t.Context(), append([]string{"skill", "--install", "--project", dir}, extra...), &bytes.Buffer{}, &bytes.Buffer{})
		return err
	}
	path := filepath.Join(dir, ".agents/skills/gdpilot/SKILL.md")
	for range 2 {
		if err := install(); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(path, []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := install(); err == nil {
		t.Error("an edited skill was replaced without --force")
	}
	if err := install("--force"); err != nil || !strings.HasPrefix(read(t, dir, ".agents/skills/gdpilot/SKILL.md"), "---") {
		t.Errorf("not replaced: %v", err)
	}
	if err := install("--dir", "other"); err != nil || read(t, dir, "other/gdpilot/SKILL.md") == "" {
		t.Error(err)
	}
}
