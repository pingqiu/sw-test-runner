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
// p10 skip=true and p8 skip=true skip the step (one scenario, two volume
// sizes); a count out of range is refused.
//
// Claim scope (stated in every row): images are compared on the writer's
// working set ("the written set of every named snapshot reads back"), not the
// whole volume.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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
	Restores             int `json:"restores"`
	// Lease waits: targets whose delete was refused while their lease ran
	// out and then admitted, and the longest such wait (ms): the holder's
	// stop to the delete's answer "deleted", a product number.
	LeaseWaits      int     `json:"lease_waits"`
	LeaseWaitMaxMs  float64 `json:"lease_wait_max_ms"`
	DeleteBusyWaits int     `json:"delete_busy_waits"`  // source deletes that waited out a 409 layout_busy
	DeleteBusyMaxMs float64 `json:"delete_busy_max_ms"` // the longest such wait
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
	// restarted: the holder started again since its last cut.
	restarted bool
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

// The status is the holder's HTTP answer; 0 when none came (a transport error).
func (r *sdRun) handOver(token, file string) (time.Duration, int, error) {
	body, _ := json.Marshal(map[string]any{"volumeID": r.v.Name, "token": token, "path": file})
	status, out, d, err := r.call("POST", "/chunk/snapshot/attachment", string(body), 30)
	if err != nil {
		return d, 0, err
	}
	if status != 200 {
		return d, status, fmt.Errorf("hand-over: %d %s", status, setFirstLine(out))
	}
	return d, status, nil
}

// sdKill is a scheduled kill's result: its interval, or why none was sent.
type sdKill struct {
	lo, hi time.Time
	err    error
	off    bool
}

