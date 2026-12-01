package v3block

// Volume-set actions: typed operations over N volumes on one host, each
// through the operator surface (the sw-block CLI; where it has no command,
// the blockmaster call it makes, through v3ctl). One action covers the whole
// set with bounded parallelism, so a 200-volume scenario is a few steps.
//
// An action decides from exit codes and JSON answers, never from a log line.
// It fails when any volume's operation is not ok, naming the volumes and their
// outcome (refused or unknown). Latencies are host-monotonic and reported as
// <save_as>_p50_ms, _p99_ms, _max_ms, _n.
//
// The set lives in the variable "v3vs" (JSON) between actions.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/actions"
)

const volSetVar = "v3vs"

// vsHost is one simulated host of a volume: its server id and endpoints.
type setVsHost struct {
	Server string `json:"server"`
	Data   string `json:"data"`
	Ctrl   string `json:"ctrl"`
	Status string `json:"status"`
	NVMe   string `json:"nvme"`
}

type vsVolume struct {
	Name     string              `json:"name"`
	NQN      string              `json:"nqn"`
	LayoutID string              `json:"layout_id,omitempty"`
	Hosts    [2]setVsHost        `json:"hosts"` // [0] the first placement, [1] the move target
	Cur      int                 `json:"cur"`   // index of the host serving now
	PID      string              `json:"pid,omitempty"`
	Epoch    uint64              `json:"epoch,omitempty"`
	Expect   map[string][]string `json:"expect,omitempty"`  // lba -> the sha256 values the block may hold
	Deleted  map[string]bool     `json:"deleted,omitempty"` // snapshots deleted by an earlier step
	Moved    bool                `json:"moved,omitempty"`
}

// vsSet is the set and the configuration every action shares.
type vsSet struct {
	Bin       string     `json:"bin"`
	Master    string     `json:"master"`
	Filer     string     `json:"filer"`
	ChunkPath string     `json:"chunk_path"`
	Root      string     `json:"root"`
	SizeBytes uint64     `json:"size_bytes"`
	Blocks    uint64     `json:"blocks"`
	Parallel  int        `json:"parallel"`
	LockDirs  bool       `json:"lock_dirs_test_only"`
	Volumes   []vsVolume `json:"volumes"`
}

func loadSet(actx *tr.ActionContext) (*vsSet, error) {
	raw := actx.Vars[volSetVar]
	if raw == "" {
		return nil, errors.New("no volume set: run v3_vs_spec first")
	}
	var s vsSet
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		return nil, fmt.Errorf("volume set: %w", err)
	}
	return &s, nil
}

func (s *vsSet) save(actx *tr.ActionContext) {
	b, _ := json.Marshal(s)
	actx.Vars[volSetVar] = string(b)
}

func (s *vsSet) cli() string { return s.Bin + "/sw-block" }

// holderLaunchIdent is the POSIX sh wrapper a holder starts in: it writes its own "PID START" (the start time is
// field 22 of /proc/PID/stat: field 20 after the ") " that ends the command name) to $IDENT, atomically, and then
// exec's the holder, which keeps both the pid and the start time. The identity is the process's own, read before the
// holder runs, so no later read can name a process that reused the pid.
// The holder runs only after its receipt is published: an unreadable or malformed own start, or a receipt that cannot
// be written or renamed, exits instead, so no holder ever runs without the identity that registers it.
const holderLaunchIdent = `r=$(cat /proc/$$/stat) || exit 1; r=${r##*) }; s=$(printf "%s\n" "$r" | cut -d" " -f20); ` +
	`case $s in ""|*[!0-9]*) exit 1;; esac; ` +
	`printf "%s %s\n" "$$" "$s" > "$IDENT.tmp" && mv "$IDENT.tmp" "$IDENT" && exec "$0" "$@"; exit 1`

// holderLaunchCmd starts a holder in the background through holderLaunchIdent and prints the identity it reported,
// "PID START" (at most 5 s; it fails when none came). A stale identity file is removed first.
func holderLaunchCmd(bin string, args []string, logPath string) string {
	ident := logPath + ".ident"
	return fmt.Sprintf("rm -f %s || exit 1\nIDENT=%s setsid sh -c %s %s %s >%s 2>&1 </dev/null &\n"+
		"for i in $(seq 1 50); do [ -s %s ] && { cat %s; exit 0; }; sleep 0.1; done; echo 'the holder reported no identity' >&2; exit 1",
		shellQuote(ident), shellQuote(ident), shellQuote(holderLaunchIdent), shellQuote(bin), strings.Join(quoteAll(args), " "), shellQuote(logPath),
		shellQuote(ident), shellQuote(ident))
}

// holdersFile lists every holder this set started, one "PID START" per line (the host sampler's holders).
func (s *vsSet) holdersFile() string { return s.Root + "/holders.pids" }
func (s *vsSet) v3ctl() string       { return s.Bin + "/v3ctl" }
func (v *vsVolume) host() setVsHost  { return v.Hosts[v.Cur] }

// vsSpecHosts lays out the endpoints of volume i (1-based): ten ports each
// from base, the first four for host 0 and the next four for host 1.
func vsSpecHosts(base, i int, name string) [2]setVsHost {
	p := func(k int) string { return fmt.Sprintf("127.0.0.1:%d", base+i*10+k) }
	return [2]setVsHost{
		{Server: "a-" + name, Data: p(0), Ctrl: p(1), Status: p(2), NVMe: p(3)},
		{Server: "b-" + name, Data: p(4), Ctrl: p(5), Status: p(6), NVMe: p(7)},
	}
}

// vsClusterSpec is the cluster spec: every host, and each volume placed on
// its first host WITHOUT size_bytes, so the master holds the placement and the
// volume is created later by a timed CreateVolume call.
func vsClusterSpec(s *vsSet) string {
	var nodes, vols strings.Builder
	for _, v := range s.Volumes {
		for _, h := range v.Hosts {
			fmt.Fprintf(&nodes, "  - server_id: %s\n    data_addr: %s\n    ctrl_addr: %s\n", h.Server, h.Data, h.Ctrl)
		}
		fmt.Fprintf(&vols, "  - id: %s\n    replication_factor: 1\n    placements:\n      - server_id: %s\n        replica_id: r1\n", v.Name, v.Hosts[0].Server)
	}
	return "nodes:\n" + nodes.String() + "volumes:\n" + vols.String()
}

// v3VsSpec builds the set and writes its cluster spec.
//
// Required: bin_dir (blockmaster, blockvolume, sw-block, v3ctl), master,
// filer (gRPC), chunk_path, root, count, spec_path.
// Optional: prefix (default "v"), base_port (default 20000), size_bytes
// (default 16 MiB), parallel (default 16), nqn_prefix, lock_dirs_test_only
// ("true": pass blockvolume's test-only lock directory flag, for a host
// without the product's systemd lock directory).
func v3VsSpec(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	node, err := actions.GetNode(actx, act.Node)
	if err != nil {
		return nil, fmt.Errorf("v3_vs_spec: %w", err)
	}
	s := &vsSet{Bin: requireParam(act, actx, "bin_dir"), Master: requireParam(act, actx, "master"),
		Filer: requireParam(act, actx, "filer"), ChunkPath: requireParam(act, actx, "chunk_path"), Root: requireParam(act, actx, "root")}
	count := actions.ParseInt(requireParam(act, actx, "count"), 0)
	specPath := requireParam(act, actx, "spec_path")
	if s.Bin == "" || s.Master == "" || s.Filer == "" || s.ChunkPath == "" || s.Root == "" || specPath == "" || count < 1 || count > 999 {
		return nil, errors.New("v3_vs_spec: bin_dir, master, filer, chunk_path, root, spec_path and count (1..999) are required")
	}
	prefix := optionalParam(act, "prefix")
	if prefix == "" {
		prefix = "v"
	}
	if !regexp.MustCompile(`^[a-z][a-z0-9-]{0,20}$`).MatchString(prefix) {
		return nil, fmt.Errorf("v3_vs_spec: prefix %q", prefix)
	}
	base := actions.ParseInt(optionalParam(act, "base_port"), 20000)
	if base < 1024 || base+count*10+10 > 65535 {
		return nil, fmt.Errorf("v3_vs_spec: base_port %d leaves no room for %d volumes", base, count)
	}
	s.SizeBytes = uint64(actions.ParseInt(optionalParam(act, "size_bytes"), 16<<20))
	if s.SizeBytes%4096 != 0 || s.SizeBytes == 0 {
		return nil, errors.New("v3_vs_spec: size_bytes must be a positive multiple of 4096")
	}
	s.Blocks = s.SizeBytes / 4096
	s.Parallel = actions.ParseInt(optionalParam(act, "parallel"), 16)
	s.LockDirs = optionalParam(act, "lock_dirs_test_only") == "true"
	nqn := optionalParam(act, "nqn_prefix")
	if nqn == "" {
		sum := sha256.Sum256([]byte(s.Root))
		nqn = "nqn.2026-11.io.seaweedfs:vs-" + hex.EncodeToString(sum[:8]) + "-"
	}
	for i := 1; i <= count; i++ {
		name := fmt.Sprintf("%s%03d", prefix, i)
		s.Volumes = append(s.Volumes, vsVolume{Name: name, NQN: nqn + name, Hosts: vsSpecHosts(base, i, name)})
	}
	cmd := fmt.Sprintf("mkdir -p %s %s && cat > %s <<'V3VS_SPEC_EOF'\n%sV3VS_SPEC_EOF\n",
		shellQuote(s.Root), shellQuote(setDirOf(specPath)), shellQuote(specPath), vsClusterSpec(s))
	if _, stderr, code, err := node.Run(ctx, cmd); err != nil || code != 0 {
		return nil, fmt.Errorf("v3_vs_spec: write %s: code=%d %s %v", specPath, code, stderr, err)
	}
	s.save(actx)
	actx.Log("  v3_vs_spec: %d volumes, spec %s", count, specPath)
	return map[string]string{"value": strconv.Itoa(count)}, nil
}

func setDirOf(p string) string {
	if i := strings.LastIndex(p, "/"); i > 0 {
		return p[:i]
	}
	return "/"
}

