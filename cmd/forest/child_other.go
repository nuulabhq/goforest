//go:build !unix

package main

import "os/exec"

// Use exec.CommandContext's process cancellation on other platforms.
func cancelChildGroup(*exec.Cmd) {}