// killAfterDump: after the memory dump, the trial takes a kill that already
// came; without a hand-over in the window it waits for the kill.
func killAfterDump(killed <-chan sdKill, sent *atomic.Bool, noHandOver bool) (sdKill, bool) {
	select {
	case k := <-killed: // the kill came during the memory dump
		return k, true
	default:
	}
	// a kill whose timer fired is on its way: never hand over after it
	if noHandOver || sent.Load() {
		return <-killed, true
	}
	return sdKill{}, false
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

// busyAnswer: HEAD's 409 for an outstanding slot (layout_busy, retryable).
func busyAnswer(out string) bool {
	var a struct {
		Code      string `json:"code"`
		Retryable bool   `json:"retryable"`
	}
	return json.Unmarshal([]byte(strings.TrimSpace(out)), &a) == nil && a.Code == "layout_busy" && a.Retryable
}

// sdDeleteBusyBound bounds a snapshot delete's wait while HEAD answers 409
// layout_busy (a cleaning slot outstanding).
var sdDeleteBusyBound = 120 * time.Second

func (r *sdRun) deleteSnapshot(name string) error {
	body, _ := json.Marshal(map[string]any{"volumeID": r.v.Name, "name": name})
	start, waited := time.Now(), false
	var status int
	var out string
	for {
		var err error
		status, out, _, err = r.call("POST", "/chunk/snapshot/delete", string(body), 60)
		if err != nil {
			return err
		}
		if status != 409 || !busyAnswer(out) {
			break
		}
		if time.Since(start) > sdDeleteBusyBound {
			return fmt.Errorf("delete %s: 409 layout_busy throughout %s", name, sdDeleteBusyBound)
		}
		waited = true
		time.Sleep(500 * time.Millisecond)
	}
	if waited {
		r.st.DeleteBusyWaits++
		r.st.DeleteBusyMaxMs = max(r.st.DeleteBusyMaxMs, ms(time.Since(start)))
	}
	if status != 200 {
		return fmt.Errorf("delete %s: %d %s", name, status, setFirstLine(out))
	}
	// Only an answer naming this snapshot as deleted is a delete.
	var a struct {
		Volume string `json:"volumeID"`
		Name   string `json:"name"`
		State  string `json:"state"`
	}
	if json.Unmarshal([]byte(strings.TrimSpace(out)), &a) != nil || a.Name != name || a.State != "deleted" {
		return fmt.Errorf("delete %s: 200 without state deleted for it: %s", name, setFirstLine(out))
	}
	return nil
}

// plainSnapshot takes a snapshot without an attachment. The product takes a
// snapshot only as an operation (Prefer: respond-async, then its handle; a
// plain POST is refused), so this runs the product's own client, which admits
// the operation and observes it to the end. That observation has no deadline
// of its own: timeout bounds it. Only a result naming this snapshot and volume
// is a success.
func (r *sdRun) plainSnapshot(name string) error {
	cmd := fmt.Sprintf("timeout %d %s ops chunk snapshot --volume %s --status-addr %s --name %s --request-id %s --timeout 60s",
		int(sdPlainSnapshotBound.Seconds()), shellQuote(r.s.cli()), shellQuote(r.v.Name), shellQuote(r.v.host().Status),
		shellQuote(name), shellQuote("plain-"+name))
	out, stderr, code, err := r.node.Run(r.ctx, cmd)
	if err != nil {
		return fmt.Errorf("snapshot %s: %w", name, err)
	}
	if code != 0 {
		return fmt.Errorf("snapshot %s: exit %d: %s", name, code, setFirstLine(strings.TrimSpace(stderr+" "+out)))
	}
	var res struct {
		VolumeID string `json:"volumeID"`
		Name     string `json:"name"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &res); err != nil || res.Name != name || res.VolumeID != r.v.Name {
		return fmt.Errorf("snapshot %s: exit 0 without a result naming it: %s", name, setFirstLine(out))
	}
	return nil
}

// sdPlainSnapshotBound bounds one plain snapshot, admission to its result:
// a calibration snapshot of an idle volume is seconds; five minutes is a hang.
const sdPlainSnapshotBound = 300 * time.Second

// fetchAttachment reads a snapshot's attachment: the HTTP status, the sha256
// of the body, and the record's hash from the header.
func (r *sdRun) fetchAttachment(name string) (int, string, string, error) {
	tag := fmt.Sprintf("att-get-%d", time.Now().UnixNano())
	hdr, rc := path.Join(r.st.Work, tag+".hdr"), path.Join(r.st.Work, tag+".rc")
	cmd := fmt.Sprintf("{ curl -s -m 600 -D %[1]s -o - %[3]s; echo $? > %[2]s; } | sha256sum | cut -c1-64; cat %[2]s; awk 'NR==1{print $2} tolower($1)==\"x-attachment-sha256:\"{print $2}' %[1]s | tr -d '\\r'; rm -f %[1]s %[2]s",
		shellQuote(hdr), shellQuote(rc), shellQuote(r.url("/chunk/snapshot/attachment?volumeID="+r.v.Name+"&name="+name)))
	out, stderr, code, err := r.node.Run(r.ctx, cmd)
	if err != nil || code != 0 {
		return 0, "", "", fmt.Errorf("attachment get %s: code %d %s %v", name, code, setFirstLine(stderr), err)
	}
	f := strings.Fields(out)
	if len(f) < 3 || f[1] != "0" {
		return 0, "", "", fmt.Errorf("attachment get %s: curl %q", name, out)
	}
	status, _ := strconv.Atoi(f[2])
	rec := ""
	if len(f) > 3 {
		rec = f[3]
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

// attHas says whether att/ holds the object named sha.
// It asks for the one path (a HEAD), not a listing of att/, so it answers
// in about the time of a status poll.
func (r *sdRun) attHas(sha string) (bool, error) {
	u, err := r.attURL()
	if err != nil {
		return false, err
	}
	out, stderr, code, err := r.node.Run(r.ctx, fmt.Sprintf("curl -s -o /dev/null -I -m 5 -w '%%{http_code}' %s", shellQuote(u+"/"+sha)))
	if err != nil || code != 0 {
		return false, fmt.Errorf("att/%s: curl exit %d %s", sha, code, setFirstLine(stderr))
	}
	switch strings.TrimSpace(out) {
	case "200":
		return true, nil
	case "404":
		return false, nil
	}
	return false, fmt.Errorf("att/%s: HEAD answered %q", sha, strings.TrimSpace(out))
}

// attToRec is the gap from the attachment object first seen to the record
// first seen, when both were seen (negative: the record was seen first).
func attToRec(in sdInstants) *float64 {
	if in.AttSeen.IsZero() || in.RecSeen.IsZero() {
		return nil
	}
	g := math.Round(ms(in.RecSeen.Sub(in.AttSeen))*10) / 10
	return &g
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
func (r *sdRun) expectAt(name string) (string, int, error) {
	p := path.Join(r.st.Work, "expect-"+name+".json")
	cmd := fmt.Sprintf("python3 -I %s expect %s %d > %s", shellQuote(r.st.Writer), shellQuote(r.journal()), r.st.LBAs, shellQuote(p))
	if _, stderr, code, err := r.node.RunRoot(r.ctx, cmd); err != nil || code != 0 {
		return "", 0, fmt.Errorf("expect %s: %s", name, setFirstLine(stderr))
	}
	n, err := r.expectSize(p)
	return p, n, err
}

// expectSize reads an expectation file: the LBAs it names (completed or pending).
func (r *sdRun) expectSize(p string) (int, error) {
	out, _, code, err := r.node.Run(r.ctx, "cat "+shellQuote(p))
	var e struct {
		Gens    map[string]int `json:"gens"`
		Pending []int          `json:"pending"`
	}
	if err != nil || code != 0 || json.Unmarshal([]byte(out), &e) != nil {
		return 0, fmt.Errorf("expectation %s unreadable", p)
	}
	all := map[string]bool{}
	for k := range e.Gens {
		all[k] = true
	}
	for _, l := range e.Pending {
		all[strconv.Itoa(l)] = true
	}
	return len(all), nil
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
func (r *sdRun) killHolder() (time.Time, time.Time, error) {
	lo := time.Now()
	out, _, code, err := r.node.RunRoot(r.ctx, declared.SignalCmd("/proc", r.v.PID, r.v.PIDStart, "KILL"))
	hi := time.Now()
	if err != nil || code != 0 || !strings.HasPrefix(strings.TrimSpace(out), "sent") {
		return lo, hi, fmt.Errorf("holder %s: KILL not sent (%q code %d %v)", r.v.PID, strings.TrimSpace(out), code, err)
	}
	if why := setWaitGone(r.ctx, r.node, r.v.PID, 15*time.Second); why != "" {
		return lo, hi, errors.New(why)
	}
	return lo, hi, nil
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
	r.restarted = true
	dev, err := r.device()
	r.dev = dev
	return err
}

// restoreVerify restores snapshot name into the next spare, attaches it,
// verifies its working set against expect, and stops the spare.
// sdRestoreOn is (*sdRun).restoreOn; a test replaces it to reach the release.
var sdRestoreOn = (*sdRun).restoreOn

// restoreVerify restores name onto the next spare and verifies it, then
// releases the spare: the target depends on the snapshot, and the snapshot
// cannot be deleted while it does. A failed release fails the restore,
// named as the release, unless the restore had already failed.
func (r *sdRun) restoreVerify(name, expect string, corrupt bool) (sdVerify, int, int, error) {
	if r.st.SpareNext >= len(r.s.Spares) {
		return sdVerify{}, 0, -1, errors.New("no spare left")
	}
	t := &r.s.Spares[r.st.SpareNext]
	r.st.SpareNext++
	r.st.Restores++
	v, size, lba, err := sdRestoreOn(r, name, expect, corrupt, t)
	if rerr := r.releaseTarget(t); rerr != nil && err == nil {
		err = rerr
	}
	return v, size, lba, err
}

// restoreOn restores name onto t, attaches t and verifies its image.
func (r *sdRun) restoreOn(name, expect string, corrupt bool, t *vsVolume) (v sdVerify, size, lba int, err error) {
	size, err = r.expectSize(expect)
	if err != nil {
		return v, 0, -1, err
	}
	cmd := fmt.Sprintf("%s ops chunk restore --source %s --snapshot %s --target %s --master %s --request-id %s", shellQuote(r.s.cli()),
		shellQuote(r.v.Name), shellQuote(name), shellQuote(t.Name), shellQuote(r.s.Master), shellQuote("restore-"+t.Name))
	out, _, code, err := r.node.Run(r.ctx, cmd)
	if err != nil {
		return v, size, -1, err
	}
	if res, det := setChunkOutcome(out, code); res != "ok" {
		return v, size, -1, fmt.Errorf("restore %s: %s %s", name, res, det)
	}
	stdout, _, code, err := r.node.Run(r.ctx, fmt.Sprintf("%s resolve --master %s --volume %s", shellQuote(r.s.v3ctl()), shellQuote(r.s.Master), shellQuote(t.Name)))
	if err != nil {
		return v, size, -1, err
	}
	a, res := parseV3ctl(stdout, code, t.Name)
	if res != "ok" {
		return v, size, -1, fmt.Errorf("resolve %s: %s %s", t.Name, res, a.Error)
	}
	t.LayoutID = a.LayoutID
	o := r.s.attach(r.ctx, r.node, t, 0, 90*time.Second)
	if o.Result != "ok" {
		return v, size, -1, fmt.Errorf("attach %s: %s %s", t.Name, o.Result, o.Detail)
	}
	dev, why := setDeviceOf(r.ctx, r.node, t.NQN, 10*time.Second)
	if why != "" {
		return v, size, -1, errors.New(why)
	}
	lba = -1
	if corrupt { // the selftest: one block of the expected set overwritten
		if lba, err = r.firstExpected(expect); err != nil {
			return v, size, -1, err
		}
		if _, stderr, code, err := r.node.RunRoot(r.ctx, fmt.Sprintf("head -c 4096 /dev/urandom | dd of=%s bs=4096 seek=%d count=1 oflag=direct conv=notrunc status=none", shellQuote(dev), lba)); err != nil || code != 0 {
			return v, size, lba, fmt.Errorf("corrupt: %s", setFirstLine(stderr))
		}
	}
	v, err = r.writerVerb(fmt.Sprintf("verify %s %s %s", shellQuote(dev), shellQuote(r.st.Seed), shellQuote(expect)))
	return v, size, lba, err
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

// releaseTarget ends a restore's target: its NVMe controller disconnected,
// its holder stopped (the product deletes only a cleanly stopped volume),
// the volume deleted through the product's own command (only "deleted"
// counts), then removed from the source's dependents (only "released"
// counts).
func (r *sdRun) releaseTarget(t *vsVolume) error {
	ctx, cancel := cleanupCtx(sdReleaseBound)
	defer cancel()
	if why := setNvmeDisconnect(ctx, r.node, t.NQN); why != "" {
		return fmt.Errorf("release %s: %s", t.Name, why)
	}
	if t.PID != "" {
		if why := stopOwned(ctx, r.node, t.PID, t.PIDStart, 15*time.Second); why != "" {
			return fmt.Errorf("release %s: %s", t.Name, why)
		}
	}
	cmd := fmt.Sprintf("%s ops chunk volume-delete --volume %s --master %s --chunk-filer %s --chunk-path %s --request-id %s --timeout 120s",
		shellQuote(r.s.cli()), shellQuote(t.Name), shellQuote(r.s.Master), shellQuote(r.s.Filer), shellQuote(r.s.ChunkPath), shellQuote("delete-"+t.Name))
	// The holder stays stopped; the same request is rerun at the time a
	// typed, dated lease refusal names, and only then.
	stopped := time.Now()
	var first time.Time
	var out, stderr string
	var code int
	var err error
	for {
		out, stderr, code, err = r.node.Run(ctx, cmd)
		if err != nil {
			return fmt.Errorf("release %s: %w", t.Name, err)
		}
		kind, until, live := leaseRefusal(code, out)
		if !live {
			break
		}
		now := time.Now()
		if first.IsZero() {
			first = now
		}
		at := until.Add(sdLeaseMargin)
		if at.Sub(first) > sdLeaseWaitBound {
			return fmt.Errorf("release %s: volume-delete refused (%s, live until %s), %.0f ms after the first refusal, beyond the bound %s", t.Name, kind,
				until.UTC().Format(time.RFC3339Nano), ms(at.Sub(first)), sdLeaseWaitBound)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("release %s: %w while waiting out the lease (%s, live until %s)", t.Name, ctx.Err(), kind, until.UTC().Format(time.RFC3339Nano))
		case <-time.After(max(at.Sub(now), 0)):
		}
	}
	var res struct {
		State string `json:"state"`
	}
	if code != 0 || json.Unmarshal([]byte(strings.TrimSpace(out)), &res) != nil || res.State != "deleted" {
		return fmt.Errorf("release %s: volume-delete exit %d: %s", t.Name, code, setFirstLine(strings.TrimSpace(out+" "+stderr)))
	}
	// A wait counts once the delete it waited for is admitted: stop to deleted.
	if !first.IsZero() && r.st != nil {
		r.st.LeaseWaits++
		r.st.LeaseWaitMaxMs = max(r.st.LeaseWaitMaxMs, ms(time.Since(stopped)))
	}
	// volume-delete drops the dependence it finds through the target's
	// remaining refs; one it does not find stays (seen 65 s and more after
	// "deleted"). The remove-dependent ends it either way: after the delete
	// it is permitted, and it answers "released" for an edge already gone.
	cmd = fmt.Sprintf("%s ops chunk release --source %s --target %s --master %s --chunk-filer %s --chunk-path %s",
		shellQuote(r.s.cli()), shellQuote(r.v.Name), shellQuote(t.Name), shellQuote(r.s.Master), shellQuote(r.s.Filer), shellQuote(r.s.ChunkPath))
	out, stderr, code, err = r.node.Run(ctx, cmd)
	if err != nil {
		return fmt.Errorf("release %s: %w", t.Name, err)
	}
	res.State = ""
	if code != 0 || json.Unmarshal([]byte(strings.TrimSpace(out)), &res) != nil || res.State != "released" {
		return fmt.Errorf("release %s: ops chunk release exit %d: %s", t.Name, code, setFirstLine(strings.TrimSpace(out+" "+stderr)))
	}
	return nil
}

// sdReleaseBound bounds one target's release: the disconnect, TERM then KILL
// (15 s + 10 s), the reruns while the lease runs out (sdLeaseWaitBound,
// 150 s), the admitted volume-delete (its own 120 s sweep bound) and the
// remove-dependent (the CLI's 30 s default): 325 s, rounded up.
const sdReleaseBound = 360 * time.Second

// A stopped target's lease stays live to its horizon (about 60 s with default
// flags), and volume-delete is refused until then. The product's procedure
// for a holder stopped by a signal (docs/volume-lifecycle.md) is to keep it
// stopped and rerun the same request id at or after the time the refusal
// prints. sdLeaseMargin is how long after that time the rerun is issued;
// sdLeaseWaitBound is how far from the first refusal a printed time and the
// reruns may reach: twice the approximate horizon, plus a margin. The time
// is the master's clock; the harness's master runs on the node it waits on.
var sdLeaseMargin = 1 * time.Second

var sdLeaseWaitBound = 150 * time.Second

// leaseRefusal reports the time a volume-delete answer says to rerun at, and
// which refusal it is, only for the two typed, dated refusals of a live lease
// (cmd/sw-block/chunk_volume_delete.go leaseRefusal, at the product pin):
//   - Reserve, the holder stopped without a seal: exit 1, code not_admitted,
//     not retryable, message "stop the volume first: ... deletion refused
//     before persistence: ... workspace delete: live until <T>: <reason>";
//   - the final barrier: exit 75, code not_admitted, retryable, message
//     "retry the same --request-id after <T>: <cause>".
//
// <T> is RFC 3339 with nanoseconds. Anything else, the authority's other
// refusals included (records skipped in recovery, lease persistence
// uncertain: no time), is not one of them.
func leaseRefusal(code int, out string) (kind string, until time.Time, ok bool) {
	var a struct {
		Code      string `json:"code"`
		Retryable *bool  `json:"retryable"`
		Message   string `json:"message"`
	}
	if json.Unmarshal([]byte(strings.TrimSpace(out)), &a) != nil || a.Code != "not_admitted" {
		return "", time.Time{}, false
	}
	var stamp string
	switch {
	case code == 1 && (a.Retryable == nil || !*a.Retryable) && strings.HasPrefix(a.Message, "stop the volume first") &&
		strings.Contains(a.Message, "deletion refused before persistence"):
		_, rest, found := strings.Cut(a.Message, "workspace delete: live until ")
		st, reason, found2 := strings.Cut(rest, ": ")
		if !found || !found2 || reason == "" {
			return "", time.Time{}, false
		}
		kind, stamp = "Reserve", st
	case code == 75 && a.Retryable != nil && *a.Retryable:
		// the product appends ": <cause>" (its dated lease error) after the time
		rest, found := strings.CutPrefix(a.Message, "retry the same --request-id after ")
		st, cause, hasCause := strings.Cut(rest, ": ")
		if !found || st == "" || strings.ContainsAny(st, " \t\n") || hasCause && strings.TrimSpace(cause) == "" {
			return "", time.Time{}, false
		}
		kind, stamp = "final barrier", st
	default:
		return "", time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil {
		return "", time.Time{}, false
	}
	return kind, t, true
}

// sdCleanBound is how long (e) waits for att/ to hold the named objects alone
// after its delete.
var sdCleanBound = 120 * time.Second

// sdHeadSnapshots is the named snapshots one HEAD holds (the product's
// layout.MaxSnapshots); S0 is one of them for the whole run.
const sdHeadSnapshots = 10

// p8Room refuses a P8 cell of count snapshots before its first one when the
// names already in HEAD and the cell's would pass the cap: a cell keeps its
// names until it ends.
func (r *sdRun) p8Room(count int) error {
	list, err := r.list()
	if err != nil {
		return err
	}
	if len(list)+count > sdHeadSnapshots {
		return fmt.Errorf("p8: HEAD holds %d named snapshots and the cell takes %d; a HEAD holds %d", len(list), count, sdHeadSnapshots)
	}
	return nil
}

// releaseNames deletes names oldest first, dropping each one's attachment
// from the expected census; the first refused delete stops the release.
func (r *sdRun) releaseNames(names []string) error {
	for _, n := range names {
		if err := r.deleteSnapshot(n); err != nil {
			return fmt.Errorf("release %s: %w", n, err)
		}
		delete(r.st.Att, n)
	}
	return nil
}

// headIdle waits, bounded, until HEAD has no open transaction: a snapshot is
// refused (409 layout_busy) while a cleaning session is open, and a delete
// opens one. HEAD is read with the product's ops chunk show on the run's
// store; a HEAD that cannot be read is never taken as idle.
func (r *sdRun) headIdle(bound time.Duration) (time.Duration, error) {
	cmd := fmt.Sprintf("%s ops chunk show --volume %s --master %s --chunk-filer %s --chunk-path %s --timeout 10s", shellQuote(r.s.cli()),
		shellQuote(r.v.Name), shellQuote(r.s.Master), shellQuote(r.s.Filer), shellQuote(r.s.ChunkPath))
	last, busy := "", false
	start := time.Now()
	for i, end := 0, start.Add(bound); ; i++ {
		out, stderr, code, err := r.node.Run(r.ctx, cmd)
		var b struct {
			Head *struct {
				Activity struct {
					Kind    string `json:"kind"`
					Session string `json:"session"`
				} `json:"activity"`
			} `json:"head"`
		}
		switch {
		case err != nil:
			last, busy = err.Error(), false
		case code != 0 || json.Unmarshal([]byte(strings.TrimSpace(out)), &b) != nil || b.Head == nil:
			last, busy = fmt.Sprintf("show exit %d: %s", code, setFirstLine(strings.TrimSpace(out+" "+stderr))), false
		case b.Head.Activity.Kind == "idle":
			if i == 0 {
				return 0, nil
			}
			return time.Since(start), nil
		default:
			last, busy = fmt.Sprintf("%s(%s)", b.Head.Activity.Kind, b.Head.Activity.Session), true
		}
		if time.Now().After(end) {
			if busy { // the product's own behaviour, not the harness's
				return time.Since(start), fmt.Errorf("product finding: HEAD kept %s open for %s; a snapshot is refused (409 layout_busy) meanwhile", last, bound)
			}
			return time.Since(start), fmt.Errorf("HEAD unreadable for %s: %s", bound, last)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// sdIdleBound bounds the wait for HEAD to be idle before a snapshot.
const sdIdleBound = 120 * time.Second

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
	OK       bool     `json:"ok"`
	Objects  int      `json:"att_objects"`
	Named    int      `json:"attached_named"`
	Before   int      `json:"orphans_before"`
	After    int      `json:"orphans_after"`
	Orphans  []string `json:"orphan_names,omitempty"`
	Missing  []string `json:"missing_names,omitempty"`
	Cleaned  bool     `json:"cleaning_ran"`
	WaitedMs int      `json:"waited_ms"`
	// Cut is the cut (e) made the restarted holder take before its delete,
	// as the product answered it; CleanSession the cleaning seen afterwards.
	Cut          string `json:"cut,omitempty"`
	CleanSession string `json:"cleaning_session,omitempty"`
}

// orphans is the objects att/ holds beyond the named attached snapshots.

// checkE counts the orphans, runs a cleaning (deleting cleanName, a snapshot
// taken for it when the trial named none), and waits until att/ holds the
// named objects alone. clean=false (the selftest) counts without a cleaning.
func (r *sdRun) checkE(expected map[string]bool, cleanName string, clean bool) (sdE, error) {
	e := sdE{Named: len(expected)}
	census := func() error {
		names, err := r.attNames()
		if err != nil {
			return err
		}
		e.Objects = len(names)
		e.Orphans, e.Missing = attCensus(names, expected)
		return nil
	}
	if err := census(); err != nil {
		return e, err
	}
	e.Before = len(e.Orphans)
	if clean {
		// A holder started again cleans only after its first cut attempt (or
		// one maintenance interval): a cut through the product comes first.
		if cleanName == "" {
			cleanName = fmt.Sprintf("clean-%d", time.Now().UnixNano())
			if err := r.plainSnapshot(cleanName); err != nil {
				return e, err
			}
			if r.restarted {
				e.Cut = "request cut: plain snapshot " + cleanName
			}
			r.restarted = false
		} else if r.restarted {
			c, err := r.cut()
			if err != nil {
				return e, err
			}
			e.Cut, r.restarted = c, false
		}
		mark, err := r.logMark()
		if err != nil {
			return e, err
		}
		if err := r.deleteSnapshot(cleanName); err != nil {
			return e, err
		}
		// Only a cleaning pass the holder reports after the delete counts.
		start := time.Now()
		for end := start.Add(sdCleanBound); ; time.Sleep(500 * time.Millisecond) {
			if err := census(); err != nil {
				return e, err
			}
			if !e.Cleaned {
				e.CleanSession = r.cleaningAfter(mark)
				e.Cleaned = e.CleanSession != ""
			}
			if len(e.Orphans) == 0 && e.Cleaned || time.Now().After(end) {
				break
			}
		}
		e.WaitedMs = int(time.Since(start).Milliseconds())
	}
	e.After = len(e.Orphans)
	// a cleaning (e) asked for counts only when the holder reported it
	e.OK = e.After == 0 && len(e.Missing) == 0 && (!clean || e.Cleaned)
	return e, nil
}

// cut takes a cut through the product (ops chunk cut on the holder) and
// returns its answer; only an answer for this volume with a cut LSN counts.
func (r *sdRun) cut() (string, error) {
	cmd := fmt.Sprintf("%s ops chunk cut --volume %s --status-addr %s --timeout 60s", shellQuote(r.s.cli()), shellQuote(r.v.Name), shellQuote(r.v.host().Status))
	out, stderr, code, err := r.node.Run(r.ctx, cmd)
	if err != nil {
		return "", fmt.Errorf("cut after the restart: %w", err)
	}
	var a struct {
		VolumeID string  `json:"volumeID"`
		CutID    string  `json:"cutID"`
		CutLSN   *uint64 `json:"cutLSN"`
		HeadGen  *uint64 `json:"headGen"`
	}
	if code != 0 || json.Unmarshal([]byte(strings.TrimSpace(out)), &a) != nil || a.VolumeID != r.v.Name || a.CutLSN == nil {
		return "", fmt.Errorf("cut after the restart: exit %d: %s", code, setFirstLine(strings.TrimSpace(out+" "+stderr)))
	}
	gen := "?"
	if a.HeadGen != nil {
		gen = strconv.FormatUint(*a.HeadGen, 10)
	}
	return fmt.Sprintf("ops chunk cut %s: cutLSN %d, headGen %s", a.CutID, *a.CutLSN, gen), nil
}

// logMark is the number of lines the running holder's log holds now.
func (r *sdRun) logMark() (int, error) {
	if r.v.Log == "" {
		return 0, errors.New("(e): the holder's log is unknown")
	}
	out, stderr, code, err := r.node.Run(r.ctx, "wc -l < "+shellQuote(r.v.Log))
	n, perr := strconv.Atoi(strings.TrimSpace(out))
	if err != nil || code != 0 || perr != nil {
		return 0, fmt.Errorf("(e): holder log %s: %s", r.v.Log, setFirstLine(stderr))
	}
	return n, nil
}

// cleaningAfter is the session of the first cleaning pass the holder's log
// reports after line mark ("blockvolume: maintenance volume=<v> clean=<s>"),
// or "" when none.
func (r *sdRun) cleaningAfter(mark int) string {
	pat := "blockvolume: maintenance volume=" + regexp.QuoteMeta(r.v.Name) + " clean=[^ ]+"
	out, _, code, err := r.node.Run(r.ctx, fmt.Sprintf("tail -n +%d %s | grep -m1 -oE %s", mark+1, shellQuote(r.v.Log), shellQuote(pat)))
	if err != nil || code != 0 {
		return ""
	}
	_, sess, _ := strings.Cut(strings.TrimSpace(out), " clean=")
	return sess
}

// p10Entry takes att/'s census once at P10's start, before trial 1: what P10
// inherits from setup, the selftest and P8.
// Expected clean; a leftover waits for one cleaning (checkE: a plain
// snapshot deleted, the cleaning seen in the holder's log) within
// sdCleanBound; att/ still not clean stops P10 as inherited, before any trial.
func (r *sdRun) p10Entry() (sdE, error) {
	list, err := r.list()
	if err != nil {
		return sdE{}, fmt.Errorf("p10 entry census: %w", err)
	}
	expected := r.attachedExpected(list, "")
	e, err := r.checkE(expected, "", false)
	if err != nil {
		return e, fmt.Errorf("p10 entry census: %w", err)
	}
	if e.OK {
		return e, nil
	}
	if e, err = r.checkE(expected, "", true); err != nil { // its Before is the orphans before the cleaning
		return e, fmt.Errorf("p10 entry census: %w", err)
	}
	if !e.OK {
		return e, fmt.Errorf("p10: att/ not clean at P10's start, inherited from P8 (and setup, the selftest): orphans %v, missing %v after one cleaning (seen: %v %s); no trial ran",
			e.Orphans, e.Missing, e.Cleaned, e.CleanSession)
	}
	return e, nil
}

// attachedExpected is the att/ names the listed attached snapshots name.
func (r *sdRun) attachedExpected(list []sdListed, except string) map[string]bool {
	exp := map[string]bool{}
	for _, l := range list {
		if sha, ok := r.st.Att[l.Name]; ok && l.Name != except {
			exp[sha] = true
		}
	}
	return exp
}

// --- setup -----------------------------------------------------------------

// attached takes one attached snapshot of a paused guest: answer, memory,
// hand-over, resume, and (await) its end. It returns the timings.
type sdTimes struct {
	Answer, Dump, HandOver, Pause, ToAtt, ToRec time.Duration
	Idle                                        time.Duration // the wait for an idle HEAD before the snapshot, outside every other span
}

func (r *sdRun) attached(name string, mem int64, guest, await, watchAtt bool) (sdAnswer, sdTimes, error) {
	var t sdTimes
	idle, err := r.headIdle(sdIdleBound) // outside every measured span
	t.Idle = idle
	if err != nil {
		return sdAnswer{}, t, fmt.Errorf("%s: %w", name, err)
	}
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
	if t.HandOver, _, err = r.handOver(a.Token, file); err != nil {
		return a, t, err
	}
	t.Pause = time.Since(p0)
	if guest {
		if err := r.resume(); err != nil {
			return a, t, err
		}
	}
	if watchAtt {
		for end := time.Now().Add(120 * time.Second); t.ToAtt == 0; time.Sleep(50 * time.Millisecond) {
			if n, err := r.attCount(); err == nil && n > before {
				t.ToAtt = time.Since(h0)
			} else if time.Now().After(end) {
				return a, t, fmt.Errorf("%s: the attachment object was not seen within 120 s of the hand-over", name)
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
	if _, n, err := r.expectAt(r.st.S0); err != nil {
		return nil, err
	} else if n == 0 {
		return nil, errors.New("setup: S0's expectation is empty (the writer wrote nothing)")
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
	if r.st.DumpMs <= 0 || r.st.AttMs <= 0 || r.st.RecMs <= r.st.AttMs {
		return nil, fmt.Errorf("setup: calibration dump %.0f ms, object %.0f ms, record %.0f ms: a window would be empty", r.st.DumpMs, r.st.AttMs, r.st.RecMs)
	}
	for i := 1; i <= 3; i++ {
		name := fmt.Sprintf("cal-%d", i)
		if err := r.deleteSnapshot(name); err != nil {
			return nil, err
		}
		delete(r.st.Att, name)
	}
	e, err := r.checkE(map[string]bool{r.st.Att[r.st.S0]: true}, "", true)
	if err != nil {
		return nil, err
	}
	actx.Log("  v3_vs_snapattach setup: S0=%s dump %.0f ms, hand-over to att/ %.0f ms, to record %.0f ms; att/ %d object(s), orphans after cleaning %d",
		r.st.S0, r.st.DumpMs, r.st.AttMs, r.st.RecMs, e.Objects, e.After)
	if !e.OK {
		return nil, fmt.Errorf("setup: orphans %v, missing %v after the calibration snapshots' cleaning", e.Orphans, e.Missing)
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
	s0Exp := path.Join(r.st.Work, "expect-"+r.st.S0+".json")
	s0Set := map[string]bool{r.st.Att[r.st.S0]: true}
	// The baseline: every detector passes on the untouched state.
	list, err := r.list()
	if err != nil {
		return nil, err
	}
	if b := r.checkB(list); !b.OK {
		return nil, fmt.Errorf("selftest baseline: (b) fails with no fault: %v", b.Failures)
	}
	if v, size, _, err := r.restoreVerify(r.st.S0, s0Exp, false); err != nil {
		return nil, fmt.Errorf("selftest baseline: (c) %w", err)
	} else if err := verifyCovers(v, size); err != nil {
		return nil, fmt.Errorf("selftest baseline: (c) fails with no fault: %w", err)
	}
	if e, err := r.checkE(s0Set, "", false); err != nil {
		return nil, err
	} else if !e.OK {
		return nil, fmt.Errorf("selftest baseline: (e) orphans %v missing %v with no fault", e.Orphans, e.Missing)
	}
	var seen []string
	// (b): an attached snapshot whose att/ object is removed; the failure names it.
	if err := r.pause(); err != nil {
		return nil, err
	}
	if _, _, err := r.attached("st-b", r.st.MemBytes, false, true, false); err != nil {
		return nil, err
	}
	if err := r.resume(); err != nil {
		return nil, err
	}
	u, _ := r.attURL()
	obj := r.st.Att["st-b"]
	if _, stderr, code, err := r.node.Run(r.ctx, fmt.Sprintf("curl -s -f -X DELETE %s", shellQuote(u+"/"+obj))); err != nil || code != 0 {
		return nil, fmt.Errorf("selftest: remove %s: %s", obj, setFirstLine(stderr))
	}
	if list, err = r.list(); err != nil {
		return nil, err
	}
	if b := r.checkB(list); !b.OK && strings.Contains(strings.Join(b.Failures, " "), "st-b") {
		seen = append(seen, "b")
	}
	if err := r.deleteSnapshot("st-b"); err != nil {
		return nil, err
	}
	delete(r.st.Att, "st-b")
	// (c): S0 restored, one block of its working set corrupted; the failure names that block.
	if v, size, lba, err := r.restoreVerify(r.st.S0, s0Exp, true); err != nil {
		return nil, err
	} else if verifyCovers(v, size) != nil && len(v.Mismatched) == 1 && v.Mismatched[0] == lba {
		seen = append(seen, "c")
	}
	// (e): a stray att/ object, counted with no cleaning; the failure names it.
	stray := path.Join(r.st.Work, "stray")
	if _, stderr, code, err := r.node.Run(r.ctx, fmt.Sprintf("head -c 4096 /dev/urandom > %s && curl -s -f -F file=@%s %s/", shellQuote(stray), shellQuote(stray), shellQuote(u))); err != nil || code != 0 {
		return nil, fmt.Errorf("selftest: stray object: %s", setFirstLine(stderr))
	}
	if e, err := r.checkE(s0Set, "", false); err != nil {
		return nil, err
	} else if !e.OK && strings.Join(e.Orphans, ",") == "stray" && len(e.Missing) == 0 {
		seen = append(seen, "e")
	}
	if _, stderr, code, err := r.node.Run(r.ctx, fmt.Sprintf("curl -s -f -X DELETE %s", shellQuote(u+"/stray"))); err != nil || code != 0 {
		return nil, fmt.Errorf("selftest: remove the stray object: %s", setFirstLine(stderr))
	}
	actx.Log("  v3_vs_snapattach selftest: baseline clean; detectors that failed naming their fault: %v (want [b c e]); lease waits %d, max %.0f ms", seen, r.st.LeaseWaits, r.st.LeaseWaitMaxMs)
	if strings.Join(seen, ",") != "b,c,e" {
		return nil, fmt.Errorf("selftest: only %v of [b c e] failed naming the injected fault", seen)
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
	From       string  // answer | handover | att (the att/ object seen) | rec (the record seen)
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
		4: {From: "att", Lo: 0, Hi: 0}, // at once: the object is seen, the record may follow within ms
		5: {From: "answer", Lo: 0, Hi: dumpMs + recMs},
		6: {From: "rec", Lo: 0, Hi: 100}, // after the record is seen: where a lost snapshot shows
	}
}

func (w sdWindow) draw(rng *rand.Rand) time.Duration {
	return time.Duration((w.Lo + rng.Float64()*(w.Hi-w.Lo)) * float64(time.Millisecond))
}

// sampled says whether trial i (0-based) of a window of n restores S0 (c):
// every 5th and the window's last.
func sampled(i, n int) bool { return i%5 == 4 || i == n-1 }

// sdRow is one P10 trial's result.
type sdRow struct {
	Trial          int                `json:"trial"`
	IdleMs         float64            `json:"idle_ms"` // the wait for an idle HEAD before the trial
	Window         int                `json:"window_drawn"`
	Real           string             `json:"window_real"`
	DelayMs        float64            `json:"delay_ms"`
	From           string             `json:"delay_from"`
	Instants       map[string]float64 `json:"instants_ms"`             // since the answer; absent = not seen
	PollMs         map[string]float64 `json:"poll_ms"`                 // mean observer period
	AttToRecMs     *float64           `json:"att_to_rec_ms,omitempty"` // object first seen -> record first seen
	Name           string             `json:"name"`
	H              uint64             `json:"h"`
	HandedOver     bool               `json:"handed_over"`
	HandOverErr    string             `json:"handover_error,omitempty"`
	HandOverStatus int                `json:"handover_status,omitempty"` // the holder's HTTP answer to a failed hand-over; 0 = none came
	RecState       string             `json:"status_before_kill,omitempty"`
	InstClass      string             `json:"window_by_instants"`
	TokenStatus    int                `json:"status_by_token_after_restart"`
	Named          bool               `json:"s1_named"`
	NamedAtLSN     uint64             `json:"s1_cut_lsn,omitempty"`
	Lost           bool               `json:"s1_lost"`
	SettleSize     int                `json:"settle_expected"`
	Settle         sdVerify           `json:"settle"`
	B              sdB                `json:"b"`
	C              *sdVerify          `json:"c,omitempty"`
	CSize          int                `json:"c_expected,omitempty"`
	CSkipped       bool               `json:"c_skipped"`
	D              *sdVerify          `json:"d,omitempty"`
	DSize          int                `json:"d_expected,omitempty"`
	DSkipped       string             `json:"d_skipped,omitempty"`
	E              sdE                `json:"e"`
	Claim          string             `json:"claim"`
	Fail           string             `json:"fail,omitempty"`
}

const sdClaim = "the written set of every named snapshot reads back (working set only)"

func (r *sdRun) p10(actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	if optionalParam(act, "skip") == "true" {
		actx.Log("  v3_vs_snapattach p10: skip=true")
		return map[string]string{"value": "0", "skipped": "1"}, nil
	}
	accept, aerr := acceptParam(optionalParam(act, "accept_unknown"))
	if aerr != nil {
		return nil, fmt.Errorf("v3_vs_snapattach p10: %w", aerr)
	}
	minPer, err := strictInt(optionalParam(act, "min_per_window"), 5)
	if err != nil {
		return nil, fmt.Errorf("v3_vs_snapattach p10: min_per_window is an integer (%v)", err)
	}
	ws := optionalParam(act, "windows")
	if ws == "" {
		ws = "1,2,3,4,5,6"
	}
	win := windows(r.st.DumpMs, r.st.AttMs, r.st.RecMs)
	var order []int
	for _, f := range strings.Split(ws, ",") {
		w, err := strconv.Atoi(strings.TrimSpace(f))
		if _, ok := win[w]; err != nil || !ok {
			return nil, fmt.Errorf("v3_vs_snapattach p10: windows %q (of 1-6)", ws)
		}
		order = append(order, w)
	}
	counts, err := trialCounts(optionalParam(act, "trials"), len(order))
	if err != nil || minPer < 1 {
		return nil, fmt.Errorf("v3_vs_snapattach p10: trials 1..50 per window (one count, or one per window), min_per_window >= 1 (skip=true to skip): %v", err)
	}
	if need, have := sparesFor(counts), len(r.s.Spares)-r.st.SpareNext; have < need {
		return nil, fmt.Errorf("v3_vs_snapattach p10: %d spares left, %d restores possible ((d) on every trial, (c) on each window's sample)", have, need)
	}
	rng := rand.New(rand.NewSource(time.Now().UnixNano()))
	sum := sdSummary{Real: map[string]int{}, RealFails: map[string]int{}}
	required := requiredWindows(order)
	finish := func(err error) (map[string]string, error) {
		return r.p10Finish(actx, &sum, minPer, required, accept, err)
	}
	entry, err := r.p10Entry()
	sum.Entry = &entry
	if aerr := r.appendRow("p10-entry", entry, ""); aerr != nil && err == nil {
		err = aerr
	}
	actx.Log("  p10 entry census: att/ objects %d, named %d, orphans %v, missing %v; cleaning %v %s (waited %d ms)",
		entry.Objects, entry.Named, entry.Orphans, entry.Missing, entry.Cleaned, entry.CleanSession, entry.WaitedMs)
	if err != nil {
		return finish(err)
	}
	for _, p := range trialPlan(order, counts) {
		w := p.Window
		r.st.Trials++
		row := r.trial(r.st.Trials, w, win[w], rng, p.Sampled)
		sum.add(row)
		if err := r.appendRow("p10", row, p10CSV(row)); err != nil {
			return finish(err)
		}
		actx.Log("  p10 trial %d drawn %d real %s delay %.0f ms: named=%v lost=%v b=%v c=%s d=%s e=%d->%d %s", row.Trial, w, row.Real, row.DelayMs,
			row.Named, row.Lost, row.B.OK, verdict(row.C, row.CSkipped), verdict(row.D, row.DSkipped != ""), row.E.Before, row.E.After, row.Fail)
		if row.Fail != "" {
			return finish(fmt.Errorf("p10 trial %d (drawn %d, real %s): %s (stop rule: store and logs kept)", row.Trial, w, row.Real, row.Fail))
		}
	}
	return finish(nil)
}

// strictInt reads an integer parameter: empty is the default, anything
// else must parse.
func strictInt(raw string, def int) (int, error) {
	if raw == "" {
		return def, nil
	}
	return strconv.Atoi(raw)
}

// sdSummary totals a p10 run (results/p10-summary.jsonl).
type sdSummary struct {
	Trials       int               `json:"trials"`
	IdleWaits    int               `json:"idle_waits_nonzero"` // trials that waited for an idle HEAD
	IdleMaxMs    float64           `json:"idle_max_ms"`
	Failed       int               `json:"failed"`
	Real         map[string]int    `json:"trials_per_real_window"`
	RealFails    map[string]int    `json:"fails_per_real_window"`
	Verdicts     map[string]string `json:"verdicts"`
	MinPerWindow int               `json:"min_per_window"`
	Required     []string          `json:"required_windows"`
	CDone        int               `json:"c_done"`
	CSkipped     int               `json:"c_skipped"`
	DDone        int               `json:"d_done"`
	DSkipped     int               `json:"d_skipped"`
	Named        int               `json:"s1_named"`
	Lost         int               `json:"s1_lost"`
	Pending      int               `json:"pending_blocks"`
	Landed       int               `json:"pending_landed"`
	Blocks       int               `json:"blocks_compared"`
	Claim        string            `json:"claim"`
	W4Gaps       []float64         `json:"window4_att_to_rec_ms,omitempty"` // the drawn-4 trials' object -> record gaps
	Entry        *sdE              `json:"entry_census,omitempty"`          // att/ at P10's start (p10Entry)
	DeleteBusy   int               `json:"delete_busy_waits"`               // snapshot deletes that waited out 409 layout_busy (whole run)
	DeleteBusyMs float64           `json:"delete_busy_max_ms"`              // the longest such wait
	Accepted     string            `json:"accepted_unknown,omitempty"`      // the UNKNOWN window accept_unknown names, with its gaps
}

func (s *sdSummary) add(r sdRow) {
	s.Trials++
	if r.IdleMs > 0 {
		s.IdleWaits++
		s.IdleMaxMs = max(s.IdleMaxMs, r.IdleMs)
	}
	s.Claim = sdClaim
	s.Real[r.Real]++
	if r.Window == 4 && r.AttToRecMs != nil {
		s.W4Gaps = append(s.W4Gaps, *r.AttToRecMs)
	}
	if r.Fail != "" {
		s.Failed++
		s.RealFails[r.Real]++
	}
	if r.C != nil {
		s.CDone++
		s.Blocks += r.C.BlocksCompared
	} else {
		s.CSkipped++
	}
	if r.D != nil {
		s.DDone++
		s.Blocks += r.D.BlocksCompared
	} else {
		s.DSkipped++
	}
	if r.Named {
		s.Named++
	}
	if r.Lost {
		s.Lost++
	}
	s.Pending += r.Settle.Pending
	s.Landed += r.Settle.PendingLanded
	s.Blocks += r.Settle.BlocksCompared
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
	row := sdRow{Trial: n, Window: w, From: win.From, Name: fmt.Sprintf("p10-%03d", n), Claim: sdClaim, Real: "none"}
	fail := func(f string, a ...any) sdRow { row.Fail = fmt.Sprintf(f, a...); return row }
	if r.st.WriterPID == "" {
		if err := r.writerStart(); err != nil {
			return fail("%v", err)
		}
	}
	time.Sleep(time.Duration(200+rng.Intn(800)) * time.Millisecond)
	idle, err := r.headIdle(sdIdleBound)
	row.IdleMs = ms(idle)
	if err != nil {
		return fail("%v", err)
	}
	if err := r.pause(); err != nil {
		return fail("%v", err)
	}
	expect, dSize, err := r.expectAt(row.Name)
	if err != nil {
		return fail("%v", err)
	}
	delay := win.draw(rng)
	row.DelayMs = ms(delay)
	a, _, err := r.snapshot(row.Name)
	var in sdInstants
	in.Answer = time.Now()
	if err != nil {
		_ = r.resume()
		return fail("%v", err)
	}
	row.H = a.H
	r.st.H[row.Name] = a.H

	ctx, cancel := context.WithCancel(r.ctx)
	defer cancel()
	killed := make(chan sdKill, 1)
	var sent atomic.Bool // the kill's timer fired: KILL is being sent
	armed := false
	killAt := func(origin time.Time) {
		armed = true
		go func() {
			select {
			case <-time.After(time.Until(origin.Add(delay))):
			case <-ctx.Done():
				killed <- sdKill{off: true}
				return
			}
			sent.Store(true)
			lo, hi, err := r.killHolder()
			killed <- sdKill{lo: lo, hi: hi, err: err}
		}()
	}
	obs := r.observe(ctx, a.Token)
	if win.From == "answer" {
		killAt(in.Answer)
	}
	file, sum, _, err := r.memory(row.Name, r.st.MemBytes)
	if err != nil {
		cancel() // the scheduled kill is called off
		if armed {
			<-killed
		}
		obs.stop()
		_ = r.resume()
		return fail("%v", err)
	}
	r.st.Att[row.Name] = sum
	defer r.removeMemory(file)
	obs.watchAtt(sum)
	k, got := killAfterDump(killed, &sent, win.NoHandOver)
	if !got {
		in.HandStart = time.Now()
		if win.From == "handover" {
			killAt(in.HandStart) // the timer runs before the call: a kill may fall inside it
		}
		if _, st, err := r.handOver(a.Token, file); err != nil {
			row.HandOverErr, row.HandOverStatus = err.Error(), st
		} else {
			row.HandedOver = true
		}
		in.HandEnd = time.Now()
		_ = r.resume()
		switch win.From {
		case "att":
			select {
			case <-obs.attCh:
				killAt(obs.attSeen())
			case <-time.After(120 * time.Second):
				obs.stop()
				return fail("the attachment object was not seen within 120 s of the hand-over: no kill sent")
			}
		case "rec":
			select {
			case <-obs.recCh:
				killAt(obs.recSeen())
			case <-time.After(300 * time.Second):
				obs.stop()
				return fail("the record was not seen within 300 s of the hand-over: no kill sent")
			}
		}
		k = <-killed
	}
	_ = r.resume() // a stopped writer would not act on the restart's TERM
	obs.stop()
	obs.merge(&in)
	in.KillLo, in.KillHi = k.lo, k.hi
	row.InstClass = classifyKill(w, in)
	row.Real = row.InstClass
	row.Instants, row.PollMs, row.RecState = obs.report(in)
	row.AttToRecMs = attToRec(in)
	var f sdFacts
	if k.off || k.err != nil {
		f.KillErr = fmt.Sprintf("kill: %v (called off: %v)", k.err, k.off)
	}
	decide := func() bool { row.Fail = judge(&row, f, in); return row.Fail != "" }
	if decide() {
		return row
	}
	if err := r.restart(); err != nil {
		return fail("%v", err)
	}
	f.Restarted = true
	row.TokenStatus, _, _ = r.status(a.Token)
	_, jsize, err := r.expectAt(fmt.Sprintf("journal-%03d", n))
	if err != nil {
		return fail("%v", err)
	}
	row.SettleSize = jsize
	settle, err := r.writerVerb(fmt.Sprintf("settle %s %s %s %d", shellQuote(r.dev), shellQuote(r.st.Seed), shellQuote(r.journal()), r.st.LBAs))
	if err != nil {
		return fail("settle: %v", err)
	}
	row.Settle, f.Settled = settle, true
	if decide() {
		return row
	}
	// The end state, before any cleaning: is the snapshot named, is its object present?
	list, err := r.list()
	if err != nil {
		return fail("%v", err)
	}
	for _, s := range list {
		if s.Name == row.Name {
			row.Named, row.NamedAtLSN = true, s.CutLSN
		}
	}
	names, err := r.attNames()
	if err != nil {
		return fail("%v", err)
	}
	for _, nm := range names {
		f.ObjPresent = f.ObjPresent || nm == sum
	}
	f.Listed, f.EndRead = true, true
	if decide() {
		return row
	}
	if !row.Named {
		delete(r.st.Att, row.Name)
	}
	row.B, f.BChecked = r.checkB(list), true
	if decide() {
		return row
	}
	if row.Named {
		v, size, _, err := r.restoreVerify(row.Name, expect, false)
		if err != nil {
			return fail("(d) %v", err)
		}
		row.D, row.DSize, f.DExpected = &v, size, dSize
	} else {
		row.DSkipped = "not named"
	}
	if decide() {
		return row
	}
	if sample {
		v, size, _, err := r.restoreVerify(r.st.S0, path.Join(r.st.Work, "expect-"+r.st.S0+".json"), false)
		if err != nil {
			return fail("(c) %v", err)
		}
		row.C, row.CSize = &v, size
	} else {
		row.CSkipped = true
	}
	if decide() {
		return row
	}
	clean := ""
	if row.Named {
		clean = row.Name // its deletion runs the cleaning
	}
	e, err := r.checkE(r.attachedExpected(list, clean), clean, true)
	row.E, f.EChecked = e, true
	if row.Named {
		delete(r.st.Att, row.Name)
	}
	if err != nil {
		return fail("(e) %v", err)
	}
	decide()
	return row
}

// sdObserver polls the run's status and the att/ listing from the answer
// until the kill. A transition lies between the last poll that did not see it
// (taken when that request was sent) and the first that did (taken when it
// returned).
type sdObserver struct {
	r       *sdRun
	mu      sync.Mutex
	in      sdInstants
	state   string
	polls   map[string]int
	busy    map[string]time.Duration
	stopCh  chan struct{}
	wg      sync.WaitGroup
	attCh   chan struct{}
	recCh   chan struct{}
	once    sync.Once
	recOnce sync.Once
	stopped bool
}

func (r *sdRun) observe(ctx context.Context, token string) *sdObserver {
	o := &sdObserver{r: r, stopCh: make(chan struct{}), attCh: make(chan struct{}), recCh: make(chan struct{}), polls: map[string]int{}, busy: map[string]time.Duration{}}
	o.wg.Add(1)
	go func() {
		defer o.wg.Done()
		for {
			select {
			case <-o.stopCh:
				return
			case <-ctx.Done():
				return
			default:
			}
			sent := time.Now()
			status, a, err := r.status(token)
			back := time.Now()
			o.mu.Lock()
			o.polls["rec"]++
			o.busy["rec"] += back.Sub(sent)
			if err == nil && status == 200 {
				switch a.State {
				case "running":
					o.in.RecNotSeen = sent
				case "succeeded":
					if o.in.RecSeen.IsZero() {
						o.in.RecSeen, o.state = back, a.State
					}
				default:
					if o.state == "" {
						o.state = a.State + " " + a.Code
					}
				}
			}
			done := !o.in.RecSeen.IsZero()
			o.mu.Unlock()
			if done {
				o.recOnce.Do(func() { close(o.recCh) })
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	return o
}

// watchAtt starts polling att/ for the object named sha.
func (o *sdObserver) watchAtt(sha string) {
	o.wg.Add(1)
	go func() {
		defer o.wg.Done()
		for {
			select {
			case <-o.stopCh:
				return
			default:
			}
			sent := time.Now()
			seen, err := o.r.attHas(sha)
			back := time.Now()
			o.mu.Lock()
			o.polls["att"]++
			o.busy["att"] += back.Sub(sent)
			if err == nil {
				if seen {
					o.in.AttSeen = back
				} else {
					o.in.AttNotSeen = sent
				}
			}
			o.mu.Unlock()
			if seen {
				o.once.Do(func() { close(o.attCh) })
				return
			}
			time.Sleep(20 * time.Millisecond) // the record poll's period
		}
	}()
}

func (o *sdObserver) recSeen() time.Time {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.in.RecSeen
}

func (o *sdObserver) attSeen() time.Time {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.in.AttSeen
}

func (o *sdObserver) stop() {
	o.mu.Lock()
	if o.stopped {
		o.mu.Unlock()
		return
	}
	o.stopped = true
	o.mu.Unlock()
	close(o.stopCh)
	o.wg.Wait()
}

// merge copies every observed instant into in, including those after the
// kill: classifyKill places the kill by its own interval, so a later
// observation only shows a transition the polls could not place (ambiguous).
func (o *sdObserver) merge(in *sdInstants) {
	o.mu.Lock()
	defer o.mu.Unlock()
	in.AttNotSeen, in.AttSeen, in.RecNotSeen, in.RecSeen = o.in.AttNotSeen, o.in.AttSeen, o.in.RecNotSeen, o.in.RecSeen
}

// report renders the instants (ms since the answer), the mean poll periods
// and the status state seen before the kill.
func (o *sdObserver) report(in sdInstants) (map[string]float64, map[string]float64, string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	inst := map[string]float64{}
	put := func(k string, t time.Time) {
		if !t.IsZero() {
			inst[k] = ms(t.Sub(in.Answer))
		}
	}
	put("handover_start", in.HandStart)
	put("handover_end", in.HandEnd)
	put("att_not_seen", in.AttNotSeen)
	put("att_seen", in.AttSeen)
	put("rec_not_seen", in.RecNotSeen)
	put("rec_seen", in.RecSeen)
	put("kill_lo", in.KillLo)
	put("kill_hi", in.KillHi)
	poll := map[string]float64{}
	for k, n := range o.polls {
		if n > 0 {
			poll[k] = ms(o.busy[k]) / float64(n)
		}
	}
	state := o.state
	if state == "" && !in.RecNotSeen.IsZero() {
		state = "running"
	}
	return inst, poll, state
}

func p10CSV(r sdRow) string {
	return fmt.Sprintf("%d,%d,%s,%.1f,%v,%v,%v,%v,%s,%s,%d,%d,%.0f,%q", r.Trial, r.Window, r.Real, r.DelayMs, r.Named, r.Lost, r.Settle.OK, r.B.OK,
		verdict(r.C, r.CSkipped), verdict(r.D, r.DSkipped != ""), r.E.Before, r.E.After, r.IdleMs, r.Fail)
}

const p10Header = "trial,window_drawn,window_real,delay_ms,s1_named,s1_lost,settle_ok,b_ok,c,d,e_orphans_before,e_orphans_after,idle_ms,fail"
const p8Header = "cell,trial,log_bytes,mem_bytes,answer_ms,pause_ms,record_ms,state,idle_ms"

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
	if csv == "" {
		cmd = fmt.Sprintf("mkdir -p %[1]s && printf '%%s\\n' %[2]s >> %[1]s/%[3]s.jsonl", shellQuote(dir), shellQuote(string(b)), kind)
	}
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
	IdleMs   float64 `json:"idle_ms"`            // the wait for an idle HEAD before the snapshot
	Readback string  `json:"readback,omitempty"` // "ok": the attachment read back and hashed equal to the dump
}

// sdAttached is (*sdRun).attached; a test replaces it to run a P8 cell.
var sdAttached = (*sdRun).attached

// p8 runs one cell: before each snapshot, log_bytes of random data are
// written past the writer's working set (the log since the last cut), the
// writer stays stopped (the pause), and the snapshot is timed.
func (r *sdRun) p8(actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	cell := requireParam(act, actx, "cell")
	logBytes := int64(actions.ParseInt(optionalParam(act, "log_bytes"), 0))
	mem := int64(actions.ParseInt(optionalParam(act, "mem_bytes"), int(r.st.MemBytes)))
	count := actions.ParseInt(optionalParam(act, "count"), 10)
	readback := optionalParam(act, "readback") == "true"
	if optionalParam(act, "skip") == "true" {
		actx.Log("  v3_vs_snapattach p8 %s: skip=true", cell)
		return map[string]string{"value": "0", "skipped": "1"}, nil
	}
	if !regexp.MustCompile(`^[a-z0-9-]{1,32}$`).MatchString(cell) || logBytes < 0 || logBytes%(1<<20) != 0 || count < 1 || count > 100 {
		return nil, errors.New("v3_vs_snapattach p8: cell [a-z0-9-], log_bytes a multiple of 1 MiB, count 1..100")
	}
	off := int64(r.st.LBAs) * 4096
	if uint64(off+logBytes) > r.s.SizeBytes {
		return nil, fmt.Errorf("p8: log_bytes %d past the volume", logBytes)
	}
	if err := r.p8Room(count); err != nil {
		return nil, err
	}
	if r.st.WriterPID != "" { // the writer stays stopped through P8
		if err := r.pause(); err != nil {
			return nil, err
		}
	}
	var answers []float64
	var kept []string
	idleWaits, idleMax := 0, 0.0
	for i := 1; i <= count; i++ {
		if logBytes > 0 {
			cmd := fmt.Sprintf("dd if=/dev/urandom of=%s bs=1M seek=%d count=%d oflag=direct conv=notrunc status=none", shellQuote(r.dev), off>>20, logBytes>>20)
			if _, stderr, code, err := r.node.RunRoot(r.ctx, cmd); err != nil || code != 0 {
				return nil, fmt.Errorf("p8 log: %s", setFirstLine(stderr))
			}
		}
		name := fmt.Sprintf("p8-%s-%02d", cell, i)
		kept = append(kept, name)
		end, t, err := sdAttached(r, name, mem, false, true, false)
		row := sdP8Row{Cell: cell, Trial: i, LogBytes: logBytes, MemBytes: mem, AnswerMs: ms(t.Answer), PauseMs: ms(t.Pause), RecordMs: ms(t.ToRec), State: end.State, IdleMs: ms(t.Idle)}
		if row.IdleMs > 0 {
			idleWaits++
			idleMax = max(idleMax, row.IdleMs)
		}
		if err != nil {
			row.State = "error: " + err.Error()
		} else if readback {
			// a success answer does not show the stored object is readable:
			// read it back and hash it against the dump
			status, got, rec, ferr := r.fetchAttachment(name)
			want := r.st.Att[name]
			if ferr == nil && status == 200 && got == want && rec == want {
				row.Readback = "ok"
			} else {
				err = fmt.Errorf("attachment readback: status %d body %s record %s want %s %v", status, short(got), short(rec), short(want), ferr)
				row.Readback = "failed: " + err.Error()
			}
		}
		if aerr := r.appendRow("p8", row, fmt.Sprintf("%s,%d,%d,%d,%.2f,%.2f,%.2f,%q,%.0f", cell, i, logBytes, mem, row.AnswerMs, row.PauseMs, row.RecordMs, row.State, row.IdleMs)); aerr != nil {
			return nil, aerr
		}
		if err != nil {
			return nil, fmt.Errorf("p8 %s: %w", name, err)
		}
		answers = append(answers, row.AnswerMs)
	}
	// The cell's names leave HEAD, so the next cell has room.
	if err := r.releaseNames(kept); err != nil {
		return nil, fmt.Errorf("p8 %s: %w", cell, err)
	}
	sort.Float64s(answers)
	p := func(q float64) float64 { return answers[int(q*float64(len(answers)-1)+0.5)] }
	actx.Log("  p8 cell %s: n=%d answer p50 %.1f p99 %.1f max %.1f ms; idle waits %d, max %.0f ms; delete busy waits %d, max %.0f ms (run so far)", cell, len(answers), p(0.5), p(0.99), answers[len(answers)-1], idleWaits, idleMax, r.st.DeleteBusyWaits, r.st.DeleteBusyMaxMs)
	return map[string]string{"value": strconv.Itoa(len(answers)), "p50_ms": fmt.Sprintf("%.2f", p(0.5)), "p99_ms": fmt.Sprintf("%.2f", p(0.99)),
		"max_ms": fmt.Sprintf("%.2f", answers[len(answers)-1])}, nil
}

// --- checks as pure functions ------------------------------------------------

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
	have := map[string]bool{}
	for _, n := range names {
		have[n] = true
		if !expected[n] {
			orphanNames = append(orphanNames, n)
		}
	}
	for n := range expected {
		if !have[n] {
			missing = append(missing, n)
		}
	}
	sort.Strings(orphanNames)
	sort.Strings(missing)
	return orphanNames, missing
}

// verifyCovers: a verify passes only when it compared the whole expectation.
func verifyCovers(v sdVerify, size int) error {
	switch {
	case size <= 0:
		return errors.New("an empty expectation: nothing was compared")
	case v.BlocksCompared != size:
		return fmt.Errorf("compared %d blocks of an expectation of %d", v.BlocksCompared, size)
	case v.ReadErrors > 0:
		return fmt.Errorf("%d read errors", v.ReadErrors)
	case !v.OK:
		return fmt.Errorf("%d of %d blocks differ (first %v)", v.MismatchedCount, v.BlocksCompared, v.Mismatched)
	}
	return nil
}

// classifyKill names the window the kill really fell in, from the instants.
func classifyKill(drawn int, in sdInstants) string {
	lo, hi := in.KillLo, in.KillHi
	// the kill's interval overlaps the open interval (a, b)
	straddles := func(a, b time.Time) bool { return !a.IsZero() && !b.IsZero() && hi.After(a) && lo.Before(b) }
	switch {
	case in.HandStart.IsZero(), hi.Before(in.HandStart):
		return "1" // answer to hand-over
	case lo.Before(in.HandStart):
		return "ambiguous"
	}
	if !in.RecSeen.IsZero() {
		if !lo.Before(in.RecSeen) {
			return "after-record"
		}
		if straddles(in.RecNotSeen, in.RecSeen) {
			return "ambiguous"
		}
	}
	if !in.AttSeen.IsZero() {
		if !lo.Before(in.AttSeen) {
			return "4" // the object stored, before the record
		}
		if straddles(in.AttNotSeen, in.AttSeen) {
			return "ambiguous"
		}
		return "2-3" // hand-over to the object stored
	}
	if !in.RecSeen.IsZero() {
		return "ambiguous" // the record seen, its object never: the kill cannot be placed
	}
	return "2-3"
}

// lostSnapshot: success was observed before the kill, and the snapshot is not
// listed after the restart.
func lostSnapshot(in sdInstants, listed bool) bool {
	return !listed && !in.RecSeen.IsZero() && in.RecSeen.Before(in.KillLo)
}

// sparesNeeded is the restores a p10 run may need: (d) on every trial, (c)
// on each window's sample.
// trialCounts reads p10's trials: one count for every window (the default
// 10), or a list with one count per window, in the windows' order.
func trialCounts(raw string, windows int) ([]int, error) {
	fields := []string{raw}
	if strings.Contains(raw, ",") {
		fields = strings.Split(raw, ",")
		if len(fields) != windows {
			return nil, fmt.Errorf("trials %q: %d counts for %d windows", raw, len(fields), windows)
		}
	}
	counts := make([]int, windows)
	for k := range counts {
		f := fields[0]
		if len(fields) > 1 {
			f = strings.TrimSpace(fields[k])
		}
		n, err := strictInt(f, 10)
		if err != nil || n < 1 || n > 50 || len(fields) > 1 && f == "" {
			return nil, fmt.Errorf("trials %q: 1..50 a window", raw)
		}
		counts[k] = n
	}
	return counts, nil
}

// sdPlanned is one planned p10 trial: its drawn window and whether it is
// that window's (c) sample.
type sdPlanned struct {
	Window  int
	Sampled bool
}

// trialPlan is p10's trials in order: counts[k] trials of window order[k].
func trialPlan(order, counts []int) []sdPlanned {
	var plan []sdPlanned
	for k, w := range order {
		for i := 0; i < counts[k]; i++ {
			plan = append(plan, sdPlanned{w, sampled(i, counts[k])})
		}
	}
	return plan
}

// sparesFor is the restores a p10 run may need: (d) on every trial and (c)
// on each window's samples.
func sparesFor(counts []int) int {
	n := 0
	for _, c := range counts {
		n += sparesNeeded(c, 1)
	}
	return n
}

func sparesNeeded(per, windows int) int {
	samples := 0
	for i := 0; i < per; i++ {
		if sampled(i, per) {
			samples++
		}
	}
	return windows * (per + samples)
}

// windowVerdicts: per real window, PASS with at least min trials and no
// failure, UNKNOWN with fewer, FAIL with any failure.
func windowVerdicts(counts, fails map[string]int, min int) map[string]string {
	out := map[string]string{}
	for k, n := range counts {
		switch {
		case fails[k] > 0:
			out[k] = "FAIL"
		case n < min:
			out[k] = "UNKNOWN"
		default:
			out[k] = "PASS"
		}
	}
	return out
}

// --- the trial's decisions ---------------------------------------------------

// sdFacts are what judge decides a trial from, beyond its row.
type sdFacts struct {
	KillErr            string
	Restarted, Settled bool
	Listed, EndRead    bool // the snapshot list and the att/ names read after the restart, before any cleaning
	ObjPresent         bool // the trial's attachment object is in att/ after the restart
	BChecked, EChecked bool
	DExpected          int // the expectation's size at the pause
}

// judge returns the trial's first failure among the facts gathered so far,
// and sets its real window and lost flag.
func judge(row *sdRow, f sdFacts, in sdInstants) string {
	if f.KillErr != "" {
		return f.KillErr
	}
	// a transport error after a kill that completed before the call is the
	// kill's doing: a window-1 trial, held to window 1's end state below
	afterKill := row.HandOverErr != "" && row.HandOverStatus == 0 && !in.KillHi.IsZero() && !in.HandStart.IsZero() && in.KillHi.Before(in.HandStart)
	if row.HandOverErr != "" && !afterKill && !killDuring(in, in.HandStart, in.HandEnd) {
		row.Real = "harness-fault"
		return "hand-over failed while the holder was alive: " + row.HandOverErr
	}
	if f.Settled {
		if err := verifyCovers(row.Settle, row.SettleSize); err != nil {
			return "settle (acknowledged writes after the kill): " + err.Error()
		}
	}
	if !f.Listed || !f.EndRead {
		return ""
	}
	if row.Lost = lostSnapshot(in, row.Named); row.Lost {
		return fmt.Sprintf("(d) %s succeeded before the kill (status seen) and is not listed after the restart", row.Name)
	}
	if afterKill && (row.Named || f.ObjPresent) {
		return fmt.Sprintf("the hand-over never reached the holder (killed before it), yet after the restart named %v, attachment object %v", row.Named, f.ObjPresent)
	}
	row.Real = finalClass(row.InstClass, f.ObjPresent, row.Named)
	if f.BChecked && !row.B.OK {
		return fmt.Sprintf("(b) %v", row.B.Failures)
	}
	if row.Named && row.NamedAtLSN != row.H {
		return fmt.Sprintf("(d) %s named at LSN %d, answered H %d", row.Name, row.NamedAtLSN, row.H)
	}
	if row.D != nil {
		if row.DSize != f.DExpected {
			return fmt.Sprintf("(d) expectation read %d blocks, %d at the pause", row.DSize, f.DExpected)
		}
		if err := verifyCovers(*row.D, row.DSize); err != nil {
			return "(d) " + err.Error()
		}
	}
	if row.C != nil {
		if err := verifyCovers(*row.C, row.CSize); err != nil {
			return "(c) " + err.Error()
		}
	}
	if f.EChecked && !row.E.OK {
		if !row.E.Cleaned {
			return fmt.Sprintf("(e) orphans %v, missing %v; no cleaning seen in the holder's log after the delete", row.E.Orphans, row.E.Missing)
		}
		return fmt.Sprintf("(e) orphans %v, missing %v after cleaning %s", row.E.Orphans, row.E.Missing, row.E.CleanSession)
	}
	return ""
}

// killDuring: the kill's interval overlaps [a, b].
func killDuring(in sdInstants, a, b time.Time) bool {
	return !a.IsZero() && !b.IsZero() && !in.KillHi.Before(a) && !in.KillLo.After(b)
}

// finalClass combines the instants' class with what the restart found.
func finalClass(inst string, present, named bool) string {
	end := "before-object"
	switch {
	case named:
		end = "after-record"
	case present:
		end = "4"
	}
	switch {
	case inst == "1" && end == "before-object", inst == "2-3" && end == "before-object", inst == "4" && end == "4", inst == "after-record" && end == "after-record":
		return inst
	}
	return "ambiguous" // the instants and the end state disagree, or the instants could not place the kill
}

// p10Finish summarizes P10, applies the accepted UNKNOWN window, writes the
// summary row and gives the step's outputs.
func (r *sdRun) p10Finish(actx *tr.ActionContext, sum *sdSummary, minPer int, required []string, accept string, err error) (map[string]string, error) {
	serr := summarize(sum, minPer, required)
	if serr != nil && err == nil {
		if ok, text := acceptUnknown(sum, accept, required); ok {
			sum.Accepted, serr = text, nil
			actx.Log("  p10: %s", text)
		}
	}
	sum.DeleteBusy, sum.DeleteBusyMs = r.st.DeleteBusyWaits, r.st.DeleteBusyMaxMs
	if aerr := r.appendRow("p10-summary", sum, ""); aerr != nil && err == nil {
		err = aerr
	}
	actx.Log("  p10 summary: trials %d, real windows %v, verdicts %v, restores c %d/%d skipped, d %d/%d skipped, pending %d (landed %d), lost %d; idle waits %d, max %.0f ms; lease waits %d, max %.0f ms; delete busy waits %d, max %.0f ms",
		sum.Trials, sum.Real, sum.Verdicts, sum.CDone, sum.CSkipped, sum.DDone, sum.DSkipped, sum.Pending, sum.Landed, sum.Lost, sum.IdleWaits, sum.IdleMaxMs, r.st.LeaseWaits, r.st.LeaseWaitMaxMs, sum.DeleteBusy, sum.DeleteBusyMs)
	out := map[string]string{"value": strconv.Itoa(sum.Trials - sum.Failed), "failed": strconv.Itoa(sum.Failed)}
	if sum.Accepted != "" {
		out["accepted_unknown"] = accept
	}
	if err != nil {
		return out, err
	}
	return out, serr
}

// acceptParam reads p10's accept_unknown: the one real window whose UNKNOWN
// the run accepts (the scenario says why), or "" (strict).
func acceptParam(raw string) (string, error) {
	switch raw {
	case "", "1", "2-3", "4", "after-record":
		return raw, nil
	}
	return "", fmt.Errorf("accept_unknown %q: empty or one real window (1, 2-3, 4, after-record)", raw)
}

// acceptUnknown says whether a P10 run whose summary failed is the run's
// accepted outcome for window w, and with what text.
// Only when no trial failed, w is required and UNKNOWN (not FAIL), every
// other required window is PASS, and w's drawn trials recorded gaps (only
// window 4 records them). The verdict stays UNKNOWN.
func acceptUnknown(sum *sdSummary, w string, required []string) (bool, string) {
	if w == "" || sum.Failed != 0 || sum.Verdicts[w] != "UNKNOWN" {
		return false, ""
	}
	named := false
	for _, k := range required {
		if k == w {
			named = true
		} else if sum.Verdicts[k] != "PASS" {
			return false, ""
		}
	}
	var gaps []float64
	if w == "4" {
		gaps = sum.W4Gaps
	}
	if !named || len(gaps) == 0 {
		return false, ""
	}
	return true, fmt.Sprintf("window %s UNKNOWN accepted by accept_unknown (not a pass): drawn-%s trials, object first seen -> record first seen: %v ms", w, w, gaps)
}

// requiredWindows are the real windows a P10 verdict needs for the drawn windows.
func requiredWindows(order []int) []string {
	req := []string{"1", "2-3", "4"}
	for _, w := range order {
		if w == 5 || w == 6 {
			return append(req, "after-record") // where a lost snapshot is detected
		}
	}
	return req
}

// summarize sets the verdicts and fails unless every required window passes.
func summarize(sum *sdSummary, minPer int, required []string) error {
	sum.Verdicts = windowVerdicts(sum.Real, sum.RealFails, minPer)
	sum.MinPerWindow, sum.Required = minPer, required
	var bad []string
	for _, k := range required {
		if _, ok := sum.Verdicts[k]; !ok {
			sum.Verdicts[k] = "UNKNOWN" // no trial fell in it
		}
		if sum.Verdicts[k] != "PASS" {
			b := k + "=" + sum.Verdicts[k]
			if k == "4" && len(sum.W4Gaps) > 0 {
				b += fmt.Sprintf(" (drawn-4 trials, object first seen -> record first seen: %v ms)", sum.W4Gaps)
			}
			bad = append(bad, b)
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("p10: real windows not PASS: %s (min %d trials each)", strings.Join(bad, " "), minPer)
	}
	return nil
}
