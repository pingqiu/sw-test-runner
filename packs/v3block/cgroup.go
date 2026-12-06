package v3block

import (
	"context"
	"errors"
	"time"
)

// Review round 3, red controls: the API of the cgroup v2 leaf mechanism,
// stubbed as a deliberately wrong mechanism (nothing is created, checked
// or ended). The green commit implements it.

type cgroupOS interface {
	Root() string
	IsCgroup2(root string) error
	SelfCgroup() (string, error)
	Mkdir(path string) error
	Rmdir(path string) error
	OpenDir(path string) (cgroupDir, error)
	StatID(path string) (uint64, error)
	Start(dir cgroupDir, argv []string, out string) (cgroupProc, error)
	Procs(path string) ([]int, error)
	Children(path string) ([]string, error)
	CgroupOf(pid int) (string, error)
	Describe(pid int) string
	Holders(mount string) ([]int, error)
	WriteFile(path string, data []byte) error
	ReadFile(path string) ([]byte, error)
	IsRoot() bool
	Pid() int
}

type cgroupDir interface {
	ID() (uint64, error)
	WriteAt(name, data string) error
	ReadAt(name string) (string, error)
	Close() error
}

type cgroupProc interface {
	Pid() int
	Wait() (int, error)
}

var cgroupHost cgroupOS = newCgroupHost()

var cgroupBeforeKill func(leaf string)

const cgroupKillBoundSeconds = 10

var cgroupKillBound = cgroupKillBoundSeconds * time.Second

type cgroupReceipt struct {
	Leaf string `json:"leaf"`
	ID   uint64 `json:"id"`
}

type cgroupEnd struct {
	Leaf    string `json:"leaf"`
	ID      uint64 `json:"id"`
	Receipt string `json:"receipt"`
	State   string `json:"state"`
}

type cgroupLeaf struct {
	h       cgroupOS
	path    string
	receipt string
	id      uint64
	dir     cgroupDir
}

func cgroupNewLeaf(h cgroupOS, d, name, receipt string) (*cgroupLeaf, error) {
	return &cgroupLeaf{h: h, path: d + "/" + name, receipt: receipt}, nil
}

func (l *cgroupLeaf) teardown(bound time.Duration) (cgroupEnd, error) {
	return cgroupEnd{Leaf: l.path, State: "settled"}, nil
}

func cgroupSettleReceipt(h cgroupOS, receipt string, bound time.Duration) (cgroupEnd, error) {
	return cgroupEnd{Receipt: receipt, State: "none"}, nil
}

func cgroupEscapes(h cgroupOS, d string, mounts []string) error { return nil }

func cgroupPrecheck(h cgroupOS) (string, error) {
	return "", errors.New("the cgroup v2 leaf mechanism is not implemented")
}

func cgroupStart(h cgroupOS, bound time.Duration) (string, error) { return "", nil }

type cgroupRun struct {
	Code int
	Err  error
	End  cgroupEnd
	Stop error
}

func cgroupRunGuest(ctx context.Context, h cgroupOS, d, name, receipt string, argv []string, out string, bound time.Duration, mounts []string) cgroupRun {
	return cgroupRun{}
}
