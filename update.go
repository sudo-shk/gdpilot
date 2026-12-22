package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"time"
)

const (
	repoURL     = "https://github.com/sudo-shk/gdpilot"
	maxDownload = 200 << 20
)

// updater replaces one gdpilot binary with the latest release.
type updater struct {
	repo    string // the GitHub page of the repository
	exe     string // the binary to replace
	current string // its version
	goos    string
	goarch  string
}

// UpdateReport is what update prints with --json.
type UpdateReport struct {
	OK        bool   `json:"ok"`
	Current   string `json:"current"`
	Latest    string `json:"latest"`
	Available bool   `json:"available"` // Latest is newer than Current
	Updated   bool   `json:"updated"`
	Path      string `json:"path"`
}

func buildVersion() string {
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		return info.Main.Version
	}
	return "(unknown)"
}

func runUpdate(ctx context.Context, c *common, args []string) (bool, error) {
	checkOnly := c.fs.Bool("check", false, "only say whether a newer version exists")
	rest, err := c.parse(args)
	if err != nil {
		return false, err
	}
	if len(rest) > 0 {
		return false, errors.New("update takes no arguments; it always installs the latest release")
	}
	exe, err := os.Executable()
	if err == nil {
		exe, err = filepath.EvalSymlinks(exe)
	}
	if err != nil {
		return false, fmt.Errorf("cannot find the gdpilot binary to replace: %w", err)
	}
	u := &updater{repo: repoURL, exe: exe, current: buildVersion(), goos: runtime.GOOS, goarch: runtime.GOARCH}
	rep, err := u.update(ctx, *checkOnly)
	if err != nil {
		return false, err
	}
	if *c.asJSON {
		return true, c.writeJSON(rep)
	}
	switch {
	case rep.Updated:
		fmt.Fprintf(c.stdout, "updated %s from %s to %s\n", rep.Path, rep.Current, rep.Latest)
		fmt.Fprintln(c.stdout, `run "gdpilot skill --install --force" in projects that have the skill, to update it too`)
	case rep.Available:
		fmt.Fprintf(c.stdout, "%s is available, you have %s; run \"gdpilot update\" to install it\n", rep.Latest, rep.Current)
	default:
		fmt.Fprintf(c.stdout, "already up to date: %s (latest release: %s)\n", rep.Current, rep.Latest)
	}
	return true, nil
}

func (u *updater) update(ctx context.Context, checkOnly bool) (*UpdateReport, error) {
	latest, err := u.latest(ctx)
	if err != nil {
		return nil, err
	}
	newer, err := isNewer(latest, u.current)
	if err != nil {
		return nil, err
	}
	rep := &UpdateReport{OK: true, Current: u.current, Latest: latest, Available: newer, Path: u.exe}
	if !newer || checkOnly {
		return rep, nil
	}
	binary, err := u.download(ctx, latest)
	if err != nil {
		return nil, err
	}
	if err := u.replace(binary); err != nil {
		if errors.Is(err, fs.ErrPermission) {
			return nil, fmt.Errorf("no permission to replace %s, nothing was changed; run update as a user who can write there: %w", u.exe, err)
		}
		return nil, fmt.Errorf("could not replace %s: %w", u.exe, err)
	}
	rep.Updated = true
	return rep, nil
}

// latest reads the newest release's tag from where GitHub redirects
// /releases/latest, which has no rate limit, unlike the API.
func (u *updater) latest(ctx context.Context) (string, error) {
	client := &http.Client{
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.repo+"/releases/latest", nil)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("cannot look up the latest release; check your connection: %w", err)
	}
	resp.Body.Close()
	location, err := resp.Location()
	if err != nil {
		return "", fmt.Errorf("cannot look up the latest release: %s answered %s; try again later", req.URL, resp.Status)
	}
	dir, tag := path.Split(location.Path)
	if strings.HasSuffix(dir, "/releases/tag/") {
		return tag, nil
	}
	if tag == "releases" {
		return "", fmt.Errorf("gdpilot has no releases yet; to install the newest commit, run: go install %s@latest",
			strings.TrimPrefix(repoURL, "https://"))
	}
	return "", fmt.Errorf("cannot look up the latest release: unexpected redirect to %s; download it from %s/releases", location, u.repo)
}

