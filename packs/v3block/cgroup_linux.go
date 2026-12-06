//go:build linux

package v3block

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"
)

// linuxCgroups is the kernel's cgroup v2 at /sys/fs/cgroup (cgroup.go).
type linuxCgroups struct{}

func newCgroupHost() cgroupOS { return linuxCgroups{} }

func (linuxCgroups) Root() string { return "/sys/fs/cgroup" }

func (linuxCgroups) IsCgroup2(root string) error {
	var st unix.Statfs_t
	if err := unix.Statfs(root, &st); err != nil {
		return fmt.Errorf("statfs %s: %w", root, err)
	}
	if uint64(st.Type) != uint64(unix.CGROUP2_SUPER_MAGIC) {
		return fmt.Errorf("statfs %s: magic %#x is not cgroup2 (%#x)", root, st.Type, unix.CGROUP2_SUPER_MAGIC)
	}
	return nil
}

// procCgroup reads /proc/<who>/cgroup: the 0:: line's path under the root.
func (h linuxCgroups) procCgroup(who string) (string, error) {
	b, err := os.ReadFile("/proc/" + who + "/cgroup")
	if err != nil {
		return "", err
	}
	for _, l := range strings.Split(string(b), "\n") {
		if p, ok := strings.CutPrefix(l, "0::"); ok {
			if !strings.HasPrefix(p, "/") {
				return "", fmt.Errorf("/proc/%s/cgroup: the 0:: line %q is not a path", who, l)
			}
			return strings.TrimSuffix(h.Root()+p, "/"), nil
		}
	}
	return "", fmt.Errorf("/proc/%s/cgroup: no 0:: line (not a cgroup v2 unified hierarchy)", who)
}

func (h linuxCgroups) SelfCgroup() (string, error) { return h.procCgroup("self") }

func (h linuxCgroups) CgroupOf(pid int) (string, error) { return h.procCgroup(strconv.Itoa(pid)) }

func (linuxCgroups) Mkdir(p string) error { return os.Mkdir(p, 0o755) }

func (linuxCgroups) Rmdir(p string) error {
	if err := syscall.Rmdir(p); err != nil {
		return &fs.PathError{Op: "rmdir", Path: p, Err: err}
	}
	return nil
}

func (linuxCgroups) OpenDir(p string) (cgroupDir, error) {
	fd, err := unix.Open(p, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: p, Err: err}
	}
	return &linuxDir{fd: fd, path: p}, nil
}

func (linuxCgroups) StatID(p string) (uint64, error) {
	var st unix.Stat_t
	if err := unix.Stat(p, &st); err != nil {
		return 0, &fs.PathError{Op: "stat", Path: p, Err: err}
	}
	return st.Ino, nil
}

// Start starts argv born in dir: clone3 with CLONE_INTO_CGROUP through
// the held fd (no wrapper, no window between start and placement). Its
// input is /dev/null, its output and error the file out (never the
// runner's pipes). Nothing kills it but its leaf's cgroup.kill.
func (linuxCgroups) Start(dir cgroupDir, argv []string, out string) (cgroupProc, error) {
	d, ok := dir.(*linuxDir)
	if !ok || len(argv) == 0 {
		return nil, errors.New("start: not a held cgroup directory, or no command")
	}
	if out == "" {
		out = os.DevNull
	}
	f, err := os.OpenFile(out, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	c := exec.Command(argv[0], argv[1:]...)
	c.Stdout, c.Stderr = f, f
	c.SysProcAttr = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: d.fd}
	if err := c.Start(); err != nil {
		return nil, err
	}
	return linuxProc{c}, nil
}

func (linuxCgroups) Procs(p string) ([]int, error) {
	b, err := os.ReadFile(p + "/cgroup.procs")
	if err != nil {
		return nil, err
	}
	var out []int
	for _, w := range strings.Fields(string(b)) {
		n, err := strconv.Atoi(w)
		if err != nil {
			return nil, fmt.Errorf("%s/cgroup.procs: %q is not a pid", p, w)
		}
		out = append(out, n)
	}
	return out, nil
}

func (linuxCgroups) Children(p string) ([]string, error) {
	ents, err := os.ReadDir(p)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range ents {
		if e.IsDir() {
			out = append(out, p+"/"+e.Name())
		}
	}
	return out, nil
}

func (linuxCgroups) Describe(pid int) string {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
	if err != nil {
		return ""
	}
	s := strings.TrimSpace(strings.ReplaceAll(string(b), "\x00", " "))
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

// cgGone says err is a process (or one of its files) gone meanwhile.
func cgGone(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, unix.ESRCH)
}

