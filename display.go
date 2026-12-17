package main

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// display is a virtual screen that Godot can render to, for screenshots.
// Headless Godot has no renderer, and a window on the user's own desktop
// would get in their way, so gdpilot starts a hidden one of its own.
type display struct {
	driver string   // Godot's --display-driver
	env    []string // points Godot at this display and nowhere else
	cmd    *exec.Cmd
	dir    string
}

const noDisplay = "screenshots need a virtual display: install Xvfb (apt install xvfb, " +
	"dnf install xorg-x11-server-Xvfb or pacman -S xorg-server-xvfb) or sway"

// startDisplay starts Xvfb, which CI images usually have, or else sway
// without any real output.
func startDisplay(tmp string) (*display, error) {
	if runtime.GOOS != "linux" && runtime.GOOS != "freebsd" {
		return nil, errors.New("screenshots work on Linux only for now")
	}
	if bin, err := exec.LookPath("Xvfb"); err == nil {
		return startXvfb(bin)
	}
	if bin, err := exec.LookPath("sway"); err == nil {
		return startSway(bin, tmp)
	}
	return nil, errors.New(noDisplay)
}

func startXvfb(bin string) (*display, error) {
	read, write, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer read.Close()
	cmd := exec.Command(bin, "-displayfd", "3", "-screen", "0", "3840x2160x24", "-nolisten", "tcp")
	cmd.ExtraFiles = []*os.File{write}
	if err := cmd.Start(); err != nil {
		write.Close()
		return nil, err
	}
	write.Close()
	number := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(read).ReadString('\n')
		number <- strings.TrimSpace(line)
	}()
	d := &display{driver: "x11", cmd: cmd}
	select {
	case n := <-number:
		if n == "" {
			d.Close()
			return nil, errors.New("Xvfb did not start")
		}
		d.env = []string{"DISPLAY=:" + n, "WAYLAND_DISPLAY=", "XDG_SESSION_TYPE=x11"}
		return d, nil
	case <-time.After(10 * time.Second):
		d.Close()
		return nil, errors.New("Xvfb did not start within 10s")
	}
}

// Windows float at the size the game asks for, on an output big enough for any.
// Godot talks X11 to sway's Xwayland, because its own Wayland support hangs
// now and then before 4.6. %s is where sway writes Xwayland's display.
const swayConfig = `default_border none
default_floating_border none
for_window [all] floating enable
output HEADLESS-1 resolution 3840x2160
xwayland force
exec echo "$DISPLAY" > %s
`

func startSway(bin, tmp string) (*display, error) {
	dir, err := os.MkdirTemp(tmp, "display-")
	if err != nil {
		return nil, err
	}
	config := filepath.Join(dir, "config")
	found := filepath.Join(dir, "display")
	if err := os.WriteFile(config, []byte(fmt.Sprintf(swayConfig, found)), 0o600); err != nil {
		return nil, err
	}
	cmd := exec.Command(bin, "-c", config)
	cmd.Env = append(withoutDisplay(os.Environ()), "XDG_RUNTIME_DIR="+dir,
		"WLR_BACKENDS=headless", "WLR_RENDERER=pixman", "WLR_LIBINPUT_NO_DEVICES=1")
	var log strings.Builder
	cmd.Stdout, cmd.Stderr = &log, &log
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	d := &display{driver: "x11", cmd: cmd, dir: dir}
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if name, _ := os.ReadFile(found); strings.HasPrefix(string(name), ":") {
			d.env = []string{"DISPLAY=" + strings.TrimSpace(string(name)), "WAYLAND_DISPLAY=", "XDG_SESSION_TYPE=x11"}
			return d, nil
		}
		if cmd.ProcessState != nil {
			break
		}
	}
	d.Close()
	return nil, fmt.Errorf("sway did not start: %s", tail(log.String(), 5))
}

func withoutDisplay(env []string) []string {
	var kept []string
	for _, v := range env {
		name, _, _ := strings.Cut(v, "=")
		switch name {
		case "WAYLAND_DISPLAY", "DISPLAY", "SWAYSOCK", "XDG_RUNTIME_DIR":
		default:
			kept = append(kept, v)
		}
	}
	return kept
}

// args replace --headless. The Compatibility renderer works without a GPU.
func (d *display) args() []string {
	return []string{"--display-driver", d.driver, "--rendering-driver", "opengl3",
		"--rendering-method", "gl_compatibility", "--audio-driver", "Dummy", "--windowed", "--disable-vsync"}
}

func (d *display) Close() {
	if d.cmd.Process != nil {
		d.cmd.Process.Kill()
		d.cmd.Wait()
	}
	if d.dir != "" {
		os.RemoveAll(d.dir)
	}
}
