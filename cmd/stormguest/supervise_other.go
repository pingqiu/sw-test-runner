//go:build !linux

package main

import (
	"fmt"
	"os"
)

// supervise: the guest runs on Linux only (process groups, device numbers).
func supervise(args []string) int {
	fmt.Fprintln(os.Stderr, "stormguest run: Linux only")
	return exitRefused
}