// outcome is one volume's result of one operation.
type outcome struct {
	Volume string
	Result string // ok | refused | unknown
	Detail string
	Dur    time.Duration
}

// forEach runs op on every selected volume with s.Parallel workers and
// collects the outcomes in volume order.
func (s *vsSet) forEach(ctx context.Context, sel []int, op func(ctx context.Context, v *vsVolume) outcome) []outcome {
	out := make([]outcome, len(sel))
	sem := make(chan struct{}, max(1, s.Parallel))
	var wg sync.WaitGroup
	for k, i := range sel {
		wg.Add(1)
		go func(k, i int) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				out[k] = outcome{Volume: s.Volumes[i].Name, Result: "unknown", Detail: ctx.Err().Error()}
				return
			}
			defer func() { <-sem }()
			start := time.Now()
			o := op(ctx, &s.Volumes[i])
			o.Volume = s.Volumes[i].Name
			if o.Dur == 0 {
				o.Dur = time.Since(start)
			}
			out[k] = o
		}(k, i)
	}
	wg.Wait()
	return out
}

// selectVolumes is every volume, or the first n when the param "first" is set.
func (s *vsSet) selectVolumes(act tr.Action) []int {
	n := len(s.Volumes)
	if f := actions.ParseInt(optionalParam(act, "first"), 0); f > 0 && f < n {
		n = f
	}
	sel := make([]int, n)
	for i := range sel {
		sel[i] = i
	}
	return sel
}

// report turns outcomes into the action's result: an error naming every
// volume that was not ok, and latency figures under save_as.
func report(actx *tr.ActionContext, act tr.Action, name string, outs []outcome) (map[string]string, error) {
	var bad []string
	durs := make([]time.Duration, 0, len(outs))
	for _, o := range outs {
		if o.Result != "ok" {
			bad = append(bad, fmt.Sprintf("%s %s: %s", o.Volume, o.Result, o.Detail))
			continue
		}
		durs = append(durs, o.Dur)
	}
	res := latency(durs)
	res["value"] = strconv.Itoa(len(outs) - len(bad))
	res["failed"] = strconv.Itoa(len(bad))
	if act.SaveAs != "" {
		for k, v := range res {
			if k != "value" {
				actx.Vars[act.SaveAs+"_"+k] = v
			}
		}
	}
	actx.Log("  %s: %d ok, %d not ok; p50=%sms p99=%sms max=%sms", name, len(outs)-len(bad), len(bad), res["p50_ms"], res["p99_ms"], res["max_ms"])
	if len(bad) > 0 {
		sort.Strings(bad)
		if len(bad) > 20 {
			bad = append(bad[:20], fmt.Sprintf("... and %d more", len(bad)-20))
		}
		return res, fmt.Errorf("%s: %d of %d volumes not ok: %s", name, len(bad), len(outs), strings.Join(bad, "; "))
	}
	return res, nil
}

// latency is p50, p99 (nearest rank) and max in milliseconds.
func latency(d []time.Duration) map[string]string {
	out := map[string]string{"n": strconv.Itoa(len(d))}
	if len(d) == 0 {
		return out
	}
	s := append([]time.Duration(nil), d...)
	sort.Slice(s, func(a, b int) bool { return s[a] < s[b] })
	rank := func(p float64) time.Duration { return s[int(math.Ceil(p*float64(len(s))))-1] }
	ms := func(x time.Duration) string { return strconv.FormatFloat(float64(x.Microseconds())/1000, 'f', 1, 64) }
	out["p50_ms"], out["p99_ms"], out["max_ms"] = ms(rank(0.50)), ms(rank(0.99)), ms(s[len(s)-1])
	return out
}

// run runs one command and returns stdout, stderr, the exit code and
// whether the command could not be run at all.
type setRunner interface {
	Run(ctx context.Context, cmd string) (string, string, int, error)
	RunRoot(ctx context.Context, cmd string) (string, string, int, error)
}

// v3ctlAnswer is v3ctl's JSON answer.
type setV3ctlAnswer struct {
	Outcome    string `json:"outcome"`
	Volume     string `json:"volume"`
	LayoutID   string `json:"layout_id"`
	StoreReady bool   `json:"store_ready"`
	CallNs     int64  `json:"call_ns"`
	Error      string `json:"error"`
}

// parseV3ctl maps v3ctl's exit code and answer to an outcome. The exit code
// and the answer must agree; anything else is unknown.
func setParseV3ctl(stdout string, code int, volume string) (setV3ctlAnswer, string) {
	var a setV3ctlAnswer
	if err := json.Unmarshal([]byte(strings.TrimSpace(stdout)), &a); err != nil || a.Volume != volume {
		return a, "unknown"
	}
	want := map[string]int{"ok": 0, "refused": 1, "unknown": 3}[a.Outcome]
	if a.Outcome == "" || want != code || (a.Outcome == "ok" && len(a.LayoutID) != 32) {
		return a, "unknown"
	}
	return a, a.Outcome
}

// v3VsCreate creates every volume with one timed CreateVolume call each.
// The latency is the call alone, as v3ctl measures it.
func v3VsCreate(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	node, s, err := vsBegin(actx, act, "v3_vs_create")
	if err != nil {
		return nil, err
	}
	outs := s.forEach(ctx, s.selectVolumes(act), func(ctx context.Context, v *vsVolume) outcome {
		cmd := fmt.Sprintf("%s create --master %s --volume %s --size %d", shellQuote(s.v3ctl()), shellQuote(s.Master), shellQuote(v.Name), s.SizeBytes)
		stdout, stderr, code, err := node.Run(ctx, cmd)
		if err != nil {
			return outcome{Result: "unknown", Detail: err.Error()}
		}
		a, r := setParseV3ctl(stdout, code, v.Name)
		if r != "ok" {
			return outcome{Result: r, Detail: setFirstLine(a.Error + " " + stderr)}
		}
		v.LayoutID = a.LayoutID
		return outcome{Result: "ok", Dur: time.Duration(a.CallNs)}
	})
	s.save(actx)
	return report(actx, act, "v3_vs_create", outs)
}

func vsBegin(actx *tr.ActionContext, act tr.Action, name string) (setRunner, *vsSet, error) {
	node, err := actions.GetNode(actx, act.Node)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", name, err)
	}
	s, err := loadSet(actx)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", name, err)
	}
	return node, s, nil
}

func setFirstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

// volumeArgs is blockvolume's command line for v on host h, as the product's
// own real-process tests run it, with the layout id from the master.
func (s *vsSet) volumeArgs(v *vsVolume, h setVsHost) []string {
	args := []string{"--master", s.Master, "--server-id", h.Server, "--volume-id", v.Name, "--replica-id", "r1",
		"--layout-id", v.LayoutID, "--data-addr", h.Data, "--ctrl-addr", h.Ctrl, "--status-addr", h.Status,
		"--durable-root", s.Root + "/" + h.Server, "--durable-impl", "walstore-chunk",
		"--durable-blocks", strconv.FormatUint(s.Blocks, 10), "--durable-blocksize", "4096",
		"--chunk-filer", s.Filer, "--chunk-path", s.ChunkPath, "--chunk-control-endpoint", "--workspace-lease",
		"--nvme-listen", h.NVMe, "--nvme-subsysnqn", v.NQN, "--chunk-capture-interval", "0", "--chunk-snapshot-schedule", "off"}
	if s.LockDirs {
		args = append([]string{"--volume-lock-dir-test-only", s.Root + "/" + h.Server + ".locks"}, args...)
	}
	return args
}

// vsStatus is the part of blockvolume's /status the actions read.
type setVsStatus struct {
	VolumeID             string
	Epoch                uint64
	Healthy              bool
	AuthorityRole        string
	FrontendPrimaryReady bool
}

func (st setVsStatus) serving(vol string) bool {
	return st.VolumeID == vol && st.Healthy && st.AuthorityRole == "primary" && st.FrontendPrimaryReady && st.Epoch > 0
}

func setReadStatus(ctx context.Context, node setRunner, h setVsHost, vol string) (setVsStatus, bool) {
	stdout, _, code, err := node.Run(ctx, fmt.Sprintf("curl -s -m 2 %s", shellQuote("http://"+h.Status+"/status?volume="+vol)))
	var st setVsStatus
	if err != nil || code != 0 || json.Unmarshal([]byte(stdout), &st) != nil {
		return st, false
	}
	return st, true
}

// waitServing polls the volume's status until it serves above minEpoch, the
// process exits, or the bound passes.
func waitServing(ctx context.Context, node setRunner, v *vsVolume, minEpoch uint64, bound time.Duration) (uint64, string) {
	end := time.Now().Add(bound)
	for time.Now().Before(end) {
		if st, ok := setReadStatus(ctx, node, v.host(), v.Name); ok && st.serving(v.Name) && st.Epoch > minEpoch {
			return st.Epoch, ""
		}
		if v.PID != "" {
			if out, _, _, _ := node.Run(ctx, "kill -0 "+v.PID+" 2>/dev/null && echo alive"); strings.TrimSpace(out) != "alive" {
				return 0, "refused: blockvolume exited before serving"
			}
		}
		select {
		case <-ctx.Done():
			return 0, "unknown: " + ctx.Err().Error()
		case <-time.After(250 * time.Millisecond):
		}
	}
	return 0, fmt.Sprintf("unknown: not serving above epoch %d within %s", minEpoch, bound)
}

