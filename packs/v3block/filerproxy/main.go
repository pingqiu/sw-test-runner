//go:build ignore

// filerproxy is a filer gRPC front for the release gate's chaos cells X2 (an
// RPC lands after its timeout) and X8 (feature skew). Holders and the CLI
// point --chunk-filer at it; it forwards every call of the filer surface the
// product uses (its filerpb subset) to the real filer. It is built inside
// the product checkout under test, like v3ctl, so the runner module never
// imports the product:
//
//	cp filerproxy/main.go <product>/.runner-filerproxy/main.go   (without the build line)
//	(cd <product> && go build -o <bin>/filerproxy ./.runner-filerproxy)
//
//	filerproxy serve --listen ADDR [--caller LABEL=ADDR ...] --upstream FILER_GRPC --control ADDR --record FILE
//	filerproxy selftest
//
// Callers: --listen is the shared front (caller label ""); each --caller
// LABEL=ADDR is one more front whose calls carry LABEL, so a scenario that
// points each holder at its own front can arm a fault for one caller. A
// label per front, not the gRPC peer address, names the caller: processes
// on one host all reach the proxy from a loopback address with a random
// port, which no address prefix tells apart.
//
// Control (HTTP on --control, loopback only), one JSON object per answer:
//
//	POST /arm?mode=hold&methods=CreateEntry,UpdateEntry,DeleteEntry&n=N[&dir=D][&name=E][&peer=LABEL]
//	    the next N matching mutations are applied under the proxy's own
//	    context (30 s bound) and their reply is held until the caller's
//	    context ends: the caller sees its deadline for a write that landed.
//	    A matching call with no deadline is forwarded unheld (it would wait
//	    forever), recorded, and does not consume the arm.
//	POST /arm?mode=strip_condition&n=N[&dir=D][&name=E][&peer=LABEL]
//	    the next N matching UpdateEntry calls that carry field 6 (condition,
//	    the IF_CHUNKS_EQUAL write condition) are forwarded with it cleared,
//	    as a filer without the feature would ignore it; n=0 means every one
//	    until disarmed.
//	    dir and name match the request's directory and entry name exactly,
//	    peer the caller label exactly; an omitted one matches any. Only a
//	    matching call consumes the arm; any other passes through untouched.
//	POST /disarm      clears every arm.
//	GET  /state       the arms left and the count of calls each mode touched.
//
// Record (--record, JSON lines, appended): one line per call a mode touched,
// written once the call's outcome is known:
//
//	mono_ns, wall_ns     when the line was written
//	mode, method         hold or strip_condition; the RPC
//	directory, name      the request's directory and entry name
//	peer                 the caller label of the front the call came in on
//	held                 hold: the reply was held (false: the caller had no
//	                     deadline, reason "no_deadline", forwarded unheld)
//	applied_grpc_error   the filer's gRPC error for the forwarded call, "" if none
//	applied_reply_error  the refusal the filer reported in the reply body with
//	                     a nil gRPC error ("" if none): CreateEntryResponse
//	                     error and error_code, DeleteEntryResponse error.
//	                     UpdateEntryResponse has no error field: the filer
//	                     refuses an update (a failed condition or
//	                     expected_extended) with a gRPC error.
//	landed               both applied error fields are empty
//	caller_deadline_ns, replied_ns   hold: the caller's deadline; when the
//	                     held reply was sent
//
// Forwarded calls no mode touched are not recorded. Calls are forwarded one
// at a time, and an arm is consumed under the same lock, so a read issued
// after a held write's caller gave up waits until that write has landed.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"github.com/seaweedfs/seaweed-block/core/frontend/chunkstore/filerpb"
)

type arm struct {
	mode    string          // hold or strip_condition
	methods map[string]bool // the mutations it applies to
	dir     string          // "" matches any directory
	name    string          // "" matches any entry name
	peer    string          // "" matches any caller label
	left    int             // calls left; strip_condition with 0: every one
	forever bool
}

func (a *arm) matches(mode string, c call) bool {
	return a.mode == mode && a.methods[c.method] &&
		(a.dir == "" || a.dir == c.dir) && (a.name == "" || a.name == c.name) && (a.peer == "" || a.peer == c.peer)
}

// call names one mutation: its RPC, its target and the caller label.
type call struct{ method, dir, name, peer string }

type proxy struct {
	filerpb.UnimplementedSeaweedFilerServer
	up      filerpb.SeaweedFilerClient
	order   sync.Mutex // one forwarded call at a time; arms are consumed under it
	mu      sync.Mutex
	arms    []*arm
	touched map[string]int
	rec     io.Writer
	recMu   sync.Mutex
	start   time.Time
}

