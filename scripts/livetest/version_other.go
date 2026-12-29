//go:build !unix

package main

import "os/exec"

func isolateVersionCommand(_ *exec.Cmd) {}
