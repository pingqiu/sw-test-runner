package v3block

// v3_vs_snapattach: a snapshot with an attachment (the platform's
// memory file) on the first volume of the set, through the holder's status
// listener (POST/GET /chunk/snapshot/attached, POST/GET
// /chunk/snapshot/attachment). The holder runs with
// --chunk-snapshot-attachments and --chunk-snapshot-attachment-dir (v3_vs_spec
// holder_extra_args).
//
// The guest is stamped-writer.py: stamped O_DIRECT writes over a working set
// of the volume, journaled as intent and completion, so the image at a pause
// is known up to the writes in flight. A pause is SIGSTOP to the writer and a
// wait until the device's inflight count is 0; resume is SIGCONT.
//
// Modes (one action call each):
//
//	setup    writer on; S0 with M0; three calibration snapshots (memory dump
//	         time, hand-over to the attachment object, hand-over to the
//	         record); the calibration snapshots are deleted (the cleaning
//	         runs) and att/ must hold S0's object alone.
//	selftest each detector seen failing on an injected fault: a removed
//	         attachment object fails (b), a corrupted block of a restored
//	         working set fails (c), a stray att/ object with no cleaning
//	         fails (e). The selftest passes only when all three failed.
//	p10      trials x windows: pause, S_k with M_k, resume, kill -9 of the
//	         holder (its owned pid) at a delay drawn in the window, restart,
//	         then the checks; one row per trial (results/p10.jsonl and .csv).
//	         Any (b)-(d) or settle failure stops the trials.
//	p8       one cell: log_bytes written past the working set, then count
//	         attached snapshots; one row per snapshot (results/p8.jsonl, .csv).
//	stop     teardown: the writer stopped by its owned pid (no state: nothing).
//
// p10 trials=0 and p8 count=0 skip the step (one scenario, two volume sizes).
//
// Claim scope (stated in every row): images are compared on the writer's
// working set ("the written set of every named snapshot reads back"), not the
// whole volume.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/actions"
	"github.com/pingqiu/sw-test-runner/declared"
)

const sdStateVar = "v3sd"

// sdState is what the modes share (saved in the run's vars).
type sdState struct {
	Work      string            `json:"work"`   // the run's directory (journal, expectations, results)
	AttDir    string            `json:"att"`    // the holder's attachment directory
	Writer    string            `json:"writer"` // stamped-writer.py
	Seed      string            `json:"seed"`
	LBAs      int               `json:"lbas"`
	MemBytes  int64             `json:"mem_bytes"`
	WriterPID string            `json:"writer_pid,omitempty"`
	WriterSt  string            `json:"writer_start,omitempty"`
	Att       map[string]string `json:"att_sha"` // snapshot name -> the sha256 of the file handed over
	H         map[string]uint64 `json:"h"`       // snapshot name -> H from its answer
	S0        string            `json:"s0"`
	SpareNext int               `json:"spare_next"`
	// Calibration (ms): memory dump, hand-over to the att/ object, hand-over to the record.
	DumpMs, AttMs, RecMs float64
	Trials               int `json:"trials"`
}

func loadSD(actx *tr.ActionContext) (*sdState, error) {
	raw := actx.Vars[sdStateVar]
	if raw == "" {
		return nil, errors.New("no snapshot-attachment state: run v3_vs_snapattach mode=setup first")
	}
	var st sdState
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		return nil, fmt.Errorf("snapshot-attachment state: %w", err)
	}
	return &st, nil
}

func (st *sdState) save(actx *tr.ActionContext) {
	b, _ := json.Marshal(st)
	actx.Vars[sdStateVar] = string(b)
}

// sdRun is one action call's context.
type sdRun struct {
	ctx  context.Context
	node setRunner
	s    *vsSet
	v    *vsVolume
	st   *sdState
	dev  string
}

func v3VsSnapattach(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	if requireParam(act, actx, "mode") == "stop" && actx.Vars[sdStateVar] == "" {
		return map[string]string{"value": "0"}, nil // setup never ran: no writer
	}
	node, s, err := vsBegin(actx, act, "v3_vs_snapattach")
	if err != nil {
		return nil, err
	}
	if len(s.Volumes) == 0 {
		return nil, errors.New("v3_vs_snapattach: the set has no volume")
	}
	mode := requireParam(act, actx, "mode")
	r := &sdRun{ctx: ctx, node: node, s: s, v: &s.Volumes[0]}
	defer s.save(actx)
	if mode == "setup" {
		st := &sdState{Work: requireParam(act, actx, "work"), AttDir: requireParam(act, actx, "att_dir"), Writer: requireParam(act, actx, "writer"),
			Seed: optionalParam(act, "seed"), LBAs: actions.ParseInt(optionalParam(act, "lbas"), 4096),
			MemBytes: int64(actions.ParseInt(optionalParam(act, "mem_bytes"), 64<<20)), Att: map[string]string{}, H: map[string]uint64{}}
		if st.Work == "" || st.AttDir == "" || st.Writer == "" || !path.IsAbs(st.Work) || !path.IsAbs(st.AttDir) {
			return nil, errors.New("v3_vs_snapattach setup: absolute work and att_dir, and writer, are required")
		}
		if st.Seed == "" {
			st.Seed = strconv.FormatInt(time.Now().UnixNano(), 36)
		}
		if st.LBAs < 16 || uint64(st.LBAs)*4096 > s.SizeBytes/2 {
			return nil, fmt.Errorf("v3_vs_snapattach setup: lbas %d (16 .. half the volume)", st.LBAs)
		}
		r.st = st
		defer st.save(actx)
		return r.setup(actx)
	}
	st, err := loadSD(actx)
	if err != nil {
		return nil, err
	}
	r.st = st
	defer st.save(actx)
	if mode == "stop" {
		if why := r.writerStop(); why != "" {
			return nil, errors.New("v3_vs_snapattach stop: writer " + why)
		}
		return map[string]string{"value": "1"}, nil
	}
	if r.dev, err = r.device(); err != nil {
		return nil, err
	}
	switch mode {
	case "selftest":
		return r.selftest(actx)
	case "p10":
		return r.p10(actx, act)
	case "p8":
		return r.p8(actx, act)
	}
	return nil, fmt.Errorf("v3_vs_snapattach: mode %q (setup, selftest, p10, p8)", mode)
}

// --- the HTTP surface -------------------------------------------------------

func (r *sdRun) url(p string) string { return "http://" + r.v.host().Status + p }