func newProxy(up filerpb.SeaweedFilerClient, rec io.Writer) *proxy {
	return &proxy{up: up, touched: map[string]int{}, rec: rec, start: time.Now()}
}

// take answers whether call c is touched by mode, consuming one arm count;
// with peek it only answers whether an arm matches.
func (p *proxy) take(mode string, c call, peek bool) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i, a := range p.arms {
		if !a.matches(mode, c) {
			continue
		}
		if peek {
			return true
		}
		if !a.forever {
			a.left--
			if a.left <= 0 {
				p.arms = append(p.arms[:i], p.arms[i+1:]...)
			}
		}
		p.touched[mode]++
		return true
	}
	return false
}

func (p *proxy) record(m map[string]any) {
	if p.rec == nil {
		return
	}
	m["mono_ns"] = time.Since(p.start).Nanoseconds()
	m["wall_ns"] = time.Now().UnixNano()
	b, _ := json.Marshal(m)
	p.recMu.Lock()
	defer p.recMu.Unlock()
	_, _ = p.rec.Write(append(b, '\n'))
}

// callerKey carries the caller label of the front a call came in on.
type callerKey struct{}

func callerOf(ctx context.Context) string {
	s, _ := ctx.Value(callerKey{}).(string)
	return s
}

// labelCalls is the unary interceptor of a --caller front.
func labelCalls(label string) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, h grpc.UnaryHandler) (any, error) {
		return h(context.WithValue(ctx, callerKey{}, label), req)
	}
}

// outcome is what the filer answered a forwarded mutation: its gRPC error
// and the refusal its reply body reports with a nil gRPC error.
func outcome(grpcErr error, replyErr string) map[string]any {
	g := ""
	if grpcErr != nil {
		g = grpcErr.Error()
	}
	return map[string]any{"applied_grpc_error": g, "applied_reply_error": replyErr, "landed": g == "" && replyErr == ""}
}

func (c call) fields(mode string, more ...map[string]any) map[string]any {
	m := map[string]any{"mode": mode, "method": c.method, "directory": c.dir, "name": c.name, "peer": c.peer}
	for _, o := range more {
		for k, v := range o {
			m[k] = v
		}
	}
	return m
}

// mutate forwards one mutation under the order lock. strip, when set, is
// run under the lock first and answers whether it cleared the request's
// condition. Held, the mutation is applied under a context the caller
// cannot cancel and answered only after the caller's context ends.
func mutate[R any](p *proxy, ctx context.Context, c call, replyErr func(R) string, strip func() bool, fwd func(context.Context) (R, error)) (R, error) {
	p.order.Lock()
	stripped := strip != nil && strip()
	dl, hasDL := ctx.Deadline()
	held, noDeadline := false, false
	if hasDL {
		held = p.take("hold", c, false)
	} else {
		noDeadline = p.take("hold", c, true)
	}
	applyCtx, cancel := ctx, context.CancelFunc(func() {})
	if held {
		applyCtx, cancel = context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	}
	resp, err := fwd(applyCtx)
	cancel()
	p.order.Unlock()
	re := ""
	if err == nil {
		re = replyErr(resp)
	}
	out := outcome(err, re)
	if stripped {
		p.record(c.fields("strip_condition", out))
	}
	if noDeadline {
		p.record(c.fields("hold", out, map[string]any{"held": false, "reason": "no_deadline"}))
	}
	if !held {
		return resp, err
	}
	<-ctx.Done()
	p.record(c.fields("hold", out, map[string]any{"held": true,
		"caller_deadline_ns": dl.UnixNano(), "replied_ns": time.Now().UnixNano()}))
	var zero R
	return zero, status.FromContextError(ctx.Err()).Err()
}

func forward[R any](p *proxy, ctx context.Context, call func(context.Context) (R, error)) (R, error) {
	p.order.Lock()
	defer p.order.Unlock()
	return call(ctx)
}

func createReplyError(r *filerpb.CreateEntryResponse) string {
	switch {
	case r.GetErrorCode() != filerpb.FilerError_OK:
		return fmt.Sprintf("%s (%s)", r.GetError(), r.GetErrorCode())
	default:
		return r.GetError()
	}
}

func (p *proxy) CreateEntry(ctx context.Context, r *filerpb.CreateEntryRequest) (*filerpb.CreateEntryResponse, error) {
	c := call{"CreateEntry", r.GetDirectory(), r.GetEntry().GetName(), callerOf(ctx)}
	return mutate(p, ctx, c, createReplyError, nil, func(x context.Context) (*filerpb.CreateEntryResponse, error) {
		return p.up.CreateEntry(x, r)
	})
}

