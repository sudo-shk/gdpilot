//go:build !unix

package main

import "os/exec"

func killGroup(*exec.Cmd) {}