// call runs curl for one request; it returns the status, the body and the
// client's total time.
func (r *sdRun) call(method, p, body string, maxS int) (int, string, time.Duration, error) {
	cmd := fmt.Sprintf("curl -s -m %d -X %s -w '\\n%%{http_code} %%{time_total}' %s", maxS, method, shellQuote(r.url(p)))
	if body != "" {
		cmd = fmt.Sprintf("curl -s -m %d -X %s -H 'Content-Type: application/json' --data-binary %s -w '\\n%%{http_code} %%{time_total}' %s",
			maxS, method, shellQuote(body), shellQuote(r.url(p)))
	}
	out, stderr, code, err := r.node.Run(r.ctx, cmd)
	if err != nil {
		return 0, "", 0, err
	}
	return parseCurlTail(out, code, stderr)
}

// parseCurlTail splits curl's body from the trailing "<status> <seconds>".
func parseCurlTail(out string, code int, stderr string) (int, string, time.Duration, error) {
	i := strings.LastIndexByte(out, '\n')
	if code != 0 || i < 0 {
		return 0, "", 0, fmt.Errorf("curl exit %d %s", code, setFirstLine(stderr))
	}
	f := strings.Fields(out[i+1:])
	if len(f) != 2 {
		return 0, "", 0, fmt.Errorf("curl tail %q", out[i+1:])
	}
	status, err1 := strconv.Atoi(f[0])
	secs, err2 := strconv.ParseFloat(f[1], 64)
	if err1 != nil || err2 != nil {
		return 0, "", 0, fmt.Errorf("curl tail %q", out[i+1:])
	}
	return status, out[:i], time.Duration(secs * float64(time.Second)), nil
}

type sdAnswer struct {
	Token   string `json:"token"`
	H       uint64 `json:"h"`
	State   string `json:"state"`
	Code    string `json:"code"`
	Message string `json:"message"`
	CutLSN  uint64 `json:"cutLSN"`
}

// snapshot starts an attached snapshot; the duration is the client's time to the answer.
func (r *sdRun) snapshot(name string) (sdAnswer, time.Duration, error) {
	body, _ := json.Marshal(map[string]any{"volumeID": r.v.Name, "name": name, "waitMs": 60000})
	status, out, d, err := r.call("POST", "/chunk/snapshot/attached", string(body), 70)
	var a sdAnswer
	if err != nil {
		return a, d, err
	}
	if status != 200 || json.Unmarshal([]byte(out), &a) != nil || a.Token == "" {
		return a, d, fmt.Errorf("attached %s: %d %s", name, status, setFirstLine(out))
	}
	return a, d, nil
}

func (r *sdRun) handOver(token, file string) (time.Duration, error) {
	body, _ := json.Marshal(map[string]any{"volumeID": r.v.Name, "token": token, "path": file})
	status, out, d, err := r.call("POST", "/chunk/snapshot/attachment", string(body), 30)
	if err != nil {
		return d, err
	}
	if status != 200 {
		return d, fmt.Errorf("hand-over: %d %s", status, setFirstLine(out))
	}
	return d, nil
}

// status reads the run by token: the HTTP status and the answer.
func (r *sdRun) status(token string) (int, sdAnswer, error) {
	status, out, _, err := r.call("GET", "/chunk/snapshot/attached?volumeID="+r.v.Name+"&token="+token, "", 10)
	var a sdAnswer
	if err == nil && status == 200 {
		_ = json.Unmarshal([]byte(out), &a)
	}
	return status, a, err
}

// await polls the run until it is no longer running.
func (r *sdRun) await(token string, bound time.Duration) (sdAnswer, error) {
	for end := time.Now().Add(bound); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		status, a, err := r.status(token)
		if err != nil {
			return a, err
		}
		if status != 200 {
			return a, fmt.Errorf("status by token: %d", status)
		}
		if a.State != "running" {
			return a, nil
		}
	}
	return sdAnswer{}, fmt.Errorf("still running after %s", bound)
}

type sdListed struct {
	Name   string `json:"name"`
	CutLSN uint64 `json:"cutLSN"`
	State  string `json:"state"`
}

// list reads every snapshot of the volume (pages of 1000).
func (r *sdRun) list() ([]sdListed, error) {
	var all []sdListed
	after := ""
	for i := 0; i < 100; i++ {
		status, out, _, err := r.call("GET", "/chunk/snapshots?volume="+r.v.Name+"&limit=1000&startAfter="+after, "", 10)
		if err != nil {
			return nil, err
		}
		var b struct {
			Snapshots []sdListed `json:"snapshots"`
			Next      string     `json:"next"`
		}
		if status != 200 || json.Unmarshal([]byte(out), &b) != nil {
			return nil, fmt.Errorf("snapshot list: %d %s", status, setFirstLine(out))
		}
		all = append(all, b.Snapshots...)
		if b.Next == "" {
			return all, nil
		}
		after = b.Next
	}
	return nil, errors.New("snapshot list: more than 100 pages")
}

func (r *sdRun) deleteSnapshot(name string) error {
	body, _ := json.Marshal(map[string]any{"volumeID": r.v.Name, "name": name})
	status, out, _, err := r.call("POST", "/chunk/snapshot/delete", string(body), 60)
	if err != nil {
		return err
	}
	if status != 200 {
		return fmt.Errorf("delete %s: %d %s", name, status, setFirstLine(out))
	}
	return nil
}

// plainSnapshot takes a snapshot without an attachment (POST /chunk/snapshot).
func (r *sdRun) plainSnapshot(name string) error {
	body, _ := json.Marshal(map[string]any{"volumeID": r.v.Name, "name": name})
	status, out, _, err := r.call("POST", "/chunk/snapshot", string(body), 60)
	if err != nil {
		return err
	}
	if status != 200 {
		return fmt.Errorf("snapshot %s: %d %s", name, status, setFirstLine(out))
	}
	return nil
}

// fetchAttachment reads a snapshot's attachment: the HTTP status, the sha256
// of the body, and the record's hash from the header.
func (r *sdRun) fetchAttachment(name string) (int, string, string, error) {
	hdr := path.Join(r.st.Work, "att-get.hdr")
	cmd := fmt.Sprintf("curl -s -m 600 -D %s -o - %s | sha256sum | cut -c1-64; awk 'NR==1{print $2} tolower($1)==\"x-attachment-sha256:\"{print $2}' %s | tr -d '\\r'",
		shellQuote(hdr), shellQuote(r.url("/chunk/snapshot/attachment?volumeID="+r.v.Name+"&name="+name)), shellQuote(hdr))
	out, stderr, code, err := r.node.Run(r.ctx, cmd)
	if err != nil || code != 0 {
		return 0, "", "", fmt.Errorf("attachment get %s: code %d %s %v", name, code, setFirstLine(stderr), err)
	}
	f := strings.Fields(out)
	if len(f) < 2 {
		return 0, "", "", fmt.Errorf("attachment get %s: %q", name, out)
	}
	status, _ := strconv.Atoi(f[1])
	rec := ""
	if len(f) > 2 {
		rec = f[2]
	}
	return status, f[0], rec, nil
}

// --- the filer's att/ ------------------------------------------------------