func (p *proxy) UpdateEntry(ctx context.Context, r *filerpb.UpdateEntryRequest) (*filerpb.UpdateEntryResponse, error) {
	c := call{"UpdateEntry", r.GetDirectory(), r.GetEntry().GetName(), callerOf(ctx)}
	strip := func() bool {
		if r.GetCondition() == nil || !p.take("strip_condition", c, false) {
			return false
		}
		r.Condition = nil
		return true
	}
	// The subset's UpdateEntryResponse has no error field: an update is
	// refused with a gRPC error.
	noBody := func(*filerpb.UpdateEntryResponse) string { return "" }
	return mutate(p, ctx, c, noBody, strip, func(x context.Context) (*filerpb.UpdateEntryResponse, error) {
		return p.up.UpdateEntry(x, r)
	})
}

func (p *proxy) DeleteEntry(ctx context.Context, r *filerpb.DeleteEntryRequest) (*filerpb.DeleteEntryResponse, error) {
	c := call{"DeleteEntry", r.GetDirectory(), r.GetName(), callerOf(ctx)}
	return mutate(p, ctx, c, (*filerpb.DeleteEntryResponse).GetError, nil, func(x context.Context) (*filerpb.DeleteEntryResponse, error) {
		return p.up.DeleteEntry(x, r)
	})
}

func (p *proxy) LookupDirectoryEntry(ctx context.Context, r *filerpb.LookupDirectoryEntryRequest) (*filerpb.LookupDirectoryEntryResponse, error) {
	return forward(p, ctx, func(c context.Context) (*filerpb.LookupDirectoryEntryResponse, error) {
		return p.up.LookupDirectoryEntry(c, r)
	})
}

func (p *proxy) AssignVolume(ctx context.Context, r *filerpb.AssignVolumeRequest) (*filerpb.AssignVolumeResponse, error) {
	return forward(p, ctx, func(c context.Context) (*filerpb.AssignVolumeResponse, error) { return p.up.AssignVolume(c, r) })
}

func (p *proxy) LookupVolume(ctx context.Context, r *filerpb.LookupVolumeRequest) (*filerpb.LookupVolumeResponse, error) {
	return forward(p, ctx, func(c context.Context) (*filerpb.LookupVolumeResponse, error) { return p.up.LookupVolume(c, r) })
}

func (p *proxy) GetFilerConfiguration(ctx context.Context, r *filerpb.GetFilerConfigurationRequest) (*filerpb.GetFilerConfigurationResponse, error) {
	return forward(p, ctx, func(c context.Context) (*filerpb.GetFilerConfigurationResponse, error) {
		return p.up.GetFilerConfiguration(c, r)
	})
}

func (p *proxy) ListEntries(r *filerpb.ListEntriesRequest, ss grpc.ServerStreamingServer[filerpb.ListEntriesResponse]) error {
	p.order.Lock()
	defer p.order.Unlock()
	stream, err := p.up.ListEntries(ss.Context(), r)
	if err != nil {
		return err
	}
	for {
		resp, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := ss.Send(resp); err != nil {
			return err
		}
	}
}

// control is the HTTP control surface.
func (p *proxy) control() http.Handler {
	mux := http.NewServeMux()
	reply := func(w http.ResponseWriter, code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("/arm", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			reply(w, 405, map[string]string{"error": "POST only"})
			return
		}
		q := r.URL.Query()
		a := &arm{mode: q.Get("mode")}
		n, err := strconv.Atoi(q.Get("n"))
		if err != nil || n < 0 {
			reply(w, 400, map[string]string{"error": "n must be an integer >= 0"})
			return
		}
		switch a.mode {
		case "hold":
			if n == 0 {
				reply(w, 400, map[string]string{"error": "hold needs n >= 1"})
				return
			}
			a.methods = map[string]bool{}
			for _, m := range strings.Split(q.Get("methods"), ",") {
				switch m {
				case "CreateEntry", "UpdateEntry", "DeleteEntry":
					a.methods[m] = true
				case "":
				default:
					reply(w, 400, map[string]string{"error": "hold applies to CreateEntry, UpdateEntry, DeleteEntry only: " + m})
					return
				}
			}
			if len(a.methods) == 0 {
				a.methods = map[string]bool{"CreateEntry": true, "UpdateEntry": true, "DeleteEntry": true}
			}
		case "strip_condition":
			a.methods = map[string]bool{"UpdateEntry": true}
		default:
			reply(w, 400, map[string]string{"error": "mode must be hold or strip_condition"})
			return
		}
		a.dir, a.name, a.peer = q.Get("dir"), q.Get("name"), q.Get("peer")
		a.left, a.forever = n, n == 0
		p.mu.Lock()
		p.arms = append(p.arms, a)
		p.mu.Unlock()
		reply(w, 200, map[string]any{"outcome": "ok", "mode": a.mode, "n": n, "dir": a.dir, "name": a.name, "peer": a.peer})
	})
	mux.HandleFunc("/disarm", func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		p.arms = nil
		p.mu.Unlock()
		reply(w, 200, map[string]any{"outcome": "ok"})
	})
	mux.HandleFunc("/state", func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		defer p.mu.Unlock()
		arms := []map[string]any{}
		for _, a := range p.arms {
			arms = append(arms, map[string]any{"mode": a.mode, "left": a.left, "forever": a.forever, "dir": a.dir, "name": a.name, "peer": a.peer})
		}
		touched := map[string]int{}
		for k, v := range p.touched {
			touched[k] = v
		}
		reply(w, 200, map[string]any{"arms": arms, "touched": touched})
	})
	return mux
}

