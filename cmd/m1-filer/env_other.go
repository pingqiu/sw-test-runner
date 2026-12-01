//go:build !linux

package main

import (
	"errors"
	"os"
)

func allocated(info os.FileInfo) int64 { return info.Size() }

func dropCache(string) (int64, error) { return 0, errors.New("evict needs Linux") }
