//go:build !unix

package v3block

import "os/exec"

// The serving-wait tests run only with a POSIX bash (they skip elsewhere).
func ownGroup(*exec.Cmd)        {}
func killGroup(*exec.Cmd) error { return nil }
func processAlive(int) bool     { return false }
func procAvailable() bool       { return false }
func killPgid(int)              {}
