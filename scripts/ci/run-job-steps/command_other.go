//go:build !unix

package main

import "os/exec"

// The replay runs on Ubuntu; elsewhere a timeout stops only the step's shell.
func stopWithChildren(*exec.Cmd) {}
