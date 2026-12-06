//go:build !linux

package v3block

func newCgroupHost() cgroupOS { return nil }
