package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// envSources are where the environment record reads from. An absent
// source leaves its fields out (the table reads "not reported"); nothing is
// guessed.
type envSources struct {
	weed         string
	filerPID     int
	filerMetrics string
	storeDir     string
	volumePID    int
	volumeHTTP   string
	proc         string // default /proc
}

// envRec is the environment around a phase. Pointer fields are absent when
// their source is.
type envRec struct {
	K     string `json:"k"`
	Inv   int64  `json:"inv"`
	Phase string `json:"phase"`
	Point string `json:"point"`
	When  string `json:"when"` // before | after
	T     int64  `json:"t_ns"`

	WeedVersion string          `json:"weed_version,omitempty"`
	StoreType   string          `json:"filer_store,omitempty"` // the store label of the filer's own counters
	StoreFrom   string          `json:"filer_store_from,omitempty"`
	FilerToml   map[string]bool `json:"filer_toml,omitempty"` // each path weed reads filer.toml from -> present
	FilerTomlNo *bool           `json:"filer_toml_absent,omitempty"`

	FilerRSSKB  *int64 `json:"filer_rss_kb,omitempty"`
	FilerHWMKB  *int64 `json:"filer_hwm_kb,omitempty"`
	FilerCPUTck *int64 `json:"filer_cpu_ticks,omitempty"` // utime + stime, in USER_HZ
	FilerStart  string `json:"filer_start,omitempty"`     // /proc/<pid>/stat start time: which process
	Cgroup      string `json:"filer_cgroup,omitempty"`
	MemMax      string `json:"filer_memory_max,omitempty"`
	MemCurrent  *int64 `json:"filer_memory_current,omitempty"`

	StoreBytes *int64 `json:"store_bytes,omitempty"` // allocated (st_blocks x 512 on Linux)
	StoreFiles *int64 `json:"store_files,omitempty"`

	VolumeRSSKB   *int64 `json:"volume_rss_kb,omitempty"`
	VolumeNeedles *int64 `json:"volume_needles,omitempty"` // recorded only
	VolumeDeleted *int64 `json:"volume_deleted,omitempty"`
	VolumeCount   *int64 `json:"volume_volumes,omitempty"`
	VolumeBytes   *int64 `json:"volume_bytes,omitempty"`
}

func i64(v int64) *int64 { return &v }

func readEnv(ctx context.Context, s envSources, inv int64, phase, point, when string) envRec {
	if s.proc == "" {
		s.proc = "/proc"
	}
	r := envRec{K: "env", Inv: inv, Phase: phase, Point: point, When: when, T: time.Now().UnixNano()}
	if s.weed != "" && when == "before" {
		c, cancel := context.WithTimeout(ctx, 10*time.Second)
		out, err := exec.CommandContext(c, s.weed, "version").Output()
		cancel()
		if err == nil {
			r.WeedVersion = strings.TrimSpace(string(out))
		}
	}
	if s.filerMetrics != "" {
		if st := storeLabel(ctx, "http://"+s.filerMetrics+"/metrics"); st != "" {
			r.StoreType, r.StoreFrom = st, "metrics store label"
		}
	}
	if s.filerPID > 0 {
		pid := strconv.Itoa(s.filerPID)
		base := filepath.Join(s.proc, pid)
		r.FilerRSSKB, r.FilerHWMKB = statusKB(base, "VmRSS"), statusKB(base, "VmHWM")
		r.FilerCPUTck, r.FilerStart = cpuTicks(base)
		r.FilerToml = filerToml(base)
		if r.FilerToml != nil {
			absent := true
			for _, p := range r.FilerToml {
				absent = absent && !p
			}
			r.FilerTomlNo = &absent
		}
		r.Cgroup, r.MemMax, r.MemCurrent = cgroupMem(base)
	}
	if s.storeDir != "" {
		r.StoreBytes, r.StoreFiles = diskUse(s.storeDir)
	}
	if s.volumePID > 0 {
		r.VolumeRSSKB = statusKB(filepath.Join(s.proc, strconv.Itoa(s.volumePID)), "VmRSS")
	}
	if s.volumeHTTP != "" {
		r.VolumeNeedles, r.VolumeDeleted, r.VolumeCount, r.VolumeBytes = volumeStatus(ctx, "http://"+s.volumeHTTP+"/status")
	}
	return r
}

var storeRE = regexp.MustCompile(`store="([^"]+)"`)

// storeLabel reads the filer's own counters and returns the store label they
// carry (SeaweedFS_filerStore_request_total{store=...}); "" if none.
func storeLabel(ctx context.Context, url string) string {
	b := httpGet(ctx, url)
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		l := sc.Text()
		if strings.HasPrefix(l, "SeaweedFS_filerStore_") {
			if m := storeRE.FindStringSubmatch(l); m != nil {
				return m[1]
			}
		}
	}
	return ""
}

func httpGet(ctx context.Context, url string) []byte {
	c, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(c, http.MethodGet, url, nil)
	if err != nil {
		return nil
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	return b
}

func statusKB(base, field string) *int64 {
	b, err := os.ReadFile(filepath.Join(base, "status"))
	if err != nil {
		return nil
	}
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, field+":"); ok {
			f := strings.Fields(v)
			if len(f) == 2 && f[1] == "kB" {
				if n, err := strconv.ParseInt(f[0], 10, 64); err == nil {
					return &n
				}
			}
		}
	}
	return nil
}