func serve(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	listen := fs.String("listen", "127.0.0.1:0", "gRPC listen address")
	upstream := fs.String("upstream", "", "the real filer's gRPC address")
	ctl := fs.String("control", "127.0.0.1:0", "control HTTP address (loopback)")
	recPath := fs.String("record", "", "record file (JSON lines, appended)")
	callers := map[string]string{}
	fs.Func("caller", "LABEL=ADDR: one more gRPC front whose calls carry LABEL (repeatable)", func(v string) error {
		label, addr, ok := strings.Cut(v, "=")
		if !ok || label == "" || addr == "" {
			return fmt.Errorf("want LABEL=ADDR: %q", v)
		}
		if _, dup := callers[label]; dup {
			return fmt.Errorf("caller label %q given twice", label)
		}
		callers[label] = addr
		return nil
	})
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *upstream == "" || *recPath == "" {
		return fmt.Errorf("--upstream and --record are required")
	}
	if h, _, err := net.SplitHostPort(*ctl); err != nil || (h != "127.0.0.1" && h != "localhost" && h != "::1") {
		return fmt.Errorf("--control must be a loopback address: %q", *ctl)
	}
	rec, err := os.OpenFile(*recPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer rec.Close()
	conn, err := grpc.NewClient(*upstream, grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(64<<20), grpc.MaxCallSendMsgSize(64<<20)))
	if err != nil {
		return err
	}
	defer conn.Close()
	p := newProxy(filerpb.NewSeaweedFilerClient(conn), rec)
	lis, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	cl, err := net.Listen("tcp", *ctl)
	if err != nil {
		return err
	}
	srvOpts := []grpc.ServerOption{grpc.MaxRecvMsgSize(64 << 20), grpc.MaxSendMsgSize(64 << 20)}
	fronts := map[string]string{}
	errc := make(chan error, 1+len(callers))
	for label, addr := range callers {
		l, err := net.Listen("tcp", addr)
		if err != nil {
			return err
		}
		s := grpc.NewServer(append(srvOpts, grpc.UnaryInterceptor(labelCalls(label)))...)
		filerpb.RegisterSeaweedFilerServer(s, p)
		fronts[label] = l.Addr().String()
		go func() { errc <- s.Serve(l) }()
	}
	srv := grpc.NewServer(srvOpts...)
	filerpb.RegisterSeaweedFilerServer(srv, p)
	go func() { _ = http.Serve(cl, p.control()) }()
	hello, _ := json.Marshal(map[string]any{"listen": lis.Addr().String(), "callers": fronts, "control": cl.Addr().String(), "upstream": *upstream})
	fmt.Println(string(hello))
	go func() { errc <- srv.Serve(lis) }()
	return <-errc
}

// fakeFiler is selftest's upstream: entries by directory and name. Like the
// real filer it reports some refusals in the reply body with a nil gRPC
// error (an exclusive create of an existing entry, a delete of a missing
// one) and refuses an update whose IF_CHUNKS_EQUAL condition is present
// with gRPC FailedPrecondition. A mutation waits delay before it applies and
// is dropped if its context ended meanwhile, so only a context the caller
// cannot cancel lands a write slower than the caller's deadline.
type fakeFiler struct {
	filerpb.UnimplementedSeaweedFilerServer
	mu      sync.Mutex
	entries map[string]*filerpb.Entry
	conds   int
	delay   time.Duration
}

