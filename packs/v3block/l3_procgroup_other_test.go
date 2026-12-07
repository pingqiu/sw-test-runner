//go:build !unix

package v3block

import "os/exec"

// The serving-wait test runs only with a POSIX bash (it skips elsewhere).
func ownGroup(*exec.Cmd)        {}
func killGroup(*exec.Cmd) error { return nil }
func processAlive(int) bool     { return false }