// cpuTicks reads utime + stime (fields 14, 15) and the start time (22) of
// /proc/<pid>/stat; the command name may hold spaces, so fields count after
// the last ')'.
func cpuTicks(base string) (*int64, string) {
	b, err := os.ReadFile(filepath.Join(base, "stat"))
	if err != nil {
		return nil, ""
	}
	s := string(b)
	i := strings.LastIndex(s, ")")
	if i < 0 {
		return nil, ""
	}
	f := strings.Fields(s[i+1:]) // f[0] is field 3
	if len(f) < 20 {
		return nil, ""
	}
	u, err1 := strconv.ParseInt(f[11], 10, 64)
	st, err2 := strconv.ParseInt(f[12], 10, 64)
	if err1 != nil || err2 != nil {
		return nil, f[19]
	}
	return i64(u + st), f[19]
}

// filerToml checks every place weed reads filer.toml from: the process's
// working directory, $HOME/.seaweedfs (its own HOME), /usr/local/etc/seaweedfs
// and /etc/seaweedfs (weed util/config.go's search path).
func filerToml(base string) map[string]bool {
	cwd, err := os.Readlink(filepath.Join(base, "cwd"))
	if err != nil {
		return nil
	}
	paths := []string{filepath.Join(cwd, "filer.toml"), "/usr/local/etc/seaweedfs/filer.toml", "/etc/seaweedfs/filer.toml"}
	if env, err := os.ReadFile(filepath.Join(base, "environ")); err == nil {
		for _, kv := range strings.Split(string(env), "\x00") {
			if h, ok := strings.CutPrefix(kv, "HOME="); ok && h != "" {
				paths = append(paths, filepath.Join(h, ".seaweedfs", "filer.toml"))
			}
		}
	}
	out := map[string]bool{}
	for _, p := range paths {
		_, err := os.Stat(p)
		out[filepath.ToSlash(p)] = err == nil
	}
	return out
}

// cgroupMem reads the process's cgroup v2 path and that cgroup's
// memory.max and memory.current.
func cgroupMem(base string) (string, string, *int64) {
	b, err := os.ReadFile(filepath.Join(base, "cgroup"))
	if err != nil {
		return "", "", nil
	}
	var cg string
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if p, ok := strings.CutPrefix(l, "0::"); ok {
			cg = p
		}
	}
	if cg == "" {
		return "", "", nil
	}
	dir := filepath.Join("/sys/fs/cgroup", cg)
	var max string
	if m, err := os.ReadFile(filepath.Join(dir, "memory.max")); err == nil {
		max = strings.TrimSpace(string(m))
	}
	var cur *int64
	if c, err := os.ReadFile(filepath.Join(dir, "memory.current")); err == nil {
		if n, err := strconv.ParseInt(strings.TrimSpace(string(c)), 10, 64); err == nil {
			cur = &n
		}
	}
	return cg, max, cur
}

// diskUse sums the store directory's allocated bytes and counts its files.
func diskUse(dir string) (*int64, *int64) {
	var bytes, files int64
	err := filepath.WalkDir(dir, func(p string, de os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if de.Type().IsRegular() {
			info, err := de.Info()
			if err != nil {
				return err
			}
			bytes += allocated(info)
			files++
		}
		return nil
	})
	if err != nil {
		return nil, nil
	}
	return &bytes, &files
}

// volumeStatus reads the volume server's /status: its volumes' file
// (needle) and delete counts and sizes. Recorded only, never a limit.
func volumeStatus(ctx context.Context, url string) (needles, deleted, volumes, size *int64) {
	b := httpGet(ctx, url)
	if b == nil {
		return
	}
	var st struct {
		Volumes []struct {
			FileCount   int64
			DeleteCount int64
			Size        int64
		}
	}
	if json.Unmarshal(b, &st) != nil || st.Volumes == nil {
		return
	}
	var n, d, s int64
	for _, v := range st.Volumes {
		n, d, s = n+v.FileCount, d+v.DeleteCount, s+v.Size
	}
	return &n, &d, i64(int64(len(st.Volumes))), &s
}

type evictRec struct {
	K      string `json:"k"`
	Inv    int64  `json:"inv"`
	Dir    string `json:"dir"`
	Files  int64  `json:"files"`
	Bytes  int64  `json:"bytes"`
	Failed int64  `json:"failed"`
	Err    string `json:"err,omitempty"`
	Dur    int64  `json:"dur_ns"`
}

// evict drops the store's files from the page cache (fdatasync, then
// POSIX_FADV_DONTNEED on each): the filer is stopped first, so its next
// start reads the store cold. Nothing is written or removed; other files
// of the host keep their cache.
func evict(dir string, h *history) error {
	residency(h, dir, "cold-evict", "before-evict", false)
	defer residency(h, dir, "cold-evict", "after-evict", false)
	t0 := time.Now()
	r := evictRec{K: "evict", Inv: h.inv, Dir: dir}
	if dir == "" {
		r.Err = "no --filer-store-dir"
	} else {
		err := filepath.WalkDir(dir, func(p string, de os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !de.Type().IsRegular() {
				return nil
			}
			n, err := dropCache(p)
			if err != nil {
				r.Failed++
				return nil
			}
			r.Files, r.Bytes = r.Files+1, r.Bytes+n
			return nil
		})
		if err != nil {
			r.Err = err.Error()
		}
	}
	r.Dur = time.Since(t0).Nanoseconds()
	h.put(r)
	if r.Err != "" || r.Failed > 0 {
		return &evictError{r}
	}
	return nil
}

type evictError struct{ r evictRec }

func (e *evictError) Error() string {
	return "evict " + e.r.Dir + ": " + strconv.FormatInt(e.r.Failed, 10) + " files failed " + e.r.Err
}