func (f *fakeFiler) setDelay(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.delay = d
}

func (f *fakeFiler) condCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.conds
}

// wait sleeps the mutation delay; it answers the context's error if the
// context ended meanwhile.
func (f *fakeFiler) wait(ctx context.Context) error {
	f.mu.Lock()
	d := f.delay
	f.mu.Unlock()
	if d > 0 {
		select {
		case <-time.After(d):
		case <-ctx.Done():
		}
	}
	if ctx.Err() != nil {
		return status.FromContextError(ctx.Err()).Err()
	}
	return nil
}

func (f *fakeFiler) CreateEntry(ctx context.Context, r *filerpb.CreateEntryRequest) (*filerpb.CreateEntryResponse, error) {
	if err := f.wait(ctx); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	k := r.GetDirectory() + "/" + r.GetEntry().GetName()
	if _, ok := f.entries[k]; ok && r.GetOExcl() {
		return &filerpb.CreateEntryResponse{Error: "entry already exists", ErrorCode: filerpb.FilerError_ENTRY_ALREADY_EXISTS}, nil
	}
	f.entries[k] = r.GetEntry()
	return &filerpb.CreateEntryResponse{}, nil
}

func (f *fakeFiler) UpdateEntry(ctx context.Context, r *filerpb.UpdateEntryRequest) (*filerpb.UpdateEntryResponse, error) {
	if err := f.wait(ctx); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.GetCondition() != nil {
		f.conds++
		return nil, status.Error(codes.FailedPrecondition, "condition not met")
	}
	f.entries[r.GetDirectory()+"/"+r.GetEntry().GetName()] = r.GetEntry()
	return &filerpb.UpdateEntryResponse{}, nil
}

func (f *fakeFiler) DeleteEntry(ctx context.Context, r *filerpb.DeleteEntryRequest) (*filerpb.DeleteEntryResponse, error) {
	if err := f.wait(ctx); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	k := r.GetDirectory() + "/" + r.GetName()
	if _, ok := f.entries[k]; !ok {
		return &filerpb.DeleteEntryResponse{Error: "not found"}, nil
	}
	delete(f.entries, k)
	return &filerpb.DeleteEntryResponse{}, nil
}

func (f *fakeFiler) LookupDirectoryEntry(_ context.Context, r *filerpb.LookupDirectoryEntryRequest) (*filerpb.LookupDirectoryEntryResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	e, ok := f.entries[r.GetDirectory()+"/"+r.GetName()]
	if !ok {
		return nil, status.Error(codes.NotFound, "no entry")
	}
	return &filerpb.LookupDirectoryEntryResponse{Entry: e}, nil
}

// selftestRig is the proxy under test between a client and the fake filer,
// armed through its control endpoint, with its record kept in memory.
type selftestRig struct {
	ff      *fakeFiler
	c       filerpb.SeaweedFilerClient
	ctlURL  string
	cb      filerpb.SeaweedFilerClient // through the front labeled "b"
	recMu   sync.Mutex
	rec     strings.Builder
	seen    int
	cleanup []func()
}

func (s *selftestRig) close() {
	for i := len(s.cleanup) - 1; i >= 0; i-- {
		s.cleanup[i]()
	}
}

// post sends one control request and fails unless it answers 200.
func (s *selftestRig) post(pathQuery string) error {
	resp, err := http.Post(s.ctlURL+pathQuery, "application/json", nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		return fmt.Errorf("control %s: %d %s", pathQuery, resp.StatusCode, b)
	}
	return nil
}

func (s *selftestRig) state() (map[string]any, error) {
	resp, err := http.Get(s.ctlURL + "/state")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var m map[string]any
	return m, json.NewDecoder(resp.Body).Decode(&m)
}

// newRecords answers the record lines written since the last call.
func (s *selftestRig) newRecords() ([]map[string]any, error) {
	s.recMu.Lock()
	all := s.rec.String()
	s.recMu.Unlock()
	var out []map[string]any
	lines := strings.Split(strings.TrimSpace(all), "\n")
	if strings.TrimSpace(all) == "" {
		lines = nil
	}
	for _, l := range lines[min(s.seen, len(lines)):] {
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			return nil, fmt.Errorf("record line %q: %v", l, err)
		}
		out = append(out, m)
	}
	s.seen = len(lines)
	return out, nil
}

