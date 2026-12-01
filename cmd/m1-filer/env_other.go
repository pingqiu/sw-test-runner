//go:build !linux

package main

import (
	"errors"
	"os"
)

func allocated(info os.FileInfo) int64 { return info.Size() }

func dropCache(string) (int64, error) { return 0, errors.New("evict needs Linux") }

func fileResidency(string) (int64, int64, error) {
	return 0, 0, errors.New("residency needs Linux (mincore)")
}