// attach starts blockvolume for v on its current host, waits until it
// serves above minEpoch, and connects the kernel NVMe/TCP host to it.
func (s *vsSet) attach(ctx context.Context, node setRunner, v *vsVolume, minEpoch uint64, bound time.Duration) outcome {
	h := v.host()
	if v.LayoutID == "" {
		return outcome{Result: "refused", Detail: "no layout id (create first)"}
	}
	logPath := fmt.Sprintf("%s/%s.%d.log", s.Root, h.Server, time.Now().UnixNano())
	mk := fmt.Sprintf("mkdir -p %s", shellQuote(s.Root+"/"+h.Server))
	if s.LockDirs {
		mk += " " + shellQuote(s.Root+"/"+h.Server+".locks")
	}
	if _, _, code, err := node.Run(ctx, mk); err != nil || code != 0 {
		return outcome{Result: "unknown", Detail: "mkdir"}
	}
	// Start in the background and print the child's own pid: no ps grep.
	cmd := holderLaunchCmd(s.Bin+"/blockvolume", s.volumeArgs(v, h), logPath)
	stdout, stderr, code, err := node.Run(ctx, cmd)
	// the launch answers the holder's own identity, "PID START", read by the holder's process before it exec'd the
	// holder: the sampler admits only that process, never a later one on the same pid, even of the same binary
	id := strings.Fields(stdout)
	num := regexp.MustCompile(`^[0-9]+$`)
	if err != nil || code != 0 || len(id) != 2 || !num.MatchString(id[0]) || !num.MatchString(id[1]) {
		return outcome{Result: "unknown", Detail: "start: the holder reported no identity (pid and start time): " + setFirstLine(stderr)}
	}
	pid, start := id[0], id[1]
	v.PID = pid
	// the host sampler reads its holders from this list (it never scans /proc): a holder it cannot list is not
	// sampled, so a failed registration fails the start rather than leave the sampling silently short
	if _, _, code, err := node.Run(ctx, fmt.Sprintf("echo %s %s >> %s", pid, start, shellQuote(s.holdersFile()))); err != nil || code != 0 {
		return outcome{Result: "unknown", Detail: "the started holder " + pid + " could not be registered for the host sampler"}
	}
	epoch, why := waitServing(ctx, node, v, minEpoch, bound)
	if why != "" {
		r, d, _ := strings.Cut(why, ": ")
		return outcome{Result: r, Detail: d + " (log " + logPath + ")"}
	}
	v.Epoch = epoch
	host, port, _ := strings.Cut(h.NVMe, ":")
	if why := setNvmeConnect(ctx, node, host, port, v.NQN); why != "" {
		return outcome{Result: "unknown", Detail: why}
	}
	if _, why := setDeviceOf(ctx, node, v.NQN, 20*time.Second); why != "" {
		return outcome{Result: "unknown", Detail: why}
	}
	return outcome{Result: "ok"}
}

// nvmeConnect connects the kernel NVMe/TCP host to nqn at host:port through
// the kernel's fabrics interface, the call nvme-cli makes (no tool needed).
func setNvmeConnect(ctx context.Context, node setRunner, host, port, nqn string) string {
	if !regexp.MustCompile(`^[0-9.]+$`).MatchString(host) || !regexp.MustCompile(`^[0-9]+$`).MatchString(port) || !regexp.MustCompile(`^[A-Za-z0-9.:_-]+$`).MatchString(nqn) {
		return "nvme connect: malformed address or nqn"
	}
	opts := fmt.Sprintf("transport=tcp,traddr=%s,trsvcid=%s,nqn=%s", host, port, nqn)
	if _, stderr, code, err := node.RunRoot(ctx, fmt.Sprintf("printf %%s %s > /dev/nvme-fabrics", shellQuote(opts))); err != nil || code != 0 {
		return "nvme connect: " + setFirstLine(stderr)
	}
	return ""
}

// nvmeDisconnect deletes every kernel controller of subsystem nqn through
// sysfs (what `nvme disconnect -n` does) and confirms none remains.
func setNvmeDisconnect(ctx context.Context, node setRunner, nqn string) string {
	cmd := fmt.Sprintf(`for d in /sys/class/nvme/nvme*; do [ "$(cat "$d/subsysnqn" 2>/dev/null)" = %s ] && echo 1 > "$d/delete_controller"; done; true`, shellQuote(nqn))
	if _, stderr, code, err := node.RunRoot(ctx, cmd); err != nil || code != 0 {
		return "nvme disconnect: " + setFirstLine(stderr)
	}
	if _, why := setDeviceOf(ctx, node, nqn, 500*time.Millisecond); why == "" {
		return "nvme disconnect: a controller of " + nqn + " remains"
	}
	return ""
}

// deviceOf finds the block device of the connected subsystem nqn in sysfs.
func setDeviceOf(ctx context.Context, node setRunner, nqn string, bound time.Duration) (string, string) {
	cmd := fmt.Sprintf(`for d in /sys/class/nvme/nvme*; do [ "$(cat "$d/subsysnqn" 2>/dev/null)" = %s ] || continue; for n in "$d"/nvme*n*; do [ -e "$n" ] && basename "$n"; done; done | sed -E 's/c[0-9]+n/n/' | sort -u`, shellQuote(nqn))
	end := time.Now().Add(bound)
	for time.Now().Before(end) {
		stdout, _, _, _ := node.Run(ctx, cmd)
		if devs := strings.Fields(stdout); len(devs) == 1 {
			return "/dev/" + devs[0], ""
		} else if len(devs) > 1 {
			return "", fmt.Sprintf("subsystem %s has %d namespaces", nqn, len(devs))
		}
		time.Sleep(250 * time.Millisecond)
	}
	return "", "no block device for " + nqn
}

// v3VsAttach resolves each volume's layout id at the master when it is not
// known yet, then starts and connects it. Optional: ready_seconds (60).
func v3VsAttach(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	node, s, err := vsBegin(actx, act, "v3_vs_attach")
	if err != nil {
		return nil, err
	}
	bound := time.Duration(actions.ParseInt(optionalParam(act, "ready_seconds"), 60)) * time.Second
	outs := s.forEach(ctx, s.selectVolumes(act), func(ctx context.Context, v *vsVolume) outcome {
		if v.LayoutID == "" {
			stdout, _, code, err := node.Run(ctx, fmt.Sprintf("%s resolve --master %s --volume %s", shellQuote(s.v3ctl()), shellQuote(s.Master), shellQuote(v.Name)))
			if err != nil {
				return outcome{Result: "unknown", Detail: err.Error()}
			}
			a, r := setParseV3ctl(stdout, code, v.Name)
			if r != "ok" {
				return outcome{Result: r, Detail: "resolve: " + a.Error}
			}
			v.LayoutID = a.LayoutID
		}
		return s.attach(ctx, node, v, 0, bound)
	})
	s.save(actx)
	return report(actx, act, "v3_vs_attach", outs)
}

// blockSHA is the content of the 4096-byte block a write puts at lba: a
// repeated tag naming the volume, the round and the block, so a block read
// from the wrong volume, round or offset cannot match.
func setBlockTag(vol, round string, lba uint64) string {
	return fmt.Sprintf("%s|%s|%d|", vol, round, lba)
}

// lbas are the blocks a round writes: spread over the volume so they land in
// different chunks (first, middle, last block).
func lbas(blocks uint64) []uint64 {
	if blocks < 3 {
		return []uint64{0}
	}
	return []uint64{0, blocks / 2, blocks - 1}
}

// zeroBlockSHA is the sha256 of a 4096-byte zero block: a new volume's content.
const zeroBlockSHA = "ad7facb2586fc6e966c004d7d1d16b024f5805ff7cb47c7a85dabd8b48892ca7"