// wantRecord checks that exactly one line was recorded since the last call
// and that it carries every field of want. A held call's line is written
// when the proxy sees the caller's context end, which can be just after the
// caller sees its deadline: it waits up to 2 s for the line.
func (s *selftestRig) wantRecord(want map[string]any) error {
	var recs []map[string]any
	for end := time.Now().Add(2 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		more, err := s.newRecords()
		if err != nil {
			return err
		}
		recs = append(recs, more...)
		if len(recs) > 0 || time.Now().After(end) {
			break
		}
	}
	time.Sleep(20 * time.Millisecond)
	more, err := s.newRecords()
	if err != nil {
		return err
	}
	recs = append(recs, more...)
	if len(recs) != 1 {
		return fmt.Errorf("record: %d new lines %v, want one carrying %v", len(recs), recs, want)
	}
	keys := make([]string, 0, len(want))
	for k := range want {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := want[k]
		got, ok := recs[0][k]
		if !ok || fmt.Sprint(got) != fmt.Sprint(v) {
			return fmt.Errorf("record %v: %s = %v (present %v), want %v", recs[0], k, got, ok, v)
		}
	}
	return nil
}

func (s *selftestRig) wantNoRecord() error {
	recs, err := s.newRecords()
	if err != nil {
		return err
	}
	if len(recs) != 0 {
		return fmt.Errorf("record: %v, want no new line", recs)
	}
	return nil
}

func startSelftestRig() (*selftestRig, error) {
	s := &selftestRig{ff: &fakeFiler{entries: map[string]*filerpb.Entry{}}}
	ul, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	us := grpc.NewServer()
	filerpb.RegisterSeaweedFilerServer(us, s.ff)
	go func() { _ = us.Serve(ul) }()
	s.cleanup = append(s.cleanup, us.Stop)
	conn, err := grpc.NewClient(ul.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		s.close()
		return nil, err
	}
	s.cleanup = append(s.cleanup, func() { _ = conn.Close() })
	p := newProxy(filerpb.NewSeaweedFilerClient(conn), writerFunc(func(b []byte) (int, error) {
		s.recMu.Lock()
		defer s.recMu.Unlock()
		return s.rec.Write(b)
	}))
	pl, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		s.close()
		return nil, err
	}
	ps := grpc.NewServer()
	filerpb.RegisterSeaweedFilerServer(ps, p)
	go func() { _ = ps.Serve(pl) }()
	s.cleanup = append(s.cleanup, ps.Stop)
	cl, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		s.close()
		return nil, err
	}
	hs := &http.Server{Handler: p.control()}
	go func() { _ = hs.Serve(cl) }()
	s.cleanup = append(s.cleanup, func() { _ = hs.Close() })
	s.ctlURL = "http://" + cl.Addr().String()
	pc, err := grpc.NewClient(pl.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		s.close()
		return nil, err
	}
	s.cleanup = append(s.cleanup, func() { _ = pc.Close() })
	s.c = filerpb.NewSeaweedFilerClient(pc)
	bl, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		s.close()
		return nil, err
	}
	bs := grpc.NewServer(grpc.UnaryInterceptor(labelCalls("b")))
	filerpb.RegisterSeaweedFilerServer(bs, p)
	go func() { _ = bs.Serve(bl) }()
	s.cleanup = append(s.cleanup, bs.Stop)
	bc, err := grpc.NewClient(bl.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		s.close()
		return nil, err
	}
	s.cleanup = append(s.cleanup, func() { _ = bc.Close() })
	s.cb = filerpb.NewSeaweedFilerClient(bc)
	return s, nil
}