func (r *sdRun) attURL() (string, error) {
	host, gport, ok := strings.Cut(r.s.Filer, ":")
	gp, err := strconv.Atoi(gport)
	if !ok || err != nil || gp <= 10000 {
		return "", fmt.Errorf("filer %q: host:grpc-port", r.s.Filer)
	}
	// the volume's directory is named by its layout (v3_vs_objects reads the same)
	return fmt.Sprintf("http://%s:%d%s/%s/att", host, gp-10000, strings.TrimRight(r.s.ChunkPath, "/"), layoutVolumeDir(r.v.Name, r.v.LayoutID)), nil
}

// attCount counts the volume's att/ objects.
func (r *sdRun) attCount() (int, error) {
	u, err := r.attURL()
	if err != nil {
		return 0, err
	}
	n, why := countFiles(r.ctx, r.node, u)
	if why != "" {
		return 0, errors.New(why)
	}
	return n, nil
}

// attNames lists the names directly under att/.
func (r *sdRun) attNames() ([]string, error) {
	u, err := r.attURL()
	if err != nil {
		return nil, err
	}
	py := `import json,sys,urllib.request,urllib.error
try:
    r=json.load(urllib.request.urlopen(urllib.request.Request(sys.argv[1]+"/?limit=10000",headers={"Accept":"application/json"}),timeout=10))
except urllib.error.HTTPError as e:
    if e.code==404: sys.exit(0)
    raise
for e in r.get("Entries") or []:
    print(e["FullPath"].rsplit("/",1)[1])`
	out, stderr, code, err := r.node.Run(r.ctx, fmt.Sprintf("python3 -I -c %s %s", shellQuote(py), shellQuote(u)))
	if err != nil || code != 0 {
		return nil, fmt.Errorf("att listing: %s", setFirstLine(stderr))
	}
	return strings.Fields(out), nil
}

// --- the writer and the pause ----------------------------------------------

func (r *sdRun) device() (string, error) {
	dev, why := setDeviceOf(r.ctx, r.node, r.v.NQN, 20*time.Second)
	if why != "" {
		return "", errors.New(why)
	}
	return dev, nil
}

func (r *sdRun) journal() string { return path.Join(r.st.Work, "writer.journal") }

func (r *sdRun) writerStart() error {
	cmd := fmt.Sprintf("setsid python3 -I %s run %s %s %s %d >>%s 2>&1 </dev/null & echo $!", shellQuote(r.st.Writer), shellQuote(r.dev),
		shellQuote(r.journal()), shellQuote(r.st.Seed), r.st.LBAs, shellQuote(path.Join(r.st.Work, "writer.log")))
	out, stderr, code, err := r.node.RunRoot(r.ctx, cmd)
	pid := strings.TrimSpace(out)
	if err != nil || code != 0 || !regexp.MustCompile(`^[0-9]+$`).MatchString(pid) {
		return fmt.Errorf("writer start: code %d %s %v", code, setFirstLine(stderr), err)
	}
	start := ownedStart(r.ctx, r.node, pid)
	if start == "" {
		return fmt.Errorf("writer %s exited at once (see writer.log)", pid)
	}
	r.st.WriterPID, r.st.WriterSt = pid, start
	time.Sleep(300 * time.Millisecond) // a first few writes
	return nil
}

func (r *sdRun) writerSignal(sig string) error {
	if r.st.WriterPID == "" {
		return errors.New("no writer")
	}
	out, _, code, err := r.node.RunRoot(r.ctx, declared.SignalCmd("/proc", r.st.WriterPID, r.st.WriterSt, sig))
	if err != nil || code != 0 || !strings.HasPrefix(strings.TrimSpace(out), "sent") {
		return fmt.Errorf("writer %s: %s not sent (%q code %d %v)", r.st.WriterPID, sig, strings.TrimSpace(out), code, err)
	}
	return nil
}

func (r *sdRun) writerStop() string {
	if r.st.WriterPID == "" {
		return ""
	}
	why := stopOwned(r.ctx, r.node, r.st.WriterPID, r.st.WriterSt, 10*time.Second)
	if why == "" {
		r.st.WriterPID, r.st.WriterSt = "", ""
	}
	return why
}

// pause stops the writer and waits until the device has nothing in flight.
func (r *sdRun) pause() error {
	if err := r.writerSignal("STOP"); err != nil {
		return err
	}
	f := "/sys/block/" + path.Base(r.dev) + "/inflight"
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		out, _, _, _ := r.node.Run(r.ctx, "cat "+shellQuote(f))
		if f := strings.Fields(out); len(f) == 2 && f[0] == "0" && f[1] == "0" {
			return nil
		}
	}
	return errors.New("device inflight not 0 within 10 s of SIGSTOP")
}

func (r *sdRun) resume() error { return r.writerSignal("CONT") }

// expectAt writes the expected image at this pause to a file and returns its path.
func (r *sdRun) expectAt(name string) (string, error) {
	p := path.Join(r.st.Work, "expect-"+name+".json")
	cmd := fmt.Sprintf("python3 -I %s expect %s %d > %s", shellQuote(r.st.Writer), shellQuote(r.journal()), r.st.LBAs, shellQuote(p))
	if _, stderr, code, err := r.node.RunRoot(r.ctx, cmd); err != nil || code != 0 {
		return "", fmt.Errorf("expect %s: %s", name, setFirstLine(stderr))
	}
	return p, nil
}

// sdVerify is the writer's verify/settle row.
type sdVerify struct {
	OK              bool  `json:"ok"`
	BlocksCompared  int   `json:"blocks_compared"`
	Pending         int   `json:"pending"`
	PendingAhead    int   `json:"pending_ahead"`
	PendingLanded   int   `json:"pending_landed"`
	Mismatched      []int `json:"mismatched"`
	MismatchedCount int   `json:"mismatched_count"`
	ReadErrors      int   `json:"read_errors"`
}

func (r *sdRun) writerVerb(args string) (sdVerify, error) {
	out, stderr, code, err := r.node.RunRoot(r.ctx, fmt.Sprintf("python3 -I %s %s", shellQuote(r.st.Writer), args))
	var v sdVerify
	if err != nil || json.Unmarshal([]byte(strings.TrimSpace(lastLine(out))), &v) != nil || (code != 0 && code != 1) {
		return v, fmt.Errorf("writer %s: code %d %s %v", strings.Fields(args)[0], code, setFirstLine(stderr), err)
	}
	return v, nil
}

// memory writes a fresh memory file of n random bytes while the guest is
// paused, and returns its path and sha256.
func (r *sdRun) memory(name string, n int64) (string, string, time.Duration, error) {
	p := path.Join(r.st.AttDir, name+".mem")
	start := time.Now()
	cmd := fmt.Sprintf("head -c %d /dev/urandom > %s && sha256sum %s | cut -c1-64", n, shellQuote(p), shellQuote(p))
	out, stderr, code, err := r.node.RunRoot(r.ctx, cmd)
	d := time.Since(start)
	sum := strings.TrimSpace(out)
	if err != nil || code != 0 || len(sum) != 64 {
		return "", "", d, fmt.Errorf("memory %s: %s", name, setFirstLine(stderr))
	}
	return p, sum, d, nil
}

