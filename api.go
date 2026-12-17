package main

import (
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

//go:embed docs.gd
var docsSource []byte

// DocClass is one engine class as the editor documents it.
type DocClass struct {
	Name        string      `json:"name"`
	Inherits    string      `json:"inherits,omitempty"`
	Brief       string      `json:"brief_description,omitempty"`
	Description string      `json:"description,omitempty"`
	Properties  []DocMember `json:"properties,omitempty"`
	Methods     []DocMember `json:"methods,omitempty"`
	Signals     []DocMember `json:"signals,omitempty"`
	Constants   []DocMember `json:"constants,omitempty"`
	Annotations []DocMember `json:"annotations,omitempty"`
	Builders    []DocMember `json:"constructors,omitempty"`
	Operators   []DocMember `json:"operators,omitempty"`
	Theme       []DocMember `json:"theme_properties,omitempty"`
}

type DocMember struct {
	Name        string   `json:"name"`
	Type        string   `json:"type,omitempty"`
	Return      string   `json:"return_type,omitempty"`
	ReturnEnum  string   `json:"return_enum,omitempty"`
	Enum        string   `json:"enumeration,omitempty"`
	Default     string   `json:"default_value,omitempty"`
	Value       string   `json:"value,omitempty"`
	Qualifiers  string   `json:"qualifiers,omitempty"`
	Arguments   []DocArg `json:"arguments,omitempty"`
	Description string   `json:"description,omitempty"`
	Deprecated  string   `json:"deprecated_message,omitempty"`
}

type DocArg struct {
	Name    string `json:"name"`
	Type    string `json:"type"`
	Enum    string `json:"enumeration,omitempty"`
	Default string `json:"default_value,omitempty"`
}

type DocHit struct {
	Name      string     `json:"name"`
	Kind      string     `json:"kind"`
	Signature string     `json:"signature"`
	Summary   string     `json:"summary,omitempty"`
	Member    *DocMember `json:"-"`
}

type APIReport struct {
	OK          bool      `json:"ok"`
	Godot       string    `json:"godot"`
	Class       *DocClass `json:"class,omitempty"`
	Members     []DocHit  `json:"members,omitempty"`
	Suggestions []string  `json:"suggestions,omitempty"`
	More        int       `json:"more,omitempty"`
}

func runAPI(ctx context.Context, c *common, args []string) (bool, error) {
	search := c.fs.Bool("search", false, "find every name or description containing all the words")
	limit := c.fs.Int("max", 20, "most search results to list")
	words, err := c.parse(args)
	if err != nil {
		return false, err
	}
	if len(words) == 0 || (!*search && len(words) != 1) {
		return false, errors.New("api needs one name, like Node2D, Node2D.position or lerp; use --search for words")
	}
	if *limit < 1 {
		return false, errors.New("--max must be at least 1")
	}
	classes, version, err := loadDocs(ctx, *c.godot, c)
	if err != nil {
		return false, err
	}
	rep := &APIReport{Godot: version}
	if *search {
		hits := searchDocs(classes, words)
		rep.OK = len(hits) > 0
		rep.More = max(0, len(hits)-*limit)
		rep.Members = hits[:min(len(hits), *limit)]
	} else {
		lookUp(classes, words[0], rep)
	}
	if *c.asJSON {
		return rep.OK, c.writeJSON(rep)
	}
	printAPI(c.stdout, rep, *search)
	return rep.OK, nil
}

// loadDocs returns the class reference of the Godot binary, building it from the
// editor's own offline copy the first time a version is seen.
func loadDocs(ctx context.Context, godot string, c *common) (map[string]*DocClass, string, error) {
	e, err := newToolEngine(godot, *c.timeout)
	if err != nil {
		return nil, "", err
	}
	defer e.Close()
	out, err := e.exec(ctx, nil, "--version")
	if err != nil {
		return nil, "", err
	}
	version := strings.TrimSpace(out)
	cache, err := os.UserCacheDir()
	if err != nil {
		return nil, "", err
	}
	path := filepath.Join(cache, "gdpilot", "docs-"+shortHash(version)+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		if data, err = e.buildDocs(ctx); err != nil {
			return nil, "", err
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return nil, "", err
		}
		if err := replaceFile(path, data); err != nil {
			return nil, "", err
		}
	}
	var list []*DocClass
	if err := json.Unmarshal(data, &list); err != nil {
		os.Remove(path)
		return nil, "", fmt.Errorf("unreadable documentation cache, removed it: %w", err)
	}
	classes := make(map[string]*DocClass, len(list))
	for _, class := range list {
		classes[class.Name] = class
	}
	return classes, version, nil
}

// newToolEngine runs Godot on an empty project, for work that needs no game.
func newToolEngine(godot string, timeout time.Duration) (*Engine, error) {
	dir, err := os.MkdirTemp("", "gdpilot-empty-")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(dir, "project.godot"), []byte("config_version=5\n"), 0o644); err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	e, err := newEngine(godot, dir, timeout)
	if err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	e.ownsProject = true
	return e, nil
}