// selftest drives both modes against an in-process fake filer and checks
// the effects and the record; it exits 0 only when every case holds. Each
// case starts disarmed and reports its own failure.
func selftest() error {
	s, err := startSelftestRig()
	if err != nil {
		return err
	}
	defer s.close()
	c, ff, bg := s.c, s.ff, context.Background()
	ent := func(name, v string) *filerpb.Entry {
		return &filerpb.Entry{Name: name, Extended: map[string][]byte{"k": []byte(v)}}
	}
	deadline := func() (context.Context, context.CancelFunc) { return context.WithTimeout(bg, 200*time.Millisecond) }
	lookup := func(name string) (string, error) {
		r, err := c.LookupDirectoryEntry(bg, &filerpb.LookupDirectoryEntryRequest{Directory: "/d", Name: name})
		return string(r.GetEntry().GetExtended()["k"]), err
	}
	cases := []struct {
		name string
		run  func() error
	}{
		{"unarmed", func() error {
			if _, err := c.CreateEntry(bg, &filerpb.CreateEntryRequest{Directory: "/d", Entry: ent("a", "1")}); err != nil {
				return fmt.Errorf("unarmed create: %v", err)
			}
			return s.wantNoRecord()
		}},
		{"hold_lands_after_deadline", func() error {
			// The filer applies 400 ms after the call, past the caller's
			// 200 ms deadline: only an apply context the caller cannot
			// cancel lands it.
			ff.setDelay(400 * time.Millisecond)
			defer ff.setDelay(0)
			if err := s.post("/arm?mode=hold&methods=CreateEntry&n=1"); err != nil {
				return err
			}
			ctx, cancel := deadline()
			_, err := c.CreateEntry(ctx, &filerpb.CreateEntryRequest{Directory: "/d", Entry: ent("b", "1")})
			cancel()
			if status.Code(err) != codes.DeadlineExceeded {
				return fmt.Errorf("held create: caller saw %v, want DeadlineExceeded", err)
			}
			if v, err := lookup("b"); err != nil || v != "1" {
				return fmt.Errorf("held create: the read after the caller's deadline: %q %v, want the entry (applied)", v, err)
			}
			if err := s.wantRecord(map[string]any{"mode": "hold", "method": "CreateEntry", "directory": "/d", "name": "b",
				"held": true, "applied_grpc_error": "", "applied_reply_error": "", "landed": true}); err != nil {
				return err
			}
			// The hold was consumed: the next create is plain.
			if _, err := c.CreateEntry(bg, &filerpb.CreateEntryRequest{Directory: "/d", Entry: ent("c", "1")}); err != nil {
				return fmt.Errorf("create after the hold was consumed: %v", err)
			}
			return s.wantNoRecord()
		}},
		{"hold_matches_path", func() error {
			if err := s.post("/arm?mode=hold&methods=CreateEntry&n=1&dir=/d&name=x"); err != nil {
				return err
			}
			ctx, cancel := deadline()
			_, err := c.CreateEntry(ctx, &filerpb.CreateEntryRequest{Directory: "/d", Entry: ent("y", "1")})
			cancel()
			if err != nil {
				return fmt.Errorf("create on /d/y, armed for /d/x: %v, want passed through unheld", err)
			}
			if err := s.wantNoRecord(); err != nil {
				return err
			}
			ctx, cancel = deadline()
			_, err = c.CreateEntry(ctx, &filerpb.CreateEntryRequest{Directory: "/d", Entry: ent("x", "1")})
			cancel()
			if status.Code(err) != codes.DeadlineExceeded {
				return fmt.Errorf("create on /d/x, armed for it: %v, want held (DeadlineExceeded)", err)
			}
			return s.wantRecord(map[string]any{"mode": "hold", "directory": "/d", "name": "x", "landed": true})
		}},
		{"hold_matches_peer", func() error {
			if err := s.post("/arm?mode=hold&methods=CreateEntry&n=1&peer=b"); err != nil {
				return err
			}
			ctx, cancel := deadline()
			_, err := c.CreateEntry(ctx, &filerpb.CreateEntryRequest{Directory: "/d", Entry: ent("p", "1")})
			cancel()
			if err != nil {
				return fmt.Errorf("create on the shared front, armed for caller b: %v, want passed through unheld", err)
			}
			if err := s.wantNoRecord(); err != nil {
				return err
			}
			ctx, cancel = deadline()
			_, err = s.cb.CreateEntry(ctx, &filerpb.CreateEntryRequest{Directory: "/d", Entry: ent("p", "2")})
			cancel()
			if status.Code(err) != codes.DeadlineExceeded {
				return fmt.Errorf("create on caller b's front, armed for it: %v, want held (DeadlineExceeded)", err)
			}
			return s.wantRecord(map[string]any{"mode": "hold", "name": "p", "peer": "b", "held": true, "landed": true})
		}},
		{"hold_refused_in_body", func() error {
			// An exclusive create of an existing entry and a delete of a
			// missing one: the filer refuses in the reply body with a nil
			// gRPC error; the held write did not land.
			if err := s.post("/arm?mode=hold&methods=CreateEntry&n=1&dir=/d&name=a"); err != nil {
				return err
			}
			ctx, cancel := deadline()
			_, err := c.CreateEntry(ctx, &filerpb.CreateEntryRequest{Directory: "/d", Entry: ent("a", "9"), OExcl: true})
			cancel()
			if status.Code(err) != codes.DeadlineExceeded {
				return fmt.Errorf("held exclusive create: caller saw %v, want DeadlineExceeded", err)
			}
			if err := s.wantRecord(map[string]any{"mode": "hold", "method": "CreateEntry", "name": "a",
				"applied_grpc_error": "", "applied_reply_error": "entry already exists (ENTRY_ALREADY_EXISTS)", "landed": false}); err != nil {
				return err
			}
			if err := s.post("/arm?mode=hold&methods=DeleteEntry&n=1&dir=/d&name=gone"); err != nil {
				return err
			}
			ctx, cancel = deadline()
			_, err = c.DeleteEntry(ctx, &filerpb.DeleteEntryRequest{Directory: "/d", Name: "gone"})
			cancel()
			if status.Code(err) != codes.DeadlineExceeded {
				return fmt.Errorf("held delete: caller saw %v, want DeadlineExceeded", err)
			}
			return s.wantRecord(map[string]any{"mode": "hold", "method": "DeleteEntry", "name": "gone",
				"applied_grpc_error": "", "applied_reply_error": "not found", "landed": false})
		}},
		{"hold_needs_a_deadline", func() error {
			// A caller with no deadline would wait forever: the call is
			// forwarded unheld, recorded, and the arm is kept.
			if err := s.post("/arm?mode=hold&methods=CreateEntry&n=1&dir=/d&name=nd"); err != nil {
				return err
			}
			ctx, cancel := context.WithCancel(bg) // no deadline; the guard only bounds a broken proxy
			guard := time.AfterFunc(3*time.Second, cancel)
			_, err := c.CreateEntry(ctx, &filerpb.CreateEntryRequest{Directory: "/d", Entry: ent("nd", "1")})
			guard.Stop()
			cancel()
			if err != nil {
				return fmt.Errorf("create with no deadline, armed: %v, want forwarded unheld", err)
			}
			if err := s.wantRecord(map[string]any{"mode": "hold", "method": "CreateEntry", "name": "nd", "held": false,
				"reason": "no_deadline", "applied_grpc_error": "", "applied_reply_error": "", "landed": true}); err != nil {
				return err
			}
			st, err := s.state()
			if err != nil {
				return err
			}
			if arms, _ := st["arms"].([]any); len(arms) != 1 {
				return fmt.Errorf("state %v: want the hold arm kept", st)
			}
			return nil
		}},
		{"condition_reaches_filer", func() error {
			cond := &filerpb.WriteCondition{}
			if _, err := c.UpdateEntry(bg, &filerpb.UpdateEntryRequest{Directory: "/d", Entry: ent("a", "2"), Condition: cond}); status.Code(err) != codes.FailedPrecondition {
				return fmt.Errorf("conditional update, unarmed: %v, want the filer's refusal", err)
			}
			if n := ff.condCount(); n != 1 {
				return fmt.Errorf("the filer saw %d conditions, want 1", n)
			}
			return s.wantNoRecord()
		}},
		{"strip_condition", func() error {
			if err := s.post("/arm?mode=strip_condition&n=1&dir=/d&name=a"); err != nil {
				return err
			}
			cond := &filerpb.WriteCondition{}
			if _, err := c.UpdateEntry(bg, &filerpb.UpdateEntryRequest{Directory: "/d", Entry: ent("a", "3"), Condition: cond}); err != nil {
				return fmt.Errorf("conditional update with its condition stripped: %v, want applied", err)
			}
			if v, err := lookup("a"); err != nil || v != "3" {
				return fmt.Errorf("after the stripped update: %q %v, want k=3", v, err)
			}
			if n := ff.condCount(); n != 1 {
				return fmt.Errorf("the filer saw %d conditions, want 1 (the stripped update carried none)", n)
			}
			return s.wantRecord(map[string]any{"mode": "strip_condition", "method": "UpdateEntry", "directory": "/d", "name": "a",
				"applied_grpc_error": "", "applied_reply_error": "", "landed": true})
		}},
	}
	var failed []string
	for _, tc := range cases {
		err := s.post("/disarm")
		if err == nil {
			_, _ = s.newRecords()
			err = tc.run()
		}
		if err != nil {
			failed = append(failed, tc.name)
			fmt.Fprintf(os.Stderr, "selftest %s: FAIL: %v\n", tc.name, err)
			continue
		}
		fmt.Fprintf(os.Stderr, "selftest %s: ok\n", tc.name)
	}
	if len(failed) > 0 {
		return fmt.Errorf("selftest failed: %s", strings.Join(failed, ", "))
	}
	fmt.Println(`{"selftest":"ok"}`)
	return nil
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(b []byte) (int, error) { return f(b) }

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: filerproxy serve|selftest")
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "serve":
		err = serve(os.Args[2:])
	case "selftest":
		err = selftest()
	default:
		fmt.Fprintln(os.Stderr, "usage: filerproxy serve|selftest")
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "filerproxy:", err)
		os.Exit(1)
	}
}
