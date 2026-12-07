//go:build unix

package v3block

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// liveGroupMembers lists the live processes of process group pgid, read from
// /proc/<pid>/stat (state, ppid, pgrp after the command name). A zombie
// (Z) or dead (X) process is not live.
func liveGroupMembers(pgid int) []int {
	stats, _ := filepath.Glob("/proc/[0-9]*/stat")
	var live []int
	for _, p := range stats {
		raw, err := os.ReadFile(p)
		if err != nil {
			continue // gone between the listing and the read
		}
		s := string(raw)
		i := strings.LastIndexByte(s, ')')
		if i < 0 {
			continue
		}
		f := strings.Fields(s[i+1:])
		if len(f) < 3 || f[0] == "Z" || f[0] == "X" {
			continue
		}
		if g, err := strconv.Atoi(f[2]); err == nil && g == pgid {
			if pid, err := strconv.Atoi(filepath.Base(filepath.Dir(p))); err == nil {
				live = append(live, pid)
			}
		}
	}
	return live
}