// removeMemory removes a memory file once its snapshot has ended (or the
// holder that read it is gone).
func (r *sdRun) removeMemory(file string) {
	_, _, _, _ = r.node.RunRoot(r.ctx, "rm -f -- "+shellQuote(file))
}

// --- the holder ------------------------------------------------------------

// killHolder sends KILL to the holder's owned pid and waits until it is gone.
func (r *sdRun) killHolder() error {
	out, _, code, err := r.node.RunRoot(r.ctx, declared.SignalCmd("/proc", r.v.PID, r.v.PIDStart, "KILL"))
	if err != nil || code != 0 || !strings.HasPrefix(strings.TrimSpace(out), "sent") {
		return fmt.Errorf("holder %s: KILL not sent (%q code %d %v)", r.v.PID, strings.TrimSpace(out), code, err)
	}
	if why := setWaitGone(r.ctx, r.node, r.v.PID, 15*time.Second); why != "" {
		return errors.New(why)
	}
	return nil
}

// restart disconnects the kernel host, stops the writer and starts the
// holder again on the same store (the set's own attach, which reconnects).
func (r *sdRun) restart() error {
	if why := setNvmeDisconnect(r.ctx, r.node, r.v.NQN); why != "" {
		return errors.New(why)
	}
	if why := r.writerStop(); why != "" {
		return errors.New("writer: " + why)
	}
	if o := r.s.attach(r.ctx, r.node, r.v, 0, 120*time.Second); o.Result != "ok" {
		return fmt.Errorf("restart: %s %s", o.Result, o.Detail)
	}
	dev, err := r.device()
	r.dev = dev
	return err
}

// restoreVerify restores snapshot name into the next spare, attaches it,
// verifies its working set against expect, and stops the spare.
func (r *sdRun) restoreVerify(name, expect string, corrupt bool) (sdVerify, error) {
	var v sdVerify
	if r.st.SpareNext >= len(r.s.Spares) {
		return v, errors.New("no spare left")
	}
	t := &r.s.Spares[r.st.SpareNext]
	r.st.SpareNext++
	cmd := fmt.Sprintf("%s ops chunk restore --source %s --snapshot %s --target %s --master %s --request-id %s", shellQuote(r.s.cli()),
		shellQuote(r.v.Name), shellQuote(name), shellQuote(t.Name), shellQuote(r.s.Master), shellQuote("restore-"+t.Name))
	out, _, code, err := r.node.Run(r.ctx, cmd)
	if err != nil {
		return v, err
	}
	if res, det := setChunkOutcome(out, code); res != "ok" {
		return v, fmt.Errorf("restore %s: %s %s", name, res, det)
	}
	stdout, _, code, err := r.node.Run(r.ctx, fmt.Sprintf("%s resolve --master %s --volume %s", shellQuote(r.s.v3ctl()), shellQuote(r.s.Master), shellQuote(t.Name)))
	if err != nil {
		return v, err
	}
	a, res := parseV3ctl(stdout, code, t.Name)
	if res != "ok" {
		return v, fmt.Errorf("resolve %s: %s %s", t.Name, res, a.Error)
	}
	t.LayoutID = a.LayoutID
	o := r.s.attach(r.ctx, r.node, t, 0, 90*time.Second)
	defer r.stopSpare(t)
	if o.Result != "ok" {
		return v, fmt.Errorf("attach %s: %s %s", t.Name, o.Result, o.Detail)
	}
	dev, why := setDeviceOf(r.ctx, r.node, t.NQN, 10*time.Second)
	if why != "" {
		return v, errors.New(why)
	}
	if corrupt { // the selftest: one block of the expected set overwritten
		lba, err := r.firstExpected(expect)
		if err != nil {
			return v, err
		}
		if _, stderr, code, err := r.node.RunRoot(r.ctx, fmt.Sprintf("head -c 4096 /dev/urandom | dd of=%s bs=4096 seek=%d count=1 oflag=direct conv=notrunc status=none", shellQuote(dev), lba)); err != nil || code != 0 {
			return v, fmt.Errorf("corrupt: %s", setFirstLine(stderr))
		}
	}
	return r.writerVerb(fmt.Sprintf("verify %s %s %s", shellQuote(dev), shellQuote(r.st.Seed), shellQuote(expect)))
}

func (r *sdRun) firstExpected(expect string) (int, error) {
	out, _, code, err := r.node.Run(r.ctx, "cat "+shellQuote(expect))
	var e struct {
		Gens map[string]int `json:"gens"`
	}
	if err != nil || code != 0 || json.Unmarshal([]byte(out), &e) != nil || len(e.Gens) == 0 {
		return 0, errors.New("expectation unreadable or empty")
	}
	keys := make([]int, 0, len(e.Gens))
	for k := range e.Gens {
		n, _ := strconv.Atoi(k)
		keys = append(keys, n)
	}
	sort.Ints(keys)
	return keys[0], nil
}

func (r *sdRun) stopSpare(t *vsVolume) {
	ctx, cancel := cleanupCtx(90 * time.Second)
	defer cancel()
	_ = setNvmeDisconnect(ctx, r.node, t.NQN)
	if t.PID != "" {
		_ = stopOwned(ctx, r.node, t.PID, t.PIDStart, 15*time.Second)
	}
}

// --- checks ----------------------------------------------------------------

// sdB is check (b): every named attached snapshot's attachment reads back and
// matches the file handed over and the record.
type sdB struct {
	OK        bool     `json:"ok"`
	Named     int      `json:"snapshots_named"`
	Fetched   int      `json:"attachments_fetched"`
	Unknown   []string `json:"unknown_names,omitempty"`
	Failures  []string `json:"failures,omitempty"`
	S0Present bool     `json:"s0_present"`
}

func (r *sdRun) checkB(list []sdListed) sdB {
	b := sdB{OK: true}
	for _, s := range list {
		want, ours := r.st.Att[s.Name]
		if !ours {
			b.Unknown = append(b.Unknown, s.Name)
			continue
		}
		b.Named++
		if s.Name == r.st.S0 {
			b.S0Present = true
		}
		status, got, rec, err := r.fetchAttachment(s.Name)
		if err != nil {
			b.Failures = append(b.Failures, err.Error())
			continue
		}
		if status != 200 || got != want || rec != want {
			b.Failures = append(b.Failures, fmt.Sprintf("%s: status %d body %s record %s want %s", s.Name, status, short(got), short(rec), short(want)))
			continue
		}
		b.Fetched++
	}
	b.OK = len(b.Failures) == 0 && b.S0Present
	return b
}