func (e *Engine) buildDocs(ctx context.Context) ([]byte, error) {
	home := filepath.Join(e.tmp, "home")
	env := isolatedEnv(home)
	out, err := e.exec(ctx, env, "--headless", "--editor", "--quit", "--path", e.Project)
	if err != nil {
		return nil, fmt.Errorf("could not start the editor to read its documentation: %w\n%s", err, tail(out, 20))
	}
	var found string
	err = filepath.WalkDir(home, func(path string, d os.DirEntry, err error) error {
		if err == nil && strings.HasPrefix(d.Name(), "editor_doc_cache") {
			found = path
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	if found == "" {
		return nil, errors.New("the editor did not write its documentation cache")
	}
	script, result := filepath.Join(e.tmp, "docs.gd"), filepath.Join(e.tmp, "docs.json")
	if err := os.WriteFile(script, docsSource, 0o644); err != nil {
		return nil, err
	}
	env = append(env, "GDPILOT_DOCS="+found, "GDPILOT_RESULT="+result)
	if out, err = e.exec(ctx, env, "--headless", "--path", e.Project, "--script", script); err != nil {
		return nil, fmt.Errorf("could not read the documentation cache: %w\n%s", err, tail(out, 20))
	}
	return os.ReadFile(result)
}

type memberGroup struct {
	kind  string
	items []DocMember
}

func (c *DocClass) groups() []memberGroup {
	return []memberGroup{{"property", c.Properties}, {"method", c.Methods}, {"signal", c.Signals},
		{"constant", c.Constants}, {"annotation", c.Annotations}, {"constructor", c.Builders},
		{"operator", c.Operators}, {"theme property", c.Theme}}
}

// find returns the members with this name, or the values of the enum with it.
func (c *DocClass) find(name string) []DocHit {
	var out []DocHit
	for _, g := range c.groups() {
		for i, m := range g.items {
			if strings.EqualFold(m.Name, name) || (g.kind == "constant" && strings.EqualFold(m.Enum, name)) {
				out = append(out, c.hit(g.kind, &g.items[i]))
			}
		}
	}
	return out
}

func (c *DocClass) hit(kind string, m *DocMember) DocHit {
	return DocHit{c.Name + "." + m.Name, kind, m.signature(kind), plainText(m.Description), m}
}

func (m *DocMember) signature(kind string) string {
	switch kind {
	case "property", "theme property":
		text := m.Name + ": " + cmp.Or(m.Enum, m.Type)
		if m.Default != "" {
			text += " = " + m.Default
		}
		return text
	case "constant":
		text := m.Name + " = " + m.Value
		if m.Enum != "" {
			text += " (" + m.Enum + ")"
		}
		return text
	}
	args := make([]string, len(m.Arguments))
	for i, a := range m.Arguments {
		args[i] = a.Name + ": " + cmp.Or(a.Enum, a.Type)
		if a.Default != "" {
			args[i] += " = " + a.Default
		}
	}
	text := m.Name + "(" + strings.Join(args, ", ") + ")"
	if strings.Contains(m.Qualifiers, "vararg") {
		text = strings.TrimSuffix(text, ")") + map[bool]string{true: ", ...)", false: "...)"}[len(args) > 0]
	}
	if kind != "signal" && kind != "annotation" {
		text += " -> " + cmp.Or(m.ReturnEnum, m.Return, "void")
	}
	if m.Qualifiers != "" {
		text += " " + m.Qualifiers
	}
	return text
}

func lookUp(classes map[string]*DocClass, name string, rep *APIReport) {
	className, member, dotted := strings.Cut(strings.TrimSuffix(name, "()"), ".")
	class := findClass(classes, className)
	if class != nil && !dotted {
		rep.OK, rep.Class = true, class
		return
	}
	if class != nil {
		var names []string
		for at := class; at != nil; at = classes[at.Inherits] {
			if hits := at.find(member); len(hits) > 0 {
				rep.OK, rep.Members = true, hits
				return
			}
			for _, g := range at.groups() {
				for _, m := range g.items {
					names = append(names, at.Name+"."+m.Name)
				}
			}
		}
		rep.Suggestions = closest(member, names, func(s string) string { return s[strings.Index(s, ".")+1:] })
		return
	}
	var names []string
	for _, key := range sortedKeys(classes) {
		names = append(names, key)
		if !dotted {
			rep.Members = append(rep.Members, classes[key].find(className)...)
		}
	}
	if len(rep.Members) > 0 {
		rep.OK = true
		return
	}
	rep.Suggestions = closest(className, names, func(s string) string { return s })
}

func findClass(classes map[string]*DocClass, name string) *DocClass {
	if class := classes[name]; class != nil {
		return class
	}
	for key, class := range classes {
		if strings.EqualFold(key, name) {
			return class
		}
	}
	return nil
}

func sortedKeys(classes map[string]*DocClass) []string {
	keys := make([]string, 0, len(classes))
	for key := range classes {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

// closest returns up to five names sharing the most letter pairs with wanted.
func closest(wanted string, names []string, key func(string) string) []string {
	pairs := func(s string) map[string]bool {
		s = strings.ToLower(s)
		out := map[string]bool{}
		for i := range len(s) - 1 {
			out[s[i:i+2]] = true
		}
		return out
	}
	want := pairs(wanted)
	type scored struct {
		name  string
		score float64
	}
	var best []scored
	for _, name := range names {
		have := pairs(key(name))
		shared := 0
		for p := range want {
			if have[p] {
				shared++
			}
		}
		if score := 2 * float64(shared) / float64(len(want)+len(have)+1); score > 0.4 {
			best = append(best, scored{name, score})
		}
	}
	slices.SortStableFunc(best, func(a, b scored) int { return cmp.Compare(b.score, a.score) })
	var out []string
	for _, s := range best[:min(len(best), 5)] {
		out = append(out, s.name)
	}
	return out
}

// searchDocs ranks matches in names above matches in descriptions.
func searchDocs(classes map[string]*DocClass, words []string) []DocHit {
	words = strings.Fields(strings.ToLower(strings.Join(words, " ")))
	var named, described []DocHit
	consider := func(hit DocHit, name, text string) {
		inName := true
		name, text = strings.ToLower(name), strings.ToLower(text)
		for _, word := range words {
			if !strings.Contains(name, word) {
				inName = false
				if !strings.Contains(text, word) {
					return
				}
			}
		}
		if inName {
			named = append(named, hit)
		} else {
			described = append(described, hit)
		}
	}
	for _, key := range sortedKeys(classes) {
		class := classes[key]
		brief := plainText(class.Brief)
		consider(DocHit{class.Name, "class", class.Name + " extends " + cmp.Or(class.Inherits, "nothing"), brief, nil}, class.Name, brief)
		for _, g := range class.groups() {
			for i := range g.items {
				hit := class.hit(g.kind, &g.items[i])
				consider(hit, hit.Name, hit.Summary)
			}
		}
	}
	return append(named, described...)
}

var (
	csharpBlock = regexp.MustCompile(`(?s)\[csharp[^\]]*\].*?\[/csharp\]`)
	codeTags    = regexp.MustCompile(`\[/?(?:codeblocks|codeblock|gdscript)[^\]]*\]`)
	inlineCode  = regexp.MustCompile(`\[/?(?:code|kbd)[^\]]*\]`)
	styleTags   = regexp.MustCompile(`\[/?(?:b|i|u|center|url)(?:=[^\]]*)?\]`)
	methodTag   = regexp.MustCompile(`\[method ([^\]]+)\]`)
	refTag      = regexp.MustCompile(`\[(?:member|signal|constant|enum|param|annotation|theme_item|constructor|operator) ([^\]]+)\]`)
	classTag    = regexp.MustCompile(`\[(@?[A-Z]\w*|int|float|bool)\]`)
	blankLines  = regexp.MustCompile(`\n{3,}`)
)

// plainText turns Godot's documentation markup into readable text.
func plainText(s string) string {
	s = csharpBlock.ReplaceAllString(s, "")
	s = codeTags.ReplaceAllString(s, "\n")
	s = inlineCode.ReplaceAllString(s, "`")
	s = styleTags.ReplaceAllString(s, "")
	s = methodTag.ReplaceAllString(s, "`$1()`")
	s = refTag.ReplaceAllString(s, "`$1`")
	s = classTag.ReplaceAllString(s, "$1")
	lines := strings.Split(strings.Trim(s, "\n\t "), "\n")
	indent := -1
	for _, line := range lines[1:] {
		if text := strings.TrimLeft(line, "\t"); text != "" && (indent < 0 || len(line)-len(text) < indent) {
			indent = len(line) - len(text)
		}
	}
	for i, line := range lines {
		for range max(indent, 0) {
			line = strings.TrimPrefix(line, "\t")
		}
		lines[i] = strings.TrimRight(line, " \t")
	}
	return blankLines.ReplaceAllString(strings.Join(lines, "\n"), "\n\n")
}

func printAPI(w io.Writer, rep *APIReport, brief bool) {
	if !rep.OK {
		fmt.Fprintf(w, "not found in Godot %s\n", rep.Godot)
		if len(rep.Suggestions) > 0 {
			fmt.Fprintf(w, "did you mean: %s\n", strings.Join(rep.Suggestions, ", "))
		}
		return
	}
	if c := rep.Class; c != nil {
		fmt.Fprintf(w, "%s extends %s\n%s\n", c.Name, cmp.Or(c.Inherits, "nothing"), plainText(c.Brief))
		if text := plainText(c.Description); text != "" {
			fmt.Fprintf(w, "\n%s\n", text)
		}
		for _, g := range c.groups() {
			if len(g.items) == 0 {
				continue
			}
			fmt.Fprintf(w, "\n%s:\n", map[string]string{"property": "properties", "theme property": "theme properties"}[g.kind]+
				map[bool]string{true: "", false: g.kind + "s"}[strings.HasSuffix(g.kind, "property")])
			for i := range g.items {
				fmt.Fprintf(w, "  %s\n", g.items[i].signature(g.kind))
			}
		}
		if c.Inherits != "" {
			fmt.Fprintf(w, "\ninherited members: gdpilot api %s\n", c.Inherits)
		}
		return
	}
	for i, hit := range rep.Members {
		owner := hit.Name[:strings.LastIndex(hit.Name, ".")+1]
		if hit.Kind == "class" {
			owner = ""
		}
		if brief {
			first, _, _ := strings.Cut(hit.Summary, "\n")
			if runes := []rune(first); len(runes) > 120 {
				first = string(runes[:120]) + "..."
			}
			fmt.Fprintf(w, "%s%s\n    %s\n", owner, hit.Signature, first)
			continue
		}
		if i > 0 {
			fmt.Fprintln(w)
		}
		fmt.Fprintf(w, "%s%s  [%s]\n", owner, hit.Signature, hit.Kind)
		if hit.Summary != "" {
			fmt.Fprintln(w, hit.Summary)
		}
	}
	if rep.More > 0 {
		fmt.Fprintf(w, "... %d more; add words or raise --max\n", rep.More)
	}
}