// blockSHA is the sha256 of the block a write of tag puts down, computed here
// so a write whose outcome is unknown still names the value it attempted.
func setBlockSHA(tag string) string {
	b := []byte(strings.Repeat(tag, 4096/len(tag)+1))[:4096]
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// v3VsWrite writes one round of blocks to every volume through its kernel
// block device (O_DIRECT + fsync: exit 0 means acknowledged and flushed). An
// acknowledged write makes its value the only one the block may hold. A write
// that fails is unknown: the block may then hold any value it could hold
// before, or the attempted one, and nothing else (the spec's shadow rule).
// Required: round.
func v3VsWrite(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	node, s, err := vsBegin(actx, act, "v3_vs_write")
	if err != nil {
		return nil, err
	}
	round := requireParam(act, actx, "round")
	if !regexp.MustCompile(`^[A-Za-z0-9_-]{1,16}$`).MatchString(round) {
		return nil, errors.New("v3_vs_write: round (1-16 of [A-Za-z0-9_-]) is required")
	}
	outs := s.forEach(ctx, s.selectVolumes(act), func(ctx context.Context, v *vsVolume) outcome {
		return s.writeRound(ctx, node, v, round)
	})
	s.save(actx)
	return report(actx, act, "v3_vs_write", outs)
}

// writeRound writes one round of v's blocks (lbas) through its kernel block device in ONE process (vsblocks: each
// block written with O_DIRECT, fsynced, and its sha256 printed from the bytes written), instead of a shell pipeline per
// block: at 200 volumes those pipelines (an interpreter, tee, sha256sum and dd per block) saturated the host and
// blurred what the run measured. One process writes the whole round, so a missing or cut answer proves nothing about
// the blocks after it (the writer may have written them before its answer was lost). Each block is judged on its own
// receipt: its sum credits it; a wrong sum or no receipt makes it unknown (it may hold the old value or the new); only
// an explicit "LBA ERROR" line proves the blocks after it were not attempted, so only then do they keep what they held.
func (s *vsSet) writeRound(ctx context.Context, node setRunner, v *vsVolume, round string) outcome {
	dev, why := setDeviceOf(ctx, node, v.NQN, 5*time.Second)
	if why != "" {
		return outcome{Result: "unknown", Detail: why}
	}
	if v.Expect == nil {
		v.Expect = map[string][]string{}
	}
	ls := lbas(s.Blocks)
	args := []string{shellQuote(s.Bin + "/vsblocks"), "-dev", shellQuote(dev)}
	for _, lba := range ls {
		args = append(args, shellQuote(fmt.Sprintf("%d=%s", lba, setBlockTag(v.Name, round, lba))))
	}
	stdout, stderr, code, err := node.RunRoot(ctx, strings.Join(args, " "))
	sums, failed := map[uint64]string{}, map[uint64]string{}
	for _, line := range strings.Split(stdout, "\n") {
		f := strings.SplitN(strings.TrimSpace(line), " ", 2)
		if len(f) != 2 {
			continue
		}
		lba, perr := strconv.ParseUint(f[0], 10, 64)
		if perr != nil {
			continue
		}
		if strings.HasPrefix(f[1], "ERROR") {
			failed[lba] = f[1]
		} else {
			sums[lba] = f[1]
		}
	}
	var unsure []string
	for _, lba := range ls {
		key := strconv.FormatUint(lba, 10)
		want := setBlockSHA(setBlockTag(v.Name, round, lba))
		if why, stopped := failed[lba]; stopped {
			// the writer said it stopped here: this block is unknown, the ones after it were never attempted
			v.Expect[key] = unknownWrite(v.Expect[key], want)
			unsure = append(unsure, fmt.Sprintf("lba %d: %s (the writer stopped here)", lba, why))
			break
		}
		switch sum, ok := sums[lba]; {
		case !ok:
			v.Expect[key] = unknownWrite(v.Expect[key], want)
			unsure = append(unsure, fmt.Sprintf("lba %d: no receipt", lba))
		case sum != want:
			v.Expect[key] = unknownWrite(v.Expect[key], want)
			unsure = append(unsure, fmt.Sprintf("lba %d: the writer wrote %s, not %s", lba, setFirstLine(sum), want))
		default:
			v.Expect[key] = []string{want}
		}
	}
	if len(unsure) > 0 {
		return outcome{Result: "unknown", Detail: fmt.Sprintf("write %s (exit %d %v %s)", strings.Join(unsure, "; "), code, err, setFirstLine(stderr))}
	}
	if err != nil || code != 0 {
		return outcome{Result: "unknown", Detail: fmt.Sprintf("the writer answered every block, then exited %d: %v %s", code, err, setFirstLine(stderr))}
	}
	return outcome{Result: "ok"}
}

// v3VsVerify reads every expected block of every volume and compares its
// sha256 with the last acknowledged write. A different content is a product
// result (refused here means "the product returned other data").
func v3VsVerify(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	node, s, err := vsBegin(actx, act, "v3_vs_verify")
	if err != nil {
		return nil, err
	}
	outs := s.forEach(ctx, s.selectVolumes(act), func(ctx context.Context, v *vsVolume) outcome {
		if len(v.Expect) == 0 {
			return outcome{Result: "refused", Detail: "nothing written to verify"}
		}
		dev, why := setDeviceOf(ctx, node, v.NQN, 10*time.Second)
		if why != "" {
			return outcome{Result: "unknown", Detail: why}
		}
		keys := make([]string, 0, len(v.Expect))
		for k := range v.Expect {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			stdout, stderr, code, err := node.RunRoot(ctx, fmt.Sprintf("dd if=%s bs=4096 skip=%s count=1 iflag=direct status=none | sha256sum | cut -c1-64", dev, k))
			if err != nil || code != 0 {
				return outcome{Result: "unknown", Detail: fmt.Sprintf("read lba %s: %s", k, setFirstLine(stderr))}
			}
			if got := strings.TrimSpace(stdout); !setContains(v.Expect[k], got) {
				return outcome{Result: "refused", Detail: fmt.Sprintf("DATA lba %s sha256 %s, want one of %v", k, got, v.Expect[k])}
			}
		}
		return outcome{Result: "ok"}
	})
	return report(actx, act, "v3_vs_verify", outs)
}

// unknownWrite is what a block may hold after a write of want whose outcome
// is unknown: whatever it could hold before (zero for a block never written)
// or want.
func unknownWrite(before []string, want string) []string {
	if len(before) == 0 {
		before = []string{zeroBlockSHA}
	}
	if setContains(before, want) {
		return before
	}
	return append(append([]string(nil), before...), want)
}

func setContains(set []string, v string) bool {
	for _, x := range set {
		if x == v {
			return true
		}
	}
	return false
}

// chunkRefusals are the `sw-block ops chunk` error codes the product states
// change nothing. The `retryable` flag is about retrying, not about effect
// (detach_aborted is retryable and applied nothing; outcome_unknown is
// retryable and may have applied), so it decides nothing here.
var setChunkRefusals = map[string]bool{
	// core/host/volume/chunk_control.go chunkErrorCode, ErrDetachAborted:
	// "nothing was published and serving resumed here".
	"detach_aborted": true,
	// cmd/sw-block/chunk.go: bad usage or a local start check, answered
	// before the operation is sent (chunkFail with VolumeStatusExitInvalid).
	"bad_request": true,
	// core/host/volume/chunk_control.go: a HEAD write that lost its condition
	// (the generation moved under it): nothing was written, and a retry may
	// complete (invariant INV-CATALOG-HEAD-CONFLICT-001).
	"head_conflict": true,
}

// chunkOutcome maps an `sw-block ops chunk` exit and its JSON error body to
// an outcome: exit 0 ok; a code in chunkRefusals refused; every other answer,
// outcome_unknown included whatever its flag says, unknown, for a read of the
// state to decide.
func setChunkOutcome(stdout string, code int) (string, string) {
	r, _, d := setChunkAnswer(stdout, code)
	return r, d
}

// setChunkAnswer is setChunkOutcome with the answer's error code ("" for exit 0
// or an answer without a code).
func setChunkAnswer(stdout string, code int) (string, string, string) {
	if code == 0 {
		return "ok", "", ""
	}
	var e struct {
		Code      string `json:"code"`
		Message   string `json:"message"`
		Retryable bool   `json:"retryable"`
	}
	if json.Unmarshal([]byte(strings.TrimSpace(stdout)), &e) != nil || e.Code == "" {
		return "unknown", "", fmt.Sprintf("exit %d without an error body", code)
	}
	if setChunkRefusals[e.Code] {
		return "refused", e.Code, e.Code + ": " + e.Message
	}
	return "unknown", e.Code, e.Code + ": " + e.Message
}

// v3VsSnapshot takes a named snapshot of every volume. Required: name.
func v3VsSnapshot(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	node, s, err := vsBegin(actx, act, "v3_vs_snapshot")
	if err != nil {
		return nil, err
	}
	name := requireParam(act, actx, "name")
	if name == "" {
		return nil, errors.New("v3_vs_snapshot: name is required")
	}
	outs := s.forEach(ctx, s.selectVolumes(act), func(ctx context.Context, v *vsVolume) outcome {
		cmd := fmt.Sprintf("%s ops chunk snapshot --volume %s --status-addr %s --name %s --request-id %s", shellQuote(s.cli()),
			shellQuote(v.Name), shellQuote(v.host().Status), shellQuote(name), shellQuote(v.Name+"-"+name))
		stdout, _, code, err := node.Run(ctx, cmd)
		if err != nil {
			return outcome{Result: "unknown", Detail: err.Error()}
		}
		r, d := setChunkOutcome(stdout, code)
		return outcome{Result: r, Detail: d}
	})
	return report(actx, act, "v3_vs_snapshot", outs)
}

// v3VsSnapshotDelete deletes the named snapshot of every volume. Required: name.
func v3VsSnapshotDelete(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	node, s, err := vsBegin(actx, act, "v3_vs_snapshot_delete")
	if err != nil {
		return nil, err
	}
	name := requireParam(act, actx, "name")
	if name == "" {
		return nil, errors.New("v3_vs_snapshot_delete: name is required")
	}
	outs := s.forEach(ctx, s.selectVolumes(act), func(ctx context.Context, v *vsVolume) outcome {
		if v.Deleted[name] {
			return outcome{Result: "ok", Detail: "deleted by an earlier step"}
		}
		o := s.deleteRetrying(ctx, node, v, name, headConflictBackoff)
		if strings.Contains(o.Detail, "attempts:") {
			actx.Log("  v3_vs_snapshot_delete(%s): %s", v.Name, o.Detail)
		}
		return o
	})
	s.save(actx)
	return report(actx, act, "v3_vs_snapshot_delete", outs)
}

// headConflictRetries and headConflictBackoff: a snapshot delete that loses
// its HEAD write to the volume's own concurrent writer (its cleaning, a cut)
// answers head_conflict, which changed nothing; the delete is sent again, as
// an operator's script would, up to headConflictRetries more times, the n-th
// retry after n x headConflictBackoff.
const headConflictRetries = 5

var headConflictBackoff = 200 * time.Millisecond

// deleteRetrying deletes one snapshot through the serving holder, retrying a
// head_conflict. Every attempt's answer is recorded in the outcome's detail
// when there was more than one. A delete that still answers head_conflict
// after the retries is refused (FAIL), never unknown and never ok.
func (s *vsSet) deleteRetrying(ctx context.Context, node setRunner, v *vsVolume, name string, backoff time.Duration) outcome {
	var answers []string
	for n := 0; ; n++ {
		r, code, d := s.snapshotDelete(ctx, node, v, name, true)
		if code != "" {
			answers = append(answers, code)
		} else {
			answers = append(answers, r)
		}
		if code != "head_conflict" || n == headConflictRetries {
			detail := d
			if len(answers) > 1 {
				detail = strings.TrimSpace(fmt.Sprintf("attempts: %s; %s", strings.Join(answers, ", "), d))
			}
			if code == "head_conflict" {
				return outcome{Result: "refused", Detail: fmt.Sprintf("head_conflict on all %d attempts: %s", len(answers), detail)}
			}
			return outcome{Result: r, Detail: detail}
		}
		select {
		case <-ctx.Done():
			return outcome{Result: "unknown", Detail: fmt.Sprintf("attempts: %s; cancelled before a retry: %v", strings.Join(answers, ", "), ctx.Err())}
		case <-time.After(time.Duration(n+1) * backoff):
		}
	}
}

// snapshotDelete deletes one snapshot: an operator write of HEAD
// (MoveAdmission.OpWrite). While a holder serves the volume it goes through
// that holder (POST /chunk/snapshot/delete), which runs the cleaning right
// after it; the product's documentation says a delete through `sw-block ops
// chunk` (store direct) is cleaned only at the next periodic pass, hourly by
// default. Only the move probe permits store-direct deletion while stopped;
// holderOnly never falls back if the serving holder becomes unavailable.
func (s *vsSet) snapshotDelete(ctx context.Context, node setRunner, v *vsVolume, name string, holderOnly bool) (string, string, string) {
	var stdout string
	var code int
	var err error
	if holderOnly || setAlive(ctx, node, v.PID) {
		body, _ := json.Marshal(map[string]string{"volumeID": v.Name, "name": name})
		// The body, then the HTTP status alone on the last line.
		var out string
		out, _, code, err = node.Run(ctx, fmt.Sprintf("curl -s -m 60 -X POST -H 'Content-Type: application/json' --data %s -w '\\n%%{http_code}' %s",
			shellQuote(string(body)), shellQuote("http://"+v.host().Status+"/chunk/snapshot/delete")))
		if err != nil || code != 0 {
			return "unknown", "", fmt.Sprintf("holder not answering (curl exit %d)", code)
		}
		i := strings.LastIndex(strings.TrimRight(out, "\n"), "\n")
		stdout, code = out[:max(i, 0)], 1
		if strings.TrimSpace(out[i+1:]) == "200" {
			code = 0
		}
	} else {
		cmd := fmt.Sprintf("%s ops chunk snapshot-delete --volume %s --name %s --master %s --chunk-filer %s --chunk-path %s", shellQuote(s.cli()),
			shellQuote(v.Name), shellQuote(name), shellQuote(s.Master), shellQuote(s.Filer), shellQuote(s.ChunkPath))
		stdout, _, code, err = node.Run(ctx, cmd)
		if err != nil {
			return "unknown", "", err.Error()
		}
	}
	r, ecode, d := setChunkAnswer(stdout, code)
	if r == "ok" {
		if v.Deleted == nil {
			v.Deleted = map[string]bool{}
		}
		v.Deleted[name] = true
	}
	return r, ecode, d
}

// layoutVolumeDir is the volume's directory in the filer: <name>-<id8>.
func layoutVolumeDir(name, layoutID string) string {
	if len(layoutID) < 8 {
		return name
	}
	return name + "-" + layoutID[:8]
}

// v3VsObjects reads each volume's objects in the filer (files under its
// directory's pool/, seg/ and root/, through the filer's HTTP listing; the
// HTTP port is the gRPC port minus 10000, SeaweedFS's convention) and, from
// `sw-block ops chunk usage`, its snapshots and the chunks its current image
// names. Counts are recorded as <save_as>_<volume>_<dir>.
//
// mode=record records only (the listing before writes). mode=live waits
// (bound_seconds, 300) until every volume has no snapshot and exactly its live
// set in pool/: the files there equal the image's own chunks (the product's
// cleaning runs after each snapshot delete). More files at the bound is
// refused (OBJECTS LEFT); a failed listing or usage read is unknown.
func v3VsObjects(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	node, s, err := vsBegin(actx, act, "v3_vs_objects")
	if err != nil {
		return nil, err
	}
	mode := optionalParam(act, "mode")
	if mode != "record" && mode != "live" {
		return nil, errors.New("v3_vs_objects: mode is record or live")
	}
	host, gport, ok := strings.Cut(s.Filer, ":")
	gp, perr := strconv.Atoi(gport)
	if !ok || perr != nil || gp <= 10000 {
		return nil, fmt.Errorf("v3_vs_objects: filer %q has no SeaweedFS gRPC port", s.Filer)
	}
	base := fmt.Sprintf("http://%s:%d%s", host, gp-10000, strings.TrimRight(s.ChunkPath, "/"))
	bound := time.Duration(actions.ParseInt(optionalParam(act, "bound_seconds"), 300)) * time.Second
	var mu sync.Mutex
	outs := s.forEach(ctx, s.selectVolumes(act), func(ctx context.Context, v *vsVolume) outcome {
		dir := base + "/" + layoutVolumeDir(v.Name, v.LayoutID)
		end := time.Now().Add(bound)
		for {
			counts := map[string]int{}
			for _, sub := range []string{"pool", "seg", "root"} {
				n, why := countFiles(ctx, node, dir+"/"+sub)
				if why != "" {
					return outcome{Result: "unknown", Detail: why}
				}
				counts[sub] = n
			}
			if act.SaveAs != "" {
				mu.Lock()
				for sub, n := range counts {
					actx.Vars[fmt.Sprintf("%s_%s_%s", act.SaveAs, v.Name, sub)] = strconv.Itoa(n)
				}
				mu.Unlock()
			}
			summary := fmt.Sprintf("pool %d seg %d root %d", counts["pool"], counts["seg"], counts["root"])
			if mode == "record" {
				return outcome{Result: "ok", Detail: summary}
			}
			u, why := chunkUsage(ctx, node, s, v.Name)
			if why != "" {
				return outcome{Result: "unknown", Detail: why}
			}
			if u.Snapshots == 0 && counts["pool"] == u.OwnChunks {
				return outcome{Result: "ok", Detail: summary}
			}
			if time.Now().After(end) {
				return outcome{Result: "refused", Detail: fmt.Sprintf("OBJECTS LEFT after %s: %s; usage snapshots %d own_chunks %d", bound, summary, u.Snapshots, u.OwnChunks)}
			}
			select {
			case <-ctx.Done():
				return outcome{Result: "unknown", Detail: ctx.Err().Error()}
			case <-time.After(2 * time.Second):
			}
		}
	})
	return report(actx, act, "v3_vs_objects "+mode, outs)
}

// vsUsage is the answer of `sw-block ops chunk usage`.
type vsUsage struct {
	Snapshots     int `json:"snapshots"`
	Dependents    int `json:"dependents"`
	OwnChunks     int `json:"own_chunks"`
	ForeignChunks int `json:"foreign_chunks"`
}

func chunkUsage(ctx context.Context, node setRunner, s *vsSet, vol string) (vsUsage, string) {
	var u vsUsage
	stdout, _, code, err := node.Run(ctx, fmt.Sprintf("%s ops chunk usage --volume %s --master %s --chunk-filer %s --chunk-path %s", shellQuote(s.cli()),
		shellQuote(vol), shellQuote(s.Master), shellQuote(s.Filer), shellQuote(s.ChunkPath)))
	if err != nil {
		return u, "usage: " + err.Error()
	}
	if r, d := setChunkOutcome(stdout, code); r != "ok" {
		return u, "usage " + r + ": " + d
	}
	if json.Unmarshal([]byte(strings.TrimSpace(stdout)), &u) != nil {
		return u, "usage answer is not JSON"
	}
	return u, ""
}

// countFiles counts every file below dir through the filer's JSON listing.
func countFiles(ctx context.Context, node setRunner, dir string) (int, string) {
	py := `import json,sys,urllib.request,urllib.parse,urllib.error
def ls(d):
    n,last=0,""
    while True:
        q=urllib.parse.urlencode({"limit":1000,"lastFileName":last})
        try:
            r=json.load(urllib.request.urlopen(urllib.request.Request(d+"/?"+q,headers={"Accept":"application/json"}),timeout=10))
        except urllib.error.HTTPError as e:
            if e.code==404 and not last: return 0
            raise
        es=r.get("Entries") or []
        for e in es:
            p=e["FullPath"]
            n+=ls(d.split("/",3)[0]+"//"+d.split("/",3)[2]+urllib.parse.quote(p)) if e.get("Mode",0)&0o20000000000 else 1
        if not r.get("ShouldDisplayLoadMore") or not es: return n
        last=es[-1]["FullPath"].rsplit("/",1)[1]
print(ls(sys.argv[1]))`
	stdout, stderr, code, err := node.Run(ctx, fmt.Sprintf("python3 -I -c %s %s", shellQuote(py), shellQuote(dir)))
	n, perr := strconv.Atoi(strings.TrimSpace(stdout))
	if err != nil || code != 0 || perr != nil {
		return 0, "listing " + dir + ": " + setFirstLine(stderr)
	}
	return n, ""
}

// v3VsRestart stops one volume's blockvolume by its recorded pid (signal,
// default TERM; KILL for a crash), then starts it again on the same host and
// waits until it serves. Optional: index (1-based, default 1), signal,
// ready_seconds (60).
func v3VsRestart(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	node, s, err := vsBegin(actx, act, "v3_vs_restart")
	if err != nil {
		return nil, err
	}
	i := actions.ParseInt(optionalParam(act, "index"), 1) - 1
	sig := optionalParam(act, "signal")
	if sig == "" {
		sig = "TERM"
	}
	if i < 0 || i >= len(s.Volumes) || (sig != "TERM" && sig != "KILL") {
		return nil, errors.New("v3_vs_restart: index in the set, signal TERM or KILL")
	}
	v := &s.Volumes[i]
	bound := time.Duration(actions.ParseInt(optionalParam(act, "ready_seconds"), 60)) * time.Second
	start := time.Now()
	o := func() outcome {
		if why := setNvmeDisconnect(ctx, node, v.NQN); why != "" {
			return outcome{Result: "unknown", Detail: why}
		}
		if why := stopPID(ctx, node, v.PID, sig, 30*time.Second); why != "" {
			return outcome{Result: "unknown", Detail: why}
		}
		return s.attach(ctx, node, v, 0, bound)
	}()
	o.Volume, o.Dur = v.Name, time.Since(start)
	s.save(actx)
	return report(actx, act, "v3_vs_restart", []outcome{o})
}

// stopPID signals pid and waits until it is gone.
func stopPID(ctx context.Context, node setRunner, pid, sig string, bound time.Duration) string {
	if !regexp.MustCompile(`^[0-9]+$`).MatchString(pid) {
		return "no recorded pid"
	}
	_, _, _, _ = node.Run(ctx, fmt.Sprintf("kill -%s %s 2>/dev/null", sig, pid))
	return setWaitGone(ctx, node, pid, bound)
}

// alive reports whether the recorded pid still runs.
func setAlive(ctx context.Context, node setRunner, pid string) bool {
	if !regexp.MustCompile(`^[0-9]+$`).MatchString(pid) {
		return false
	}
	out, _, _, _ := node.Run(ctx, "kill -0 "+pid+" 2>/dev/null && echo alive")
	return strings.TrimSpace(out) == "alive"
}

func setWaitGone(ctx context.Context, node setRunner, pid string, bound time.Duration) string {
	end := time.Now().Add(bound)
	for time.Now().Before(end) {
		if out, _, _, _ := node.Run(ctx, "kill -0 "+pid+" 2>/dev/null && echo alive"); strings.TrimSpace(out) != "alive" {
			return ""
		}
		time.Sleep(250 * time.Millisecond)
	}
	return fmt.Sprintf("pid %s still running after %s", pid, bound)
}

// v3VsServing checks that every volume serves on its current host at an
// epoch at least the recorded one, within bound_seconds (60): no volume stuck.
func v3VsServing(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	node, s, err := vsBegin(actx, act, "v3_vs_serving")
	if err != nil {
		return nil, err
	}
	bound := time.Duration(actions.ParseInt(optionalParam(act, "bound_seconds"), 60)) * time.Second
	outs := s.forEach(ctx, s.selectVolumes(act), func(ctx context.Context, v *vsVolume) outcome {
		e, why := waitServing(ctx, node, v, max(v.Epoch, 1)-1, bound)
		if why != "" {
			r, d, _ := strings.Cut(why, ": ")
			return outcome{Result: r, Detail: "STUCK " + d}
		}
		v.Epoch = e
		return outcome{Result: "ok"}
	})
	s.save(actx)
	return report(actx, act, "v3_vs_serving", outs)
}

// Planned move answers, as the CLI prints them.
var (
	reRevoke = regexp.MustCompile(`^revocation requested: volume (\S+) holder r1@(\d+) expiry_ns `)
	reMoved  = regexp.MustCompile(`^clean move issued: volume (\S+) request (\S+): r1@(\d+) -> r1@(\d+) on (\S+) \(sealed HEAD gen (\d+), remote LSN (\d+)\)$`)
)

// parseDetach reads the sealed generation of a plain detach: the JSON answer
// on stdout and exactly "sealed HEAD generation: G" on stderr, both naming
// the same generation, for this volume at this epoch.
func setParseDetach(stdout, stderr, vol string, epoch uint64) (uint64, error) {
	var a struct {
		VolumeID  string `json:"volumeID"`
		HeadGen   uint64 `json:"headGen"`
		HeadEpoch uint64 `json:"headEpoch"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(stdout)), &a); err != nil {
		return 0, fmt.Errorf("detach answer is not JSON: %q", setFirstLine(stdout))
	}
	if a.VolumeID != vol || a.HeadGen == 0 || a.HeadEpoch != epoch {
		return 0, fmt.Errorf("detach answer %+v; want %s at epoch %d with a generation", a, vol, epoch)
	}
	if strings.TrimSpace(stderr) != fmt.Sprintf("sealed HEAD generation: %d", a.HeadGen) {
		return 0, fmt.Errorf("detach stderr %q does not state generation %d", setFirstLine(stderr), a.HeadGen)
	}
	return a.HeadGen, nil
}

// showsAck reports whether `ops workspace show` reports the recorded ACK of
// r1 at epoch for generation gen, the generation the source sealed. The ACK
// is the source's own report of its seal, so a later operator write of HEAD
// does not change it.
//
// Valid for this scripted hand-over only: binding steps by a HEAD generation
// holds while nothing else writes HEAD between them, which the product itself
// does not rely on (the master admits a clean move by epoch, holder and
// position). Do not reuse showsAck or parseMoved in a generator.
func showsAck(out string, epoch, gen uint64) bool {
	want := fmt.Sprintf("recorded ACK: r1@%d HEAD generation %d", epoch, gen)
	for _, l := range strings.Split(out, "\n") {
		if strings.TrimRight(l, "\r") == want {
			return true
		}
	}
	return false
}

// parseMoved reads the new epoch from a clean move's first line, bound to the
// volume, its request, the old epoch and the target. The generation it names
// is HEAD's at the move: the sealed one, or a later one when an operator
// write (a snapshot delete, a cleaning) moved HEAD after the stop. So it must
// be at least the sealed generation, and the answer must also equal what
// `ops chunk show` reads of HEAD just before the move (headGen); see showsAck
// for the limits of binding by generation.
func parseMoved(out, vol, request string, epoch, sealedGen, headGen uint64, target string) (uint64, error) {
	first, _, _ := strings.Cut(out, "\n")
	m := reMoved.FindStringSubmatch(strings.TrimRight(first, "\r"))
	if m == nil || m[1] != vol || m[2] != request || m[3] != strconv.FormatUint(epoch, 10) || m[5] != target {
		return 0, fmt.Errorf("clean move answer %q does not confirm %s %s r1@%d -> %s", setFirstLine(out), vol, request, epoch, target)
	}
	g, _ := strconv.ParseUint(m[6], 10, 64)
	if g < sealedGen || g != headGen {
		return 0, fmt.Errorf("clean move names HEAD gen %d; want HEAD's gen %d read before the move, at least the sealed %d", g, headGen, sealedGen)
	}
	e2, _ := strconv.ParseUint(m[4], 10, 64)
	if e2 <= epoch {
		return 0, fmt.Errorf("clean move to epoch %d, not above %d", e2, epoch)
	}
	return e2, nil
}

// headGen reads HEAD's generation with `ops chunk show` (store direct).
func (s *vsSet) headGen(ctx context.Context, node setRunner, vol string) (uint64, string) {
	stdout, _, code, err := node.Run(ctx, fmt.Sprintf("%s ops chunk show --volume %s --master %s --chunk-filer %s --chunk-path %s", shellQuote(s.cli()),
		shellQuote(vol), shellQuote(s.Master), shellQuote(s.Filer), shellQuote(s.ChunkPath)))
	if err != nil {
		return 0, err.Error()
	}
	if r, d := setChunkOutcome(stdout, code); r != "ok" {
		return 0, "show " + r + ": " + d
	}
	var body struct {
		Head *struct {
			Gen uint64 `json:"Gen"`
		} `json:"head"`
	}
	if json.Unmarshal([]byte(strings.TrimSpace(stdout)), &body) != nil || body.Head == nil || body.Head.Gen == 0 {
		return 0, "show answer has no HEAD generation"
	}
	return body.Head.Gen, ""
}

// wsOutcome maps `sw-block ops workspace` exit codes: 0 ok; 1, 2, 5 refused;
// 3 and 4 (and anything else) unknown.
func setWsOutcome(code int) string {
	switch code {
	case 0:
		return "ok"
	case 1, 2, 5:
		return "refused"
	}
	return "unknown"
}

// v3VsMove moves the first n volumes (param first, default 10) to their
// second host with the planned hand-over: disconnect the guest; detach
// --plain; revoke with the sealed generation; wait for the source to exit by
// itself; show until the recorded ACK; move --clean; start on the target and
// connect. The freeze is from the detach to the target serving.
//
// Optional: op_write_snapshot names a snapshot that the FIRST moved volume
// deletes after its ACK and before its move (an operator write of HEAD
// between the stop and the clean move).
func v3VsMove(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	node, s, err := vsBegin(actx, act, "v3_vs_move")
	if err != nil {
		return nil, err
	}
	if optionalParam(act, "first") == "" {
		act.Params["first"] = "10"
	}
	opWrite := optionalParam(act, "op_write_snapshot")
	bound := time.Duration(actions.ParseInt(optionalParam(act, "ready_seconds"), 90)) * time.Second
	sel := s.selectVolumes(act)
	outs := s.forEach(ctx, sel, func(ctx context.Context, v *vsVolume) outcome {
		if v.Moved || v.Cur != 0 {
			return outcome{Result: "refused", Detail: "already moved"}
		}
		if why := setNvmeDisconnect(ctx, node, v.NQN); why != "" {
			return outcome{Result: "unknown", Detail: why}
		}
		start := time.Now()
		src, dst := v.Hosts[0], v.Hosts[1]
		stdout, stderr, code, err := node.Run(ctx, fmt.Sprintf("%s ops chunk detach --plain --volume %s --status-addr %s --timeout 120s", shellQuote(s.cli()), shellQuote(v.Name), shellQuote(src.Status)))
		if err != nil {
			return outcome{Result: "unknown", Detail: err.Error()}
		}
		if r, d := setChunkOutcome(stdout, code); r != "ok" {
			return outcome{Result: r, Detail: "detach: " + d}
		}
		gen, perr := setParseDetach(stdout, stderr, v.Name, v.Epoch)
		if perr != nil {
			return outcome{Result: "unknown", Detail: perr.Error()}
		}
		ws := func(args ...string) (string, string, int, error) {
			return node.Run(ctx, shellQuote(s.cli())+" ops workspace "+strings.Join(quoteAll(append(args, "--master", s.Master, "--volume", v.Name)), " "))
		}
		stdout, stderr, code, err = ws("revoke", "--replica", "r1", "--epoch", strconv.FormatUint(v.Epoch, 10), "--sealed-gen", strconv.FormatUint(gen, 10))
		if err != nil || setWsOutcome(code) != "ok" || !reRevoke.MatchString(stdout) {
			return outcome{Result: wsOutcomeOr(err, code), Detail: "revoke: " + setFirstLine(stdout+" "+stderr)}
		}
		if why := setWaitGone(ctx, node, v.PID, 40*time.Second); why != "" {
			return outcome{Result: "unknown", Detail: "the source did not exit by itself after the revoke: " + why}
		}
		acked := false
		for end := time.Now().Add(30 * time.Second); time.Now().Before(end) && !acked; time.Sleep(500 * time.Millisecond) {
			out, _, c, e := ws("show")
			acked = e == nil && c == 0 && showsAck(out, v.Epoch, gen)
		}
		if !acked {
			return outcome{Result: "unknown", Detail: fmt.Sprintf("no recorded ACK of r1@%d gen %d", v.Epoch, gen)}
		}
		// An operator write of HEAD between the stop and the move: the clean
		// move must still be admitted (MoveAdmission.WitCleanAfterOpWrite).
		if opWrite != "" && v.Name == s.Volumes[sel[0]].Name {
			if r, _, d := s.snapshotDelete(ctx, node, v, opWrite, false); r != "ok" {
				return outcome{Result: r, Detail: "snapshot delete between the stop and the move: " + d}
			}
		}
		hg, why := s.headGen(ctx, node, v.Name)
		if why != "" {
			return outcome{Result: "unknown", Detail: why}
		}
		if opWrite != "" && v.Name == s.Volumes[sel[0]].Name && hg <= gen {
			return outcome{Result: "unknown", Detail: fmt.Sprintf("the snapshot delete did not move HEAD past the sealed gen %d (HEAD gen %d)", gen, hg)}
		}
		req := v.Name + "-move-1"
		stdout, stderr, code, err = ws("move", "--clean", "--replica", "r1", "--epoch", strconv.FormatUint(v.Epoch, 10),
			"--target-host", dst.Server, "--target-data", dst.Data, "--target-ctrl", dst.Ctrl, "--request-id", req)
		if err != nil || setWsOutcome(code) != "ok" {
			return outcome{Result: wsOutcomeOr(err, code), Detail: "move: " + setFirstLine(stdout+" "+stderr)}
		}
		e2, perr := parseMoved(stdout, v.Name, req, v.Epoch, gen, hg, dst.Server)
		if perr != nil {
			return outcome{Result: "unknown", Detail: perr.Error()}
		}
		v.Cur, v.Moved = 1, true
		if o := s.attach(ctx, node, v, e2-1, bound); o.Result != "ok" {
			return outcome{Result: o.Result, Detail: "target: " + o.Detail}
		}
		// The freeze ends when the target serves; the connect after it is the guest's.
		return outcome{Result: "ok", Dur: time.Since(start)}
	})
	s.save(actx)
	return report(actx, act, "v3_vs_move", outs)
}

func wsOutcomeOr(err error, code int) string {
	if err != nil {
		return "unknown"
	}
	return setWsOutcome(code)
}

// v3VsStop disconnects every volume and stops its blockvolume by its
// recorded pid. Always phases call it; it settles all volumes and fails if any
// connection or process remains.
func v3VsStop(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	if actx.Vars[volSetVar] == "" {
		actx.Log("  v3_vs_stop: no volume set was built; nothing to stop")
		return map[string]string{"value": "0"}, nil
	}
	node, s, err := vsBegin(actx, act, "v3_vs_stop")
	if err != nil {
		return nil, err
	}
	outs := s.forEach(ctx, s.selectVolumes(act), func(ctx context.Context, v *vsVolume) outcome {
		_ = setNvmeDisconnect(ctx, node, v.NQN)
		if v.PID != "" {
			if why := stopPID(ctx, node, v.PID, "TERM", 15*time.Second); why != "" {
				if why = stopPID(ctx, node, v.PID, "KILL", 10*time.Second); why != "" {
					return outcome{Result: "unknown", Detail: why}
				}
			}
		}
		if _, why := setDeviceOf(ctx, node, v.NQN, time.Second); why == "" {
			return outcome{Result: "unknown", Detail: "NVMe connection remains"}
		}
		return outcome{Result: "ok"}
	})
	// Independently enumerate the whole run, including daemons whose launch
	// reply was lost before their PID reached the state. Residue is never PASS.
	sum := sha256.Sum256([]byte(s.Root))
	prefix := "nqn.2026-11.io.seaweedfs:vs-" + hex.EncodeToString(sum[:8]) + "-"
	stdout, stderr, code, sweepErr := node.RunRoot(ctx, fmt.Sprintf("python3 -I -c %s %s %s", shellQuote(hostAbsenceSweep), shellQuote(s.Bin+"/blockvolume"), shellQuote(prefix)))
	if sweepErr != nil || code != 0 {
		outs = append(outs, outcome{Volume: "run-sweep", Result: "unknown", Detail: fmt.Sprintf("residue or absence unreadable: %s %s %v", setFirstLine(stdout), setFirstLine(stderr), sweepErr)})
	}
	return report(actx, act, "v3_vs_stop", outs)
}

// This sweep is independent of recorded PIDs and per-volume connection state.
const hostAbsenceSweep = `import os,sys,glob,json
binary,prefix=sys.argv[1:];pids=[];nqns=[]
for p in os.listdir("/proc"):
    if not p.isdigit(): continue
    try:
        if open("/proc/"+p+"/cmdline","rb").read().split(b"\0")[0].decode()==binary: pids.append(p)
    except FileNotFoundError: pass
for path in glob.glob("/sys/class/nvme/nvme*/subsysnqn"):
    try:
        nqn=open(path).read().strip()
        if nqn.startswith(prefix): nqns.append(nqn)
    except FileNotFoundError: pass
print(json.dumps(dict(pids=pids,nqns=nqns)))
sys.exit(1 if pids or nqns else 0)
`

// hostSampler samples the host CPU and this run's blockvolume RSS/fds each
// second. Matching the executable follows replacement PIDs after restarts/moves:
// the holders are the pids the runner registered when it started them (one per
// line in the holders file, read every 5th tick; /proc is never listed), each
// cached with its start time (field 22 of /proc/PID/stat), admitted only when
// the start time read before and after its command matched is the same: a
// listed pid that has exited, or now names another process, is not a holder.
// An unreadable holders file is counted (list_errors) and the last list kept.
// CPU: each tick adds the host's busy and total jiffies; each holder's own
// utime+stime is credited by its change between two ticks of the same identity
// (time before it was first sampled is not counted); the runner pid (5th
// argument, empty when the runner is not on this host) is credited with its
// utime+stime+cutime+cstime change since the start, while it stays the runner. A tick reads only the
// cached holders, crediting a measurement only when the start time read before
// and after it is the cached one; a replaced, vanished or unreadable holder
// makes the tick rescan and resample on the fresh list (counted: rescans); a
// resample that fails again is counted (incomplete_ticks) and a tick that finds
// no holder is counted (empty_ticks), never a silent zero. The RSS/fd maxima are
// complete only when no tick was incomplete (holder_maxima_complete).
// It sets its priority to nice -5 (absolute; recorded, or why not) so a
// saturated host delays it less, and records every tick gap above 1.5 s with
// its wall time (gaps, the first 200) and its longest own read (scan_max_s): a
// gap can then be placed in the run's phases, and told apart from the
// sampler's own cost.
const hostSampler = `import sys,time,os,json
binary,out,stop,holders=sys.argv[1:5]
runner=(sys.argv[5:6] or [""])[0]
try:
    CLK=os.sysconf("SC_CLK_TCK")
except (AttributeError,ValueError,OSError):
    CLK=100
def cpu():
    # user nice system idle iowait irq softirq steal [guest guest_nice]: guest and guest_nice are already inside
    # user and nice, so the capacity is the first eight; steal is time this VM did not get, so it is not busy
    f=([int(x) for x in open("/proc/stat").readline().split()[1:]]+[0]*8)[:8]
    return sum(f),f[3]+f[4],f[7]
def statf(p):
    try:
        s=open("/proc/"+p+"/stat").read()
        f=s[s.rindex(")")+2:].split()
        return f[19],int(f[11])+int(f[12]),int(f[13])+int(f[14])
    except (OSError,ValueError,IndexError):
        return None
def ident(p):
    r=statf(p)
    return r[0] if r else None
def scan():
    global pids
    try:
        lines=[l.split() for l in open(holders)]
    except OSError:
        peak["list_errors"]+=1
        return pids
    listed=[]
    for f in lines:
        if not f: continue
        if len(f)!=2 or not (f[0].isdigit() and f[1].isdigit()):
            peak["list_errors"]+=1; continue
        listed.append((f[0],f[1]))
    found={}
    for p,reg in listed:
        st=ident(p)
        if not st or st!=reg: continue
        try:
            if open("/proc/"+p+"/cmdline","rb").read().split(b"\0")[0].decode()!=binary: continue
        except (OSError,UnicodeError): continue
        if ident(p)==st: found[p]=st
    return found
def measure(cache):
    rss=fds=0; stale=False; jif={}
    for p,st in cache.items():
        if ident(p)!=st: stale=True; continue
        try:
            r=0
            for line in open("/proc/"+p+"/status"):
                if line.startswith("VmRSS:"): r=int(line.split()[1])
            f=len(os.listdir("/proc/"+p+"/fd"))
        except (OSError,UnicodeError): stale=True; continue
        r2=statf(p)
        if not r2 or r2[0]!=st: stale=True; continue
        rss+=r; fds+=f; jif[(p,st)]=r2[1]
    return rss,fds,stale,jif
prev_jif={}; holders_j=0
def account(jif):
    global prev_jif,holders_j
    for k,j in jif.items():
        if k in prev_jif and j>=prev_jif[k]: holders_j+=j-prev_jif[k]
    prev_jif=jif
    peak["holders_cpu_s"]=holders_j/CLK
pids={}; tick=0
def processes():
    global pids
    if tick%5==0: pids=scan()
    rss,fds,stale,jif=measure(pids)
    if stale:
        peak["rescans"]+=1
        pids=scan(); rss,fds,stale,jif=measure(pids)
        if stale: peak["incomplete_ticks"]+=1
    account(jif)
    if not pids: peak["empty_ticks"]+=1
    return rss/1024,fds
start=time.monotonic(); last=start; next_tick=start+1
peak=dict(samples=0,rss_mib=0,open_fds=0,cpu_busy_pct=0,max_gap_s=0,started_unix=time.time(),elapsed_s=0,complete=False,gaps=[],scan_max_s=0,rescans=0,empty_ticks=0,incomplete_ticks=0,list_errors=0,capacity_cpu_s=0,busy_cpu_s=0,holders_cpu_s=0,runner_cpu_s=None,runner_lost=False,sampler_cpu_s=0,steal_cpu_s=0)
try:
    os.nice(-5-os.nice(0)); peak["nice"]=os.nice(0)
except (OSError,AttributeError) as e:
    peak["nice_error"]=str(e)
t0,i0,g0=cpu()
busy_j=cap_j=steal_j=0; rbase=None
if runner:
    r=statf(runner)
    if r: rbase=(r[0],r[1]+r[2]); peak["runner_cpu_s"]=0.0
    else: peak["runner_lost"]=True
ot=os.times(); own0=ot[0]+ot[1]
open(out+".ready","x").close()
end=start+7200
while True:
    time.sleep(max(0,next_tick-time.monotonic()))
    s0=time.monotonic()
    t1,i1,g1=cpu();rss,fds=processes()
    now=time.monotonic(); next_tick+=1; tick+=1
    peak["scan_max_s"]=max(peak["scan_max_s"],now-s0)
    if now-last>1.5 and len(peak["gaps"])<200: peak["gaps"].append([round(time.time(),3),round(now-last,3)])
    peak["max_gap_s"]=max(peak["max_gap_s"],now-last);last=now
    peak["elapsed_s"]=now-start
    peak["stopped_unix"]=time.time()
    peak["complete"]=os.path.exists(stop)
    peak["samples"]+=1
    peak["rss_mib"]=max(peak["rss_mib"],rss)
    peak["open_fds"]=max(peak["open_fds"],fds)
    peak["cpu_busy_pct"]=max(peak["cpu_busy_pct"],100*((t1-t0)-(i1-i0)-(g1-g0))/max(1,t1-t0))
    busy_j+=(t1-t0)-(i1-i0)-(g1-g0); cap_j+=t1-t0; steal_j+=g1-g0
    peak["busy_cpu_s"]=busy_j/CLK; peak["capacity_cpu_s"]=cap_j/CLK; peak["steal_cpu_s"]=steal_j/CLK
    if rbase:
        r=statf(runner)
        if r and r[0]==rbase[0]: peak["runner_cpu_s"]=(r[1]+r[2]-rbase[1])/CLK
        else: peak["runner_lost"]=True; rbase=None
    ot=os.times(); peak["sampler_cpu_s"]=ot[0]+ot[1]-own0
    with open(out+".tmp","w") as f: json.dump(peak,f)
    os.replace(out+".tmp",out)
    t0,i0,g0=t1,i1,g1
    if peak["complete"] or now>=end: break
open(out+".done","x").close()
`

type hostPeak struct {
	Samples int     `json:"samples"`
	RSS     float64 `json:"rss_mib"`
	FDs     int     `json:"open_fds"`
	CPU     float64 `json:"cpu_busy_pct"`
	MaxGap  float64 `json:"max_gap_s"`
	// Gaps are the tick gaps above 1.5 s, each [wall unix time, seconds]; ScanMax is
	// the sampler's longest own read; Nice is its priority (NiceError why not).
	Gaps      [][2]float64 `json:"gaps"`
	ScanMax   float64      `json:"scan_max_s"`
	Nice      *int         `json:"nice"`
	NiceError string       `json:"nice_error"`
	// Rescans counts ticks whose cached holders were replaced, gone or unreadable
	// (resampled on a fresh scan); EmptyTicks counts ticks that found no holder.
	Rescans         int `json:"rescans"`
	EmptyTicks      int `json:"empty_ticks"`
	IncompleteTicks int `json:"incomplete_ticks"`
	ListErrors      int `json:"list_errors"`
	// CPU attribution over the window, in CPU-seconds (jiffies / CLK_TCK): the host's
	// capacity and busy time (/proc/stat), the listed holders' own time while sampled,
	// the runner process tree's (itself plus its reaped children, only when the runner
	// is on the sampled host; nil otherwise), and the sampler's own. RunnerLost: the
	// runner pid stopped being the runner (its value is the last one read).
	CapacityCPU float64  `json:"capacity_cpu_s"`
	BusyCPU     float64  `json:"busy_cpu_s"`
	HoldersCPU  float64  `json:"holders_cpu_s"`
	RunnerCPU   *float64 `json:"runner_cpu_s"`
	RunnerLost  bool     `json:"runner_lost"`
	SamplerCPU  float64  `json:"sampler_cpu_s"`
	StealCPU    float64  `json:"steal_cpu_s"`
	Elapsed     float64  `json:"elapsed_s"`
	Complete    bool     `json:"complete"`
}

// attribution reports where the host's busy CPU went. "other" is busy time not attributed to the holders, the
// runner tree or the sampler (the kernel's own threads, other processes, and the runner's work when the runner is
// not on the sampled host). Informational: it does not decide the host check.
func (p hostPeak) attribution() map[string]string {
	f := func(x float64) string { return fmt.Sprintf("%.2f", x) }
	other := p.BusyCPU - p.HoldersCPU - p.SamplerCPU
	runner := "absent (the runner is not on the sampled host)"
	if p.RunnerCPU != nil {
		other -= *p.RunnerCPU
		runner = f(*p.RunnerCPU)
		if p.RunnerLost {
			runner += " (lost: the runner pid stopped being the runner)"
		}
	} else if p.RunnerLost {
		// the runner is on the host but its pid could not be read even once: unknown, never "absent"
		runner = "lost (the on-host runner's pid could not be read)"
	}
	share := "n/a"
	if p.BusyCPU > 0 {
		share = fmt.Sprintf("%.1f", 100*p.HoldersCPU/p.BusyCPU)
	}
	return map[string]string{"capacity_cpu_s": f(p.CapacityCPU), "busy_cpu_s": f(p.BusyCPU), "holders_cpu_s": f(p.HoldersCPU),
		"runner_cpu_s": runner, "runner_lost": strconv.FormatBool(p.RunnerLost), "sampler_cpu_s": f(p.SamplerCPU),
		"steal_cpu_s": f(p.StealCPU), "other_cpu_s": f(other), "holders_share_pct": share}
}

func (p hostPeak) valid() bool {
	return p.Samples >= 1 && p.Complete && p.MaxGap > 0 && p.MaxGap <= 2 && p.Elapsed > 0 && float64(p.Samples) >= math.Floor(p.Elapsed)-1 && p.RSS >= 0 && p.FDs >= 0 && p.CPU >= 0 && p.CPU <= 100
}

// hostSamplerStartCmd starts the host sampler on the node, after creating its (possibly empty) holder registry: the
// time before the first attach is an empty list, not a list error.
func hostSamplerStartCmd(s *vsSet, path, stop, runnerPID string) string {
	cmd := fmt.Sprintf("mkdir -p %s; test ! -e %s || exit 2\ntouch %s\nprintf %%s %s > %s\nsetsid python3 -I %s %s %s %s %s %s > %s 2>&1 < /dev/null &\n", shellQuote(s.Root), shellQuote(path+".py"), shellQuote(s.holdersFile()), shellQuote(hostSampler), shellQuote(path+".py"), shellQuote(path+".py"), shellQuote(s.Bin+"/blockvolume"), shellQuote(path), shellQuote(stop), shellQuote(s.holdersFile()), shellQuote(runnerPID), shellQuote(path+".log"))
	return cmd + fmt.Sprintf("for i in $(seq 1 50); do [ -e %s ] && exit 0; sleep 0.1; done; echo 'sampler did not start' >&2; exit 1", shellQuote(path+".ready"))
}

// hostResult is the action's public result from the sampler's maxima. A registry the sampler could not read
// (list_errors) leaves the holder coverage unknown, so the maxima are complete only without it.
func hostResult(peak hostPeak) map[string]string {
	return map[string]string{"value": strconv.Itoa(peak.Samples), "samples": strconv.Itoa(peak.Samples), "max_gap_s": fmt.Sprintf("%.3f", peak.MaxGap), "rss_mib": fmt.Sprintf("%.1f", peak.RSS), "open_fds": strconv.Itoa(peak.FDs), "cpu_busy_pct": fmt.Sprintf("%.1f", peak.CPU),
		"rescans": strconv.Itoa(peak.Rescans), "empty_ticks": strconv.Itoa(peak.EmptyTicks), "incomplete_ticks": strconv.Itoa(peak.IncompleteTicks),
		"list_errors":            strconv.Itoa(peak.ListErrors),
		"holder_maxima_complete": strconv.FormatBool(peak.IncompleteTicks == 0 && peak.ListErrors == 0)}
}

// v3VsHost brackets every IO phase with start/stop. The stop reports maxima,
// not an observation presented as a peak. Cleanup also stops a partial run.
func v3VsHost(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	node, s, err := vsBegin(actx, act, "v3_vs_host")
	if err != nil {
		return nil, err
	}
	path := s.Root + "/host-samples.json"
	stop := path + ".stop"
	mode := optionalParam(act, "mode")
	var cmd string
	switch mode {
	case "start":
		cmd = hostSamplerStartCmd(s, path, stop, runnerPIDOn(node))
	case "stop", "cleanup":
		cmd = fmt.Sprintf("[ -e %s ] || exit 0\ntouch %s\nfor i in $(seq 1 50); do [ -e %s ] && { cat %s; exit 0; }; sleep 0.1; done\necho 'sampler did not stop' >&2; exit 1", shellQuote(path+".py"), shellQuote(stop), shellQuote(path+".done"), shellQuote(path))
	default:
		return nil, fmt.Errorf("v3_vs_host: mode must be start, stop or cleanup")
	}
	stdout, stderr, code, err := node.RunRoot(ctx, cmd)
	if err != nil || code != 0 {
		return nil, fmt.Errorf("v3_vs_host %s: exit %d %s %v", mode, code, setFirstLine(stderr), err)
	}
	if mode == "start" || mode == "cleanup" {
		return map[string]string{"value": mode}, nil
	}
	var peak hostPeak
	if err := json.Unmarshal([]byte(stdout), &peak); err != nil || !peak.valid() {
		return nil, fmt.Errorf("v3_vs_host: missing/invalid samples: %s", setFirstLine(stdout))
	}
	res := hostResult(peak)
	for k, v := range peak.attribution() {
		res[k] = v
	}
	if act.SaveAs != "" {
		for k, v := range res {
			if k != "value" {
				actx.Vars[act.SaveAs+"_"+k] = v
			}
		}
	}
	actx.Log("  v3_vs_host maxima: samples=%s max_gap=%ss RSS=%s MiB fds=%s CPU=%s%% (holder maxima complete: %s; incomplete ticks %s, list errors %s, empty %s, rescans %s; gaps over 1.5 s: %v)",
		res["samples"], res["max_gap_s"], res["rss_mib"], res["open_fds"], res["cpu_busy_pct"], res["holder_maxima_complete"], res["incomplete_ticks"], res["list_errors"], res["empty_ticks"], res["rescans"], peak.Gaps)
	actx.Log("  v3_vs_host CPU-seconds: busy=%s of %s (steal %s apart); holders=%s runner=%s sampler=%s other=%s (holders %s%% of busy)",
		res["busy_cpu_s"], res["capacity_cpu_s"], res["steal_cpu_s"], res["holders_cpu_s"], res["runner_cpu_s"], res["sampler_cpu_s"], res["other_cpu_s"], res["holders_share_pct"])
	return res, nil
}
