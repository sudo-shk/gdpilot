package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// InputRequest asks the runner to list bindings, or to encode Keys.
type InputRequest struct {
	Keys []string `json:"keys"`
}

var actionName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// runInput lists the project's input actions or replaces one action's bindings.
func runInput(ctx context.Context, c *common, args []string) (bool, error) {
	remove := c.fs.Bool("remove", false, "remove the action")
	words, err := c.parse(args)
	if err != nil {
		return false, err
	}
	if len(words) > 0 && !actionName.MatchString(words[0]) {
		return false, fmt.Errorf("%q is not a usable action name; use letters, digits and _", words[0])
	}
	if *remove && len(words) != 1 {
		return false, errors.New("--remove takes one action")
	}
	if !*remove && len(words) == 1 {
		return false, errors.New("input needs the keys too, like: gdpilot input jump Space W")
	}
	e, err := newEngine(*c.godot, *c.project, *c.timeout)
	if err != nil {
		return false, err
	}
	defer e.Close()
	path := filepath.Join(e.Project, "project.godot")
	config, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	if *remove {
		changed, found, err := setInput(string(config), words[0], "")
		if err != nil {
			return false, err
		}
		if !found {
			return false, fmt.Errorf("project.godot has no action %q", words[0])
		}
		if err := replaceFile(path, []byte(changed)); err != nil {
			return false, err
		}
		return true, c.reply(map[string]any{"ok": true, "removed": words[0]}, "removed "+words[0])
	}
	req := &InputRequest{Keys: []string{}}
	if len(words) > 1 {
		req.Keys = words[1:]
	}
	r, err := e.Run(ctx, "input", &Scenario{Ticks: 1, HashEvery: 1}, RunOptions{Input: req})
	if err != nil {
		return false, err
	}
	var reply struct {
		Error   string              `json:"error"`
		Stored  string              `json:"stored"`
		Keys    []string            `json:"keys"`
		Actions map[string][]string `json:"actions"`
	}
	if r.Status != "completed" {
		return false, fmt.Errorf("Godot did not finish: %s\n%s", r.Status, r.LogTail)
	}
	if err := json.Unmarshal(r.edit, &reply); err != nil {
		return false, err
	}
	if reply.Error != "" {
		return false, errors.New(reply.Error)
	}
	if len(words) == 0 {
		if reply.Actions == nil {
			return false, errors.New("the input actions could not be read")
		}
		var lines []string
		for _, name := range slices.Sorted(maps.Keys(reply.Actions)) {
			lines = append(lines, name+": "+strings.Join(reply.Actions[name], ", "))
		}
		if len(lines) == 0 {
			lines = []string{"no input actions yet; add one with: gdpilot input jump Space W"}
		}
		return true, c.reply(map[string]any{"ok": true, "actions": reply.Actions}, strings.Join(lines, "\n"))
	}
	if reply.Stored == "" {
		return false, errors.New("the keys could not be encoded")
	}
	changed, _, err := setInput(string(config), words[0], reply.Stored)
	if err != nil {
		return false, err
	}
	if err := replaceFile(path, []byte(changed)); err != nil {
		return false, err
	}
	return true, c.reply(map[string]any{"ok": true, "action": words[0], "keys": reply.Keys},
		words[0]+": "+strings.Join(reply.Keys, ", "))
}

func (c *common) reply(value any, text string) error {
	if *c.asJSON {
		return c.writeJSON(value)
	}
	_, err := fmt.Fprintln(c.stdout, text)
	return err
}

// setInput replaces, adds or (with an empty value) removes one action in the
// text of project.godot, leaving everything else as it is.
func setInput(config, action, value string) (string, bool, error) {
	entry := ""
	if value != "" {
		entry = action + "=" + value + "\n"
	}
	start, end := section(config, "input")
	if start < 0 {
		if value == "" {
			return config, false, nil
		}
		return strings.TrimRight(config, "\n") + "\n\n[input]\n\n" + entry, false, nil
	}
	for at := start; at < end; {
		size, err := entryLength(config[at:end])
		if err != nil {
			return "", false, err
		}
		if strings.HasPrefix(config[at:], action+"=") {
			return config[:at] + entry + config[at+size:], true, nil
		}
		at += size
	}
	body := strings.TrimRight(config[:end], "\n") + "\n"
	if strings.HasSuffix(body, "[input]\n") {
		body += "\n"
	}
	rest := config[end:]
	if rest != "" {
		rest = "\n" + rest
	}
	return body + entry + rest, false, nil
}

// section returns the span of a section's body, or -1 if there is none.
func section(config, name string) (int, int) {
	start := -1
	for at := 0; at < len(config); {
		size, err := entryLength(config[at:])
		if err != nil {
			size = len(config) - at
		}
		line := strings.TrimSpace(config[at : at+size])
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			if start >= 0 {
				return start, at
			}
			if line == "["+name+"]" {
				start = at + size
			}
		}
		at += size
	}
	return start, len(config)
}

// entryLength measures one line, or one value that continues over several.
func entryLength(text string) (int, error) {
	depth, quoted := 0, false
	for i := 0; i < len(text); i++ {
		switch ch := text[i]; {
		case quoted && ch == '\\':
			i++
		case ch == '"':
			quoted = !quoted
		case quoted:
		case ch == ';' && depth == 0:
			if n := strings.IndexByte(text[i:], '\n'); n >= 0 {
				return i + n + 1, nil
			}
			return len(text), nil
		case strings.IndexByte("{[(", ch) >= 0:
			depth++
		case strings.IndexByte("}])", ch) >= 0:
			depth--
		case ch == '\n' && depth <= 0:
			return i + 1, nil
		}
	}
	if depth > 0 || quoted {
		return 0, errors.New("project.godot has an unfinished value; fix it first")
	}
	return len(text), nil
}
