package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// release serves a GitHub repository whose latest release is v0.2.0, and
// returns an updater for an installed v0.1.0. Change files to break it.
func release(t *testing.T, goos string) (*updater, map[string][]byte) {
	t.Helper()
	var tgz, zipped bytes.Buffer
	gz := gzip.NewWriter(&tgz)
	tw := tar.NewWriter(gz)
	zw := zip.NewWriter(&zipped)
	for _, name := range []string{"README.md", "gdpilot"} {
		text := "new " + name
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(text)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		fmt.Fprint(tw, text)
	}
	w, err := zw.Create("gdpilot.exe")
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprint(w, "new gdpilot")
	tw.Close()
	gz.Close()
	zw.Close()
	files := map[string][]byte{
		"gdpilot_0.2.0_linux_amd64.tar.gz": tgz.Bytes(),
		"gdpilot_0.2.0_windows_amd64.zip":  zipped.Bytes(),
	}
	var sums strings.Builder
	for name, data := range files {
		fmt.Fprintf(&sums, "%x  %s\n", sha256.Sum256(data), name)
	}
	files["gdpilot_0.2.0_checksums.txt"] = []byte(sums.String())

	mux := http.NewServeMux()
	mux.Handle("/releases/latest", http.RedirectHandler("/releases/tag/v0.2.0", http.StatusFound))
	mux.HandleFunc("/releases/download/v0.2.0/{name}", func(w http.ResponseWriter, r *http.Request) {
		data, ok := files[r.PathValue("name")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Write(data)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	exe := filepath.Join(t.TempDir(), "gdpilot")
	if err := os.WriteFile(exe, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	return &updater{repo: server.URL, exe: exe, current: "v0.1.0", goos: goos, goarch: "amd64"}, files
}

func installed(t *testing.T, u *updater, want string) {
	t.Helper()
	data, err := os.ReadFile(u.exe)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != want {
		t.Errorf("binary is %q, want %q", data, want)
	}
	if info, err := os.Stat(u.exe); err != nil || info.Mode().Perm()&0o100 == 0 {
		t.Errorf("binary is not executable: %v %v", info.Mode(), err)
	}
}

func TestUpdateInstallsTheLatestRelease(t *testing.T) {
	t.Parallel()
	u, _ := release(t, "linux")
	rep, err := u.update(t.Context(), true)
	if err != nil || !rep.Available || rep.Updated {
		t.Fatalf("--check: %+v, %v", rep, err)
	}
	installed(t, u, "old")
	rep, err = u.update(t.Context(), false)
	if err != nil || !rep.Updated || rep.Latest != "v0.2.0" {
		t.Fatalf("update: %+v, %v", rep, err)
	}
	installed(t, u, "new gdpilot")

	u.current = "v0.2.0"
	if rep, err = u.update(t.Context(), false); err != nil || rep.Available || rep.Updated {
		t.Fatalf("second update: %+v, %v", rep, err)
	}
}

func TestUpdateOnWindowsMovesTheRunningBinary(t *testing.T) {
	t.Parallel()
	u, _ := release(t, "windows")
	for range 2 { // the second one finds the .old file of the first
		if _, err := u.update(t.Context(), false); err != nil {
			t.Fatal(err)
		}
		if data, _ := os.ReadFile(u.exe); string(data) != "new gdpilot" {
			t.Fatalf("binary is %q", data)
		}
	}
}

func TestUpdateFailuresLeaveTheBinaryAlone(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		spoil func(u *updater, files map[string][]byte)
		want  string
	}{
		"checksum": {func(_ *updater, f map[string][]byte) { f["gdpilot_0.2.0_linux_amd64.tar.gz"] = []byte("evil") }, "does not match its checksum"},
		"missing":  {func(_ *updater, f map[string][]byte) { delete(f, "gdpilot_0.2.0_linux_amd64.tar.gz") }, "404"},
		"no sums":  {func(_ *updater, f map[string][]byte) { delete(f, "gdpilot_0.2.0_checksums.txt") }, "404"},
		"platform": {func(u *updater, _ map[string][]byte) { u.goarch = "riscv64" }, "no binary for linux/riscv64"},
		"source":   {func(u *updater, _ map[string][]byte) { u.current = "(devel)" }, "built from source"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			u, files := release(t, "linux")
			tc.spoil(u, files)
			if _, err := u.update(t.Context(), false); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("got %v, want %q", err, tc.want)
			}
			installed(t, u, "old")
		})
	}
}

func TestUpdateWithoutReleases(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.RedirectHandler("/sudo-shk/gdpilot/releases", http.StatusFound))
	defer server.Close()
	u := &updater{repo: server.URL, current: "v0.1.0"}
	if _, err := u.update(t.Context(), false); err == nil || !strings.Contains(err.Error(), "go install") {
		t.Errorf("got %v", err)
	}
}

func TestIsNewer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		release, current string
		want             bool
	}{
		{"v0.2.0", "v0.1.9", true},
		{"v0.10.0", "v0.9.0", true},
		{"v0.2.0", "v0.2.0", false},
		{"v0.2.0", "v0.2.0+dirty", false},
		{"v0.2.0", "v0.3.0", false},
		{"v0.2.0", "v0.2.0-rc1", true},
		{"v0.1.0", "v0.0.0-20261218200527-27a797cdf7fa", true},
		{"v0.1.0", "v0.1.1-0.20261222184321-d70fac048b6f", false},
	} {
		if got, err := isNewer(tc.release, tc.current); err != nil || got != tc.want {
			t.Errorf("isNewer(%s, %s) = %v, %v", tc.release, tc.current, got, err)
		}
	}
}
