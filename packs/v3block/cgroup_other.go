//go:build !linux

package v3block

import (
	"errors"
	"runtime"
)

// otherCgroups refuses everything: guest commands run only in cgroup v2
// leaves, which only Linux has (cgroup.go). Unit tests inject a host.
type otherCgroups struct{}

func newCgroupHost() cgroupOS { return otherCgroups{} }

var errNoCgroups = errors.New("cgroup v2 leaves need Linux, not " + runtime.GOOS)

func (otherCgroups) Root() string                                        { return "/sys/fs/cgroup" }
func (otherCgroups) IsCgroup2(string) error                              { return errNoCgroups }
func (otherCgroups) SelfCgroup() (string, error)                         { return "", errNoCgroups }
func (otherCgroups) Mkdir(string) error                                  { return errNoCgroups }
func (otherCgroups) Rmdir(string) error                                  { return errNoCgroups }
func (otherCgroups) OpenDir(string) (cgroupDir, error)                   { return nil, errNoCgroups }
func (otherCgroups) StatID(string) (uint64, error)                       { return 0, errNoCgroups }
func (otherCgroups) Procs(string) ([]int, error)                         { return nil, errNoCgroups }
func (otherCgroups) Children(string) ([]string, error)                   { return nil, errNoCgroups }
func (otherCgroups) CgroupOf(int) (string, error)                        { return "", errNoCgroups }
func (otherCgroups) Describe(int) string                                 { return "" }
func (otherCgroups) Holders(string) ([]int, error)                       { return nil, errNoCgroups }
func (otherCgroups) WriteFile(string, []byte) error                      { return errNoCgroups }
func (otherCgroups) ReadFile(string) ([]byte, error)                     { return nil, errNoCgroups }
func (otherCgroups) Receipts(string) ([]string, error)                   { return nil, errNoCgroups }
func (otherCgroups) Adopt(func() (cgroupDir, func() error, error)) error { return errNoCgroups }
func (otherCgroups) IsRoot() bool                                        { return false }
func (otherCgroups) Pid() int                                            { return 0 }
func (otherCgroups) Start(cgroupDir, []string, string) (cgroupProc, error) {
	return nil, errNoCgroups
}