// download returns the binary for this system from a release, after comparing
// its archive with the release's checksums.
func (u *updater) download(ctx context.Context, tag string) ([]byte, error) {
	// These names are GoReleaser's defaults, which .goreleaser.yaml keeps.
	prefix := "gdpilot_" + strings.TrimPrefix(tag, "v") + "_"
	archive, name := prefix+u.goos+"_"+u.goarch+".tar.gz", "gdpilot"
	if u.goos == "windows" {
		archive, name = prefix+u.goos+"_"+u.goarch+".zip", "gdpilot.exe"
	}
	base := u.repo + "/releases/download/" + tag + "/"
	sums, err := fetch(ctx, base+prefix+"checksums.txt")
	if err != nil {
		return nil, err
	}
	want := ""
	for line := range strings.Lines(string(sums)) {
		if f := strings.Fields(line); len(f) == 2 && f[1] == archive {
			want = f[0]
		}
	}
	if want == "" {
		return nil, fmt.Errorf("release %s has no binary for %s/%s; build it with: go install %s@%s",
			tag, u.goos, u.goarch, strings.TrimPrefix(repoURL, "https://"), tag)
	}
	data, err := fetch(ctx, base+archive)
	if err != nil {
		return nil, err
	}
	if sum := sha256.Sum256(data); !strings.EqualFold(hex.EncodeToString(sum[:]), want) {
		return nil, fmt.Errorf("%s does not match its checksum, so it was not installed; try again", archive)
	}
	binary, err := extract(data, name, u.goos == "windows")
	if err != nil {
		return nil, fmt.Errorf("cannot read %s from %s: %w", name, archive, err)
	}
	return binary, nil
}

func fetch(ctx context.Context, url string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download failed; check your connection: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download failed: %s answered %s; a new release may still be uploading, so try again in a few minutes", url, resp.Status)
	}
	return readLimited(resp.Body)
}

func readLimited(r io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxDownload+1))
	if err == nil && len(data) > maxDownload {
		err = errors.New("file is too large")
	}
	return data, err
}

func extract(data []byte, name string, zipped bool) ([]byte, error) {
	if zipped {
		z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			return nil, err
		}
		f, err := z.Open(name)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		return readLimited(f)
	}
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	for tr := tar.NewReader(gz); ; {
		h, err := tr.Next()
		if err == io.EOF {
			return nil, fs.ErrNotExist
		}
		if err != nil {
			return nil, err
		}
		if h.Name == name && h.Typeflag == tar.TypeReg {
			return readLimited(tr)
		}
	}
}

func (u *updater) replace(binary []byte) error {
	if u.goos != "windows" {
		return replaceFile(u.exe, binary)
	}
	// Windows cannot overwrite or delete a running program, but can rename it.
	// The old copy stays until the next update.
	old := u.exe + ".old"
	if err := os.Remove(old); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.Rename(u.exe, old); err != nil {
		return err
	}
	if err := replaceFile(u.exe, binary); err != nil {
		return errors.Join(err, os.Rename(old, u.exe))
	}
	return nil
}

var versionPattern = regexp.MustCompile(`^v(\d+)\.(\d+)\.(\d+)(-[^+]+)?(\+.*)?$`)

// isNewer reports whether a release is newer than the running version, which
// can also be one that Go made up for a commit, such as v0.1.1-0.2026...
func isNewer(release, current string) (bool, error) {
	r := versionPattern.FindStringSubmatch(release)
	if r == nil || r[4] != "" {
		return false, fmt.Errorf("the latest release has an unexpected version, %q; see %s/releases", release, repoURL)
	}
	c := versionPattern.FindStringSubmatch(current)
	if c == nil {
		return false, fmt.Errorf("this gdpilot was built from source without a version, so it cannot tell if %s is newer; "+
			"rebuild it, or run: go install %s@latest", release, strings.TrimPrefix(repoURL, "https://"))
	}
	for i := 1; i <= 3; i++ {
		a, errA := strconv.Atoi(r[i])
		b, errB := strconv.Atoi(c[i])
		if err := errors.Join(errA, errB); err != nil {
			return false, err
		}
		if a != b {
			return a > b, nil
		}
	}
	return c[4] != "", nil // v1.2.0 is newer than v1.2.0-rc1
}