func short(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

// sdE is check (e): att/ objects no snapshot names, before and after a cleaning.
type sdE struct {
	OK       bool `json:"ok"`
	Objects  int  `json:"att_objects"`
	Named    int  `json:"attached_named"`
	Before   int  `json:"orphans_before"`
	After    int  `json:"orphans_after"`
	Cleaned  bool `json:"cleaning_ran"`
	WaitedMs int  `json:"waited_ms"`
}

// orphans is the objects att/ holds beyond the named attached snapshots.
func orphans(objects, named int) int {
	if objects < named {
		return 0 // a missing object is (b)'s failure, not an orphan
	}
	return objects - named
}

// checkE counts the orphans, runs a cleaning (deleting cleanName, a snapshot
// taken for it when the trial named none), and waits until att/ holds the
// named objects alone. clean=false (the selftest) counts without a cleaning.
func (r *sdRun) checkE(named int, cleanName string, clean bool) (sdE, error) {
	e := sdE{Named: named}
	n, err := r.attCount()
	if err != nil {
		return e, err
	}
	e.Objects, e.Before = n, orphans(n, named)
	if !clean {
		e.After = e.Before
		e.OK = e.After == 0
		return e, nil
	}
	if cleanName == "" {
		cleanName = fmt.Sprintf("clean-%d", time.Now().UnixNano())
		if err := r.plainSnapshot(cleanName); err != nil {
			return e, err
		}
	}
	if err := r.deleteSnapshot(cleanName); err != nil {
		return e, err
	}
	e.Cleaned = true
	start := time.Now()
	for end := start.Add(120 * time.Second); ; time.Sleep(500 * time.Millisecond) {
		n, err := r.attCount()
		if err != nil {
			return e, err
		}
		e.Objects, e.After = n, orphans(n, named)
		if e.After == 0 || time.Now().After(end) {
			break
		}
	}
	e.WaitedMs = int(time.Since(start).Milliseconds())
	e.OK = e.After == 0
	return e, nil
}

// --- setup -----------------------------------------------------------------

// attached takes one attached snapshot of a paused guest: answer, memory,
// hand-over, resume, and (await) its end. It returns the timings.
type sdTimes struct {
	Answer, Dump, HandOver, Pause, ToAtt, ToRec time.Duration
}

func (r *sdRun) attached(name string, mem int64, guest, await, watchAtt bool) (sdAnswer, sdTimes, error) {
	var t sdTimes
	if guest {
		if err := r.pause(); err != nil {
			return sdAnswer{}, t, err
		}
	}
	p0 := time.Now()
	a, d, err := r.snapshot(name)
	t.Answer = d
	if err != nil {
		return a, t, err
	}
	r.st.H[name] = a.H
	file, sum, dump, err := r.memory(name, mem)
	t.Dump = dump
	if err != nil {
		return a, t, err
	}
	r.st.Att[name] = sum
	defer r.removeMemory(file)
	before := 0
	if watchAtt {
		if before, err = r.attCount(); err != nil {
			return a, t, err
		}
	}
	h0 := time.Now()
	if t.HandOver, err = r.handOver(a.Token, file); err != nil {
		return a, t, err
	}
	t.Pause = time.Since(p0)
	if guest {
		if err := r.resume(); err != nil {
			return a, t, err
		}
	}
	if watchAtt {
		for end := time.Now().Add(120 * time.Second); time.Now().Before(end); {
			if n, err := r.attCount(); err == nil && n > before {
				t.ToAtt = time.Since(h0)
				break
			}
		}
	}
	if !await {
		return a, t, nil
	}
	end, err := r.await(a.Token, 300*time.Second)
	t.ToRec = time.Since(h0)
	if err != nil {
		return a, t, err
	}
	if end.State != "succeeded" {
		return end, t, fmt.Errorf("%s: %s %s %s", name, end.State, end.Code, end.Message)
	}
	return end, t, nil
}

func (r *sdRun) setup(actx *tr.ActionContext) (map[string]string, error) {
	if _, stderr, code, err := r.node.RunRoot(r.ctx, fmt.Sprintf("mkdir -p %s %s", shellQuote(r.st.Work), shellQuote(r.st.AttDir))); err != nil || code != 0 {
		return nil, fmt.Errorf("setup: %s", setFirstLine(stderr))
	}
	var err error
	if r.dev, err = r.device(); err != nil {
		return nil, err
	}
	if err := r.writerStart(); err != nil {
		return nil, err
	}
	// S0: its expectation is the journal at its pause, read before the
	// snapshot and the resume.
	r.st.S0 = "s0"
	if err := r.pause(); err != nil {
		return nil, err
	}
	if _, err := r.expectAt(r.st.S0); err != nil {
		return nil, err
	}
	if _, _, err := r.attached(r.st.S0, r.st.MemBytes, false, true, false); err != nil {
		return nil, fmt.Errorf("S0: %w", err)
	}
	if err := r.resume(); err != nil {
		return nil, err
	}
	var dumps, atts, recs []float64
	for i := 1; i <= 3; i++ {
		name := fmt.Sprintf("cal-%d", i)
		_, t, err := r.attached(name, r.st.MemBytes, true, true, true)
		if err != nil {
			return nil, fmt.Errorf("calibration %s: %w", name, err)
		}
		dumps = append(dumps, ms(t.Dump))
		atts = append(atts, ms(t.ToAtt))
		recs = append(recs, ms(t.ToRec))
	}
	r.st.DumpMs, r.st.AttMs, r.st.RecMs = median(dumps), median(atts), median(recs)
	for i := 1; i <= 3; i++ {
		name := fmt.Sprintf("cal-%d", i)
		if err := r.deleteSnapshot(name); err != nil {
			return nil, err
		}
		delete(r.st.Att, name)
	}
	e, err := r.checkE(1, "", true)
	if err != nil {
		return nil, err
	}
	actx.Log("  v3_vs_snapattach setup: S0=%s dump %.0f ms, hand-over to att/ %.0f ms, to record %.0f ms; att/ %d object(s), orphans after cleaning %d",
		r.st.S0, r.st.DumpMs, r.st.AttMs, r.st.RecMs, e.Objects, e.After)
	if !e.OK {
		return nil, fmt.Errorf("setup: %d orphan(s) after the calibration snapshots' cleaning", e.After)
	}
	return map[string]string{"value": "1", "dump_ms": f0(r.st.DumpMs), "att_ms": f0(r.st.AttMs), "rec_ms": f0(r.st.RecMs)}, nil
}

func ms(d time.Duration) float64 { return d.Seconds() * 1000 }
func f0(x float64) string        { return strconv.FormatFloat(x, 'f', 0, 64) }

func median(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	s := append([]float64(nil), xs...)
	sort.Float64s(s)
	return s[len(s)/2]
}

// --- selftest --------------------------------------------------------------

func (r *sdRun) selftest(actx *tr.ActionContext) (map[string]string, error) {
	var seen []string
	// (b): an attached snapshot whose att/ object is removed.
	before, err := r.attNames()
	if err != nil {
		return nil, err
	}
	if err := r.pause(); err != nil {
		return nil, err
	}
	if _, _, err := r.attached("st-b", r.st.MemBytes, false, true, false); err != nil {
		return nil, err
	}
	if err := r.resume(); err != nil {
		return nil, err
	}
	after, err := r.attNames()
	if err != nil {
		return nil, err
	}
	added := newNames(before, after)
	if len(added) != 1 {
		return nil, fmt.Errorf("selftest: st-b added %d att/ objects, want 1", len(added))
	}
	u, _ := r.attURL()
	if _, stderr, code, err := r.node.Run(r.ctx, fmt.Sprintf("curl -s -f -X DELETE %s", shellQuote(u+"/"+added[0]))); err != nil || code != 0 {
		return nil, fmt.Errorf("selftest: remove %s: %s", added[0], setFirstLine(stderr))
	}
	list, err := r.list()
	if err != nil {
		return nil, err
	}
	if b := r.checkB(list); !b.OK {
		seen = append(seen, "b")
	}
	if err := r.deleteSnapshot("st-b"); err != nil {
		return nil, err
	}
	delete(r.st.Att, "st-b")
	// (c): S0 restored, one block of its working set corrupted.
	if v, err := r.restoreVerify(r.st.S0, path.Join(r.st.Work, "expect-"+r.st.S0+".json"), true); err != nil {
		return nil, err
	} else if !v.OK {
		seen = append(seen, "c")
	}
	// (e): a stray att/ object, counted with no cleaning.
	stray := path.Join(r.st.Work, "stray")
	if _, stderr, code, err := r.node.Run(r.ctx, fmt.Sprintf("head -c 4096 /dev/urandom > %s && curl -s -f -F file=@%s %s/", shellQuote(stray), shellQuote(stray), shellQuote(u))); err != nil || code != 0 {
		return nil, fmt.Errorf("selftest: stray object: %s", setFirstLine(stderr))
	}
	if e, err := r.checkE(1, "", false); err != nil {
		return nil, err
	} else if !e.OK {
		seen = append(seen, "e")
	}
	if _, stderr, code, err := r.node.Run(r.ctx, fmt.Sprintf("curl -s -f -X DELETE %s", shellQuote(u+"/stray"))); err != nil || code != 0 {
		return nil, fmt.Errorf("selftest: remove the stray object: %s", setFirstLine(stderr))
	}
	actx.Log("  v3_vs_snapattach selftest: detectors that failed on their fault: %v (want [b c e])", seen)
	if strings.Join(seen, ",") != "b,c,e" {
		return nil, fmt.Errorf("selftest: only %v of [b c e] failed on an injected fault", seen)
	}
	return map[string]string{"value": "3"}, nil
}

func newNames(before, after []string) []string {
	had := map[string]bool{}
	for _, n := range before {
		had[n] = true
	}
	var out []string
	for _, n := range after {
		if !had[n] {
			out = append(out, n)
		}
	}
	return out
}

// --- P10 -------------------------------------------------------------------

// sdWindow is a kill window: the delay's origin and its bounds (ms).
type sdWindow struct {
	From       string  // answer | handover | att (the att/ object seen)
	Lo, Hi     float64 // the delay is uniform in [Lo, Hi)
	NoHandOver bool    // the kill comes before the hand-over (window 1)
}

// windows are the five kill windows, from the calibration. Window 2/3's boundary
// (the first chunk PUT) is not observable outside the holder; it is taken as
// a tenth of hand-over-to-att/, and every row records its delay.
func windows(dumpMs, attMs, recMs float64) map[int]sdWindow {
	put := attMs / 10
	return map[int]sdWindow{
		1: {From: "answer", Lo: 0, Hi: dumpMs, NoHandOver: true},
		2: {From: "handover", Lo: 0, Hi: put},
		3: {From: "handover", Lo: put, Hi: attMs},
		4: {From: "att", Lo: 0, Hi: maxf(recMs-attMs, 1)},
		5: {From: "answer", Lo: 0, Hi: dumpMs + recMs},
	}
}

func maxf(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}

func (w sdWindow) draw(rng *rand.Rand) time.Duration {
	return time.Duration((w.Lo + rng.Float64()*(w.Hi-w.Lo)) * float64(time.Millisecond))
}

// sampled says whether trial i (0-based) of a window of n restores S0 (c):
// every 5th and the window's last.
func sampled(i, n int) bool { return i%5 == 4 || i == n-1 }

// sdRow is one P10 trial's result.
type sdRow struct {
	Trial       int       `json:"trial"`
	Window      int       `json:"window"`
	DelayMs     float64   `json:"delay_ms"`
	From        string    `json:"delay_from"`
	Name        string    `json:"name"`
	H           uint64    `json:"h"`
	HandedOver  bool      `json:"handed_over"`
	TokenStatus int       `json:"status_by_token_after_restart"`
	Named       bool      `json:"s1_named"`
	NamedAtLSN  uint64    `json:"s1_cut_lsn,omitempty"`
	Settle      sdVerify  `json:"settle"`
	B           sdB       `json:"b"`
	C           *sdVerify `json:"c,omitempty"`
	CSkipped    bool      `json:"c_skipped"`
	D           *sdVerify `json:"d,omitempty"`
	DSkipped    string    `json:"d_skipped,omitempty"`
	E           sdE       `json:"e"`
	Claim       string    `json:"claim"`
	Fail        string    `json:"fail,omitempty"`
}

const sdClaim = "the written set of every named snapshot reads back (working set only)"

func (r *sdRun) p10(actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	per := actions.ParseInt(optionalParam(act, "trials"), 10)
	if per == 0 {
		actx.Log("  v3_vs_snapattach p10: trials=0, skipped")
		return map[string]string{"value": "0", "skipped": "1"}, nil
	}
	ws := optionalParam(act, "windows")
	if ws == "" {
		ws = "1,2,3,4,5"
	}
	win := windows(r.st.DumpMs, r.st.AttMs, r.st.RecMs)
	var order []int
	for _, f := range strings.Split(ws, ",") {
		w, err := strconv.Atoi(strings.TrimSpace(f))
		if _, ok := win[w]; err != nil || !ok {
			return nil, fmt.Errorf("v3_vs_snapattach p10: windows %q (of 1-5)", ws)
		}
		order = append(order, w)
	}
	if per < 1 || per > 50 {
		return nil, errors.New("v3_vs_snapattach p10: trials 1..50 per window")
	}
	rng := rand.New(rand.NewSource(time.Now().UnixNano()))
	done, failed := 0, 0
	for _, w := range order {
		for i := 0; i < per; i++ {
			r.st.Trials++
			row := r.trial(r.st.Trials, w, win[w], rng, sampled(i, per))
			if err := r.appendRow("p10", row, p10CSV(row)); err != nil {
				return nil, err
			}
			done++
			actx.Log("  p10 trial %d window %d delay %.0f ms: named=%v b=%v c=%s d=%s e=%d->%d %s", row.Trial, w, row.DelayMs, row.Named,
				row.B.OK, verdict(row.C, row.CSkipped), verdict(row.D, row.DSkipped != ""), row.E.Before, row.E.After, row.Fail)
			if row.Fail != "" {
				failed++
				return map[string]string{"value": strconv.Itoa(done - failed), "failed": strconv.Itoa(failed)},
					fmt.Errorf("p10 trial %d (window %d): %s (stop rule: store and logs kept)", row.Trial, w, row.Fail)
			}
		}
	}
	return map[string]string{"value": strconv.Itoa(done), "failed": "0"}, nil
}

func verdict(v *sdVerify, skipped bool) string {
	switch {
	case skipped:
		return "skipped"
	case v == nil:
		return "none"
	case v.OK:
		return fmt.Sprintf("ok/%d", v.BlocksCompared)
	}
	return fmt.Sprintf("FAIL/%d", v.BlocksCompared)
}

// trial runs one P10 trial; Fail is set on any (b)-(d) or settle failure,
// or a step that could not run.
func (r *sdRun) trial(n, w int, win sdWindow, rng *rand.Rand, sample bool) sdRow {
	row := sdRow{Trial: n, Window: w, From: win.From, Name: fmt.Sprintf("p10-%03d", n), Claim: sdClaim}
	fail := func(f string, a ...any) sdRow { row.Fail = fmt.Sprintf(f, a...); return row }
	if r.st.WriterPID == "" {
		if err := r.writerStart(); err != nil {
			return fail("%v", err)
		}
	}
	time.Sleep(time.Duration(200+rng.Intn(800)) * time.Millisecond)
	if err := r.pause(); err != nil {
		return fail("%v", err)
	}
	expect, err := r.expectAt(row.Name)
	if err != nil {
		return fail("%v", err)
	}
	delay := win.draw(rng)
	row.DelayMs = ms(delay)
	a, _, err := r.snapshot(row.Name)
	t0 := time.Now()
	if err != nil {
		return fail("%v", err)
	}
	row.H = a.H
	r.st.H[row.Name] = a.H
	killed := make(chan error, 1)
	killAt := func(origin time.Time) {
		go func() {
			time.Sleep(time.Until(origin.Add(delay)))
			killed <- r.killHolder()
		}()
	}
	if win.From == "answer" {
		killAt(t0)
	}
	file, sum, _, err := r.memory(row.Name, r.st.MemBytes)
	if err != nil {
		return fail("%v", err)
	}
	r.st.Att[row.Name] = sum
	defer r.removeMemory(file)
	var kerr error
	select {
	case kerr = <-killed: // the kill came during the memory dump
	default:
		if win.NoHandOver {
			kerr = <-killed
			break
		}
		attBefore := 0
		if win.From == "att" {
			if attBefore, err = r.attCount(); err != nil {
				return fail("%v", err)
			}
		}
		h0 := time.Now()
		if _, err := r.handOver(a.Token, file); err == nil {
			row.HandedOver = true
		}
		_ = r.resume()
		switch win.From {
		case "handover":
			killAt(h0)
		case "att":
			for end := time.Now().Add(120 * time.Second); time.Now().Before(end); {
				if c, err := r.attCount(); err == nil && c > attBefore {
					break
				}
			}
			killAt(time.Now())
		}
		kerr = <-killed
	}
	_ = r.resume() // a stopped writer would not act on the restart's TERM
	if kerr != nil {
		return fail("%v", kerr)
	}
	if err := r.restart(); err != nil {
		return fail("%v", err)
	}
	row.TokenStatus, _, _ = r.status(a.Token)
	settle, err := r.writerVerb(fmt.Sprintf("settle %s %s %s %d", shellQuote(r.dev), shellQuote(r.st.Seed), shellQuote(r.journal()), r.st.LBAs))
	row.Settle = settle
	if err != nil {
		return fail("settle: %v", err)
	}
	if !settle.OK {
		return fail("settle: %d acknowledged block(s) did not survive the kill", settle.MismatchedCount)
	}
	list, err := r.list()
	if err != nil {
		return fail("%v", err)
	}
	for _, s := range list {
		if s.Name == row.Name {
			row.Named, row.NamedAtLSN = true, s.CutLSN
		}
	}
	if !row.Named {
		delete(r.st.Att, row.Name)
	}
	row.B = r.checkB(list)
	if !row.B.OK {
		return fail("(b) %v", row.B.Failures)
	}
	if row.Named {
		if row.NamedAtLSN != row.H {
			return fail("(d) %s named at LSN %d, answered H %d", row.Name, row.NamedAtLSN, row.H)
		}
		v, err := r.restoreVerify(row.Name, expect, false)
		if err != nil {
			return fail("(d) %v", err)
		}
		row.D = &v
		if !v.OK {
			return fail("(d) %d of %d blocks differ", v.MismatchedCount, v.BlocksCompared)
		}
	} else {
		row.DSkipped = "not named"
	}
	if sample {
		v, err := r.restoreVerify(r.st.S0, path.Join(r.st.Work, "expect-"+r.st.S0+".json"), false)
		if err != nil {
			return fail("(c) %v", err)
		}
		row.C = &v
		if !v.OK {
			return fail("(c) %d of %d blocks differ", v.MismatchedCount, v.BlocksCompared)
		}
	} else {
		row.CSkipped = true
	}
	clean := ""
	if row.Named {
		clean = row.Name
	}
	named := row.B.Named
	if row.Named {
		named-- // deleted by the cleaning below
		delete(r.st.Att, row.Name)
	}
	e, err := r.checkE(named, clean, true)
	row.E = e
	if err != nil {
		return fail("(e) %v", err)
	}
	if !e.OK {
		return fail("(e) %d orphan(s) after a cleaning", e.After)
	}
	return row
}

func p10CSV(r sdRow) string {
	return fmt.Sprintf("%d,%d,%.1f,%v,%v,%v,%s,%s,%d,%d,%q", r.Trial, r.Window, r.DelayMs, r.Named, r.Settle.OK, r.B.OK,
		verdict(r.C, r.CSkipped), verdict(r.D, r.DSkipped != ""), r.E.Before, r.E.After, r.Fail)
}

const p10Header = "trial,window,delay_ms,s1_named,settle_ok,b_ok,c,d,e_orphans_before,e_orphans_after,fail"
const p8Header = "cell,trial,log_bytes,mem_bytes,answer_ms,pause_ms,record_ms,state"

// appendRow appends a JSON line and a CSV line to results/<kind>.jsonl/.csv.
func (r *sdRun) appendRow(kind string, row any, csv string) error {
	b, _ := json.Marshal(row)
	dir := path.Join(r.st.Work, "results")
	header := p10Header
	if kind == "p8" {
		header = p8Header
	}
	cmd := fmt.Sprintf("mkdir -p %[1]s && printf '%%s\\n' %[2]s >> %[1]s/%[3]s.jsonl && { [ -s %[1]s/%[3]s.csv ] || printf '%%s\\n' %[4]s > %[1]s/%[3]s.csv; } && printf '%%s\\n' %[5]s >> %[1]s/%[3]s.csv",
		shellQuote(dir), shellQuote(string(b)), kind, shellQuote(header), shellQuote(csv))
	if _, stderr, code, err := r.node.Run(r.ctx, cmd); err != nil || code != 0 {
		return fmt.Errorf("results: %s", setFirstLine(stderr))
	}
	return nil
}

// --- P8 --------------------------------------------------------------------

type sdP8Row struct {
	Cell     string  `json:"cell"`
	Trial    int     `json:"trial"`
	LogBytes int64   `json:"log_bytes"`
	MemBytes int64   `json:"mem_bytes"`
	AnswerMs float64 `json:"answer_ms"`
	PauseMs  float64 `json:"pause_ms"`
	RecordMs float64 `json:"record_ms"`
	State    string  `json:"state"`
}

// p8 runs one cell: before each snapshot, log_bytes of random data are
// written past the writer's working set (the log since the last cut), the
// writer stays stopped (the pause), and the snapshot is timed.
func (r *sdRun) p8(actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	cell := requireParam(act, actx, "cell")
	logBytes := int64(actions.ParseInt(optionalParam(act, "log_bytes"), 0))
	mem := int64(actions.ParseInt(optionalParam(act, "mem_bytes"), int(r.st.MemBytes)))
	count := actions.ParseInt(optionalParam(act, "count"), 10)
	if count == 0 {
		actx.Log("  v3_vs_snapattach p8 %s: count=0, skipped", cell)
		return map[string]string{"value": "0", "skipped": "1"}, nil
	}
	if !regexp.MustCompile(`^[a-z0-9-]{1,32}$`).MatchString(cell) || logBytes < 0 || logBytes%(1<<20) != 0 || count < 1 || count > 100 {
		return nil, errors.New("v3_vs_snapattach p8: cell [a-z0-9-], log_bytes a multiple of 1 MiB, count 1..100")
	}
	off := int64(r.st.LBAs) * 4096
	if uint64(off+logBytes) > r.s.SizeBytes {
		return nil, fmt.Errorf("p8: log_bytes %d past the volume", logBytes)
	}
	if r.st.WriterPID != "" { // the writer stays stopped through P8
		if err := r.pause(); err != nil {
			return nil, err
		}
	}
	var answers []float64
	for i := 1; i <= count; i++ {
		if logBytes > 0 {
			cmd := fmt.Sprintf("dd if=/dev/urandom of=%s bs=1M seek=%d count=%d oflag=direct conv=notrunc status=none", shellQuote(r.dev), off>>20, logBytes>>20)
			if _, stderr, code, err := r.node.RunRoot(r.ctx, cmd); err != nil || code != 0 {
				return nil, fmt.Errorf("p8 log: %s", setFirstLine(stderr))
			}
		}
		name := fmt.Sprintf("p8-%s-%02d", cell, i)
		end, t, err := r.attached(name, mem, false, true, false)
		row := sdP8Row{Cell: cell, Trial: i, LogBytes: logBytes, MemBytes: mem, AnswerMs: ms(t.Answer), PauseMs: ms(t.Pause), RecordMs: ms(t.ToRec), State: end.State}
		if err != nil {
			row.State = "error: " + err.Error()
		}
		if aerr := r.appendRow("p8", row, fmt.Sprintf("%s,%d,%d,%d,%.2f,%.2f,%.2f,%q", cell, i, logBytes, mem, row.AnswerMs, row.PauseMs, row.RecordMs, row.State)); aerr != nil {
			return nil, aerr
		}
		if err != nil {
			return nil, fmt.Errorf("p8 %s: %w", name, err)
		}
		answers = append(answers, row.AnswerMs)
	}
	sort.Float64s(answers)
	p := func(q float64) float64 { return answers[int(q*float64(len(answers)-1)+0.5)] }
	actx.Log("  p8 cell %s: n=%d answer p50 %.1f p99 %.1f max %.1f ms", cell, len(answers), p(0.5), p(0.99), answers[len(answers)-1])
	return map[string]string{"value": strconv.Itoa(len(answers)), "p50_ms": fmt.Sprintf("%.2f", p(0.5)), "p99_ms": fmt.Sprintf("%.2f", p(0.99)),
		"max_ms": fmt.Sprintf("%.2f", answers[len(answers)-1])}, nil
}

// --- checks as pure functions (red: today's behaviour) -----------------------

// sdInstants are the instants observed around one trial's kill (zero: not seen).
type sdInstants struct {
	Answer             time.Time // the answer returned
	HandStart, HandEnd time.Time // the hand-over call (zero when none was made)
	AttNotSeen         time.Time // the last poll without the attachment object
	AttSeen            time.Time // the first poll with it
	RecNotSeen         time.Time // the last status read "running"
	RecSeen            time.Time // the first status read "succeeded"
	KillLo, KillHi     time.Time // the KILL sent: before the command, after its "sent"
}

// attCensus compares att/ by name: orphans are objects no named attached
// snapshot names; missing are named attachments with no object.
func attCensus(names []string, expected map[string]bool) (orphanNames, missing []string) {
	n := orphans(len(names), len(expected))
	return names[len(names)-n:], nil
}

// verifyCovers: a verify passes only when it compared the whole expectation.
func verifyCovers(v sdVerify, size int) error {
	if !v.OK {
		return fmt.Errorf("%d of %d blocks differ", v.MismatchedCount, v.BlocksCompared)
	}
	return nil
}

// classifyKill names the window the kill really fell in, from the instants.
func classifyKill(drawn int, in sdInstants) string { return strconv.Itoa(drawn) }

// lostSnapshot: success was observed before the kill, and the snapshot is not
// listed after the restart.
func lostSnapshot(in sdInstants, listed bool) bool { return false }

// sparesNeeded is the restores a p10 run may need: (d) on every trial, (c)
// on each window's sample.
func sparesNeeded(per, windows int) int { return 0 }

// windowVerdicts: per real window, PASS with at least min trials and no
// failure, UNKNOWN with fewer, FAIL with any failure.
func windowVerdicts(counts, fails map[string]int, min int) map[string]string {
	out := map[string]string{}
	for k := range counts {
		out[k] = "PASS"
	}
	return out
}
