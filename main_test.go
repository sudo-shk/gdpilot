package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"testing"
	"time"
)

// Tests run in parallel, so nothing below may change between tests: what a
// test needs of its own goes through flags, files or the Godot wrapper.
func TestMain(m *testing.M) {
	cache, err := os.MkdirTemp("", "gdpilot-test-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	// Import stamps and the docs cache stay out of the user's own cache.
	os.Setenv("XDG_CACHE_HOME", cache)
	// The recorder tests stand in for a person at a desktop. Their windows go to
	// the display in their Godot wrapper; run only checks that one exists.
	isTerminal = func() bool { return true }
	if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
		os.Setenv("DISPLAY", ":gdpilot-test")
	}
	code := m.Run()
	os.RemoveAll(cache)
	os.Exit(code)
}

var fixtureImport struct {
	once sync.Once
	err  error
}

// fixture is the shared test game, imported once, so the tests that only read
// it can run together without importing it at the same time.
func fixture(t *testing.T) string {
	t.Helper()
	const dir = "testdata/platformer"
	if _, err := exec.LookPath("godot"); err != nil {
		t.Skip("godot not installed")
	}
	fixtureImport.once.Do(func() {
		e, err := newEngine("godot", dir, 10*time.Minute)
		if err != nil {
			fixtureImport.err = err
			return
		}
		defer e.Close()
		_, fixtureImport.err = e.Import(context.Background(), "always")
	})
	if fixtureImport.err != nil {
		t.Fatal(fixtureImport.err)
	}
	return dir
}