// Holders reads every process's working directory, root, executable, open
// files and mappings, as fuser -m does, against the device mounted at
// mount. A process gone meanwhile is skipped; any other unreadable process
// (one of another user, for a runner that is not root) fails the census.
func (linuxCgroups) Holders(mount string) ([]int, error) {
	var mst, pst unix.Stat_t
	if err := unix.Stat(mount, &mst); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil // nothing there: nothing mounted
		}
		return nil, fmt.Errorf("stat %s: %w", mount, err)
	}
	if mount != "/" {
		if err := unix.Stat(path.Dir(mount), &pst); err != nil {
			return nil, fmt.Errorf("stat %s: %w", path.Dir(mount), err)
		}
		if pst.Dev == mst.Dev {
			return nil, nil // not a mount point: nothing of its own to hold
		}
	}
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	var out []int
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		holds, err := procHolds(pid, mst.Dev)
		if err != nil {
			if cgGone(err) {
				continue
			}
			return nil, fmt.Errorf("pid %d: %w", pid, err)
		}
		if holds {
			out = append(out, pid)
		}
	}
	return out, nil
}

func procHolds(pid int, dev uint64) (bool, error) {
	base := "/proc/" + strconv.Itoa(pid)
	for _, l := range []string{"cwd", "root", "exe"} {
		var st unix.Stat_t
		if err := unix.Stat(base+"/"+l, &st); err != nil {
			if cgGone(err) {
				continue // a kernel thread has no executable; a zombie no working directory
			}
			return false, err
		}
		if st.Dev == dev {
			return true, nil
		}
	}
	fds, err := os.ReadDir(base + "/fd")
	if err != nil {
		return false, err
	}
	for _, f := range fds {
		var st unix.Stat_t
		if err := unix.Stat(base+"/fd/"+f.Name(), &st); err != nil {
			if cgGone(err) {
				continue
			}
			return false, err
		}
		if st.Dev == dev {
			return true, nil
		}
	}
	maps, err := os.ReadFile(base + "/maps")
	if err != nil {
		return false, err
	}
	want := fmt.Sprintf("%02x:%02x", unix.Major(dev), unix.Minor(dev))
	for _, l := range strings.Split(string(maps), "\n") {
		if f := strings.Fields(l); len(f) >= 6 && f[3] == want {
			return true, nil
		}
	}
	return false, nil
}

func (linuxCgroups) WriteFile(p string, data []byte) error {
	if err := os.MkdirAll(path.Dir(p), 0o755); err != nil {
		return err
	}
	return os.WriteFile(p, data, 0o644)
}

func (linuxCgroups) ReadFile(p string) ([]byte, error) { return os.ReadFile(p) }

func (linuxCgroups) Receipts(dir string) ([]string, error) {
	ents, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".leaf") {
			out = append(out, dir+"/"+e.Name())
		}
	}
	return out, nil
}

func (linuxCgroups) IsRoot() bool { return os.Geteuid() == 0 }

func (linuxCgroups) Pid() int { return os.Getpid() }

// linuxDir is a held cgroup directory: its files opened through its fd.
type linuxDir struct {
	mu   sync.Mutex
	fd   int
	path string
}

func (d *linuxDir) ID() (uint64, error) {
	var st unix.Stat_t
	if err := unix.Fstat(d.fd, &st); err != nil {
		return 0, &fs.PathError{Op: "fstat", Path: d.path, Err: err}
	}
	return st.Ino, nil
}

func (d *linuxDir) WriteAt(name, data string) error {
	fd, err := unix.Openat(d.fd, name, unix.O_WRONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return &fs.PathError{Op: "openat", Path: d.path + "/" + name, Err: err}
	}
	defer unix.Close(fd)
	if _, err := unix.Write(fd, []byte(data)); err != nil {
		return &fs.PathError{Op: "write", Path: d.path + "/" + name, Err: err}
	}
	return nil
}

func (d *linuxDir) ReadAt(name string) (string, error) {
	fd, err := unix.Openat(d.fd, name, unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return "", &fs.PathError{Op: "openat", Path: d.path + "/" + name, Err: err}
	}
	defer unix.Close(fd)
	b := make([]byte, 4096)
	n, err := unix.Read(fd, b)
	if err != nil {
		return "", &fs.PathError{Op: "read", Path: d.path + "/" + name, Err: err}
	}
	return string(b[:n]), nil
}

func (d *linuxDir) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.fd < 0 {
		return nil
	}
	err := unix.Close(d.fd)
	d.fd = -1
	return err
}

// linuxProc is a process born in a leaf: its wait (exit status, or the
// signal that ended it as an error: no exit status).
type linuxProc struct{ c *exec.Cmd }

func (p linuxProc) Pid() int { return p.c.Process.Pid }

func (p linuxProc) Wait() (int, error) {
	err := p.c.Wait()
	if err == nil {
		return 0, nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return -1, fmt.Errorf("no exit status: %v", ee.ProcessState)
		}
		return ee.ExitCode(), nil
	}
	return -1, err
}
