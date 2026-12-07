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
//	filerproxy serve --listen ADDR --upstream FILER_GRPC --control ADDR --record FILE
//	filerproxy selftest
//
// Control (HTTP on --control, loopback only), one JSON object per answer:
//
//	POST /arm?mode=hold&methods=CreateEntry,UpdateEntry,DeleteEntry&n=N
//	    the next N matching mutations are applied under the proxy's own
//	    context (30 s bound) and their reply is held until the caller's
//	    context ends: the caller sees its deadline for a write that landed.
//	POST /arm?mode=strip_condition&n=N
//	    the next N UpdateEntry calls are forwarded with field 6 (condition,
//	    the IF_CHUNKS_EQUAL write condition) cleared, as a filer without the
//	    feature would ignore it; n=0 means every one until disarmed.
//	POST /disarm      clears every arm.
//	GET  /state       the arms left and the count of calls each mode touched.
//
// Record (--record, JSON lines, appended): one line per call a mode touched:
// {"mono_ns", "wall_ns", "mode", "method", "directory", "name", "applied_error",
// "caller_deadline_ns", "replied_ns"}. Forwarded calls no mode touched are not
// recorded. Calls are forwarded one at a time (a read issued after a held
// write's caller gave up waits until that write has landed).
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
	methods map[string]bool // hold: the mutations it applies to
	left    int             // calls left; strip_condition with 0: every one
	forever bool
}

type proxy struct {
	filerpb.UnimplementedSeaweedFilerServer
	up      filerpb.SeaweedFilerClient
	order   sync.Mutex // one forwarded call at a time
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

// take answers whether a call of method is touched by mode, consuming one.
func (p *proxy) take(mode, method string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i, a := range p.arms {
		if a.mode != mode || (a.methods != nil && !a.methods[method]) {
			continue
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

// mutate forwards one mutation; held, it is applied under a context the
// caller cannot cancel and answered only after the caller's context ends.
func mutate[R any](p *proxy, ctx context.Context, method, dir, name string, call func(context.Context) (R, error)) (R, error) {
	if !p.take("hold", method) {
		p.order.Lock()
		defer p.order.Unlock()
		return call(ctx)
	}
	dl, _ := ctx.Deadline()
	p.order.Lock()
	applyCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	_, err := call(applyCtx)
	cancel()
	p.order.Unlock()
	<-ctx.Done()
	applied := ""
	if err != nil {
		applied = err.Error()
	}
	var dlns int64
	if !dl.IsZero() {
		dlns = dl.UnixNano()
	}
	p.record(map[string]any{"mode": "hold", "method": method, "directory": dir, "name": name,
		"applied_error": applied, "caller_deadline_ns": dlns, "replied_ns": time.Now().UnixNano()})
	var zero R
	return zero, status.FromContextError(ctx.Err()).Err()
}

func forward[R any](p *proxy, ctx context.Context, call func(context.Context) (R, error)) (R, error) {
	p.order.Lock()
	defer p.order.Unlock()
	return call(ctx)
}

func (p *proxy) CreateEntry(ctx context.Context, r *filerpb.CreateEntryRequest) (*filerpb.CreateEntryResponse, error) {
	return mutate(p, ctx, "CreateEntry", r.GetDirectory(), r.GetEntry().GetName(), func(c context.Context) (*filerpb.CreateEntryResponse, error) {
		return p.up.CreateEntry(c, r)
	})
}

func (p *proxy) UpdateEntry(ctx context.Context, r *filerpb.UpdateEntryRequest) (*filerpb.UpdateEntryResponse, error) {
	if r.GetCondition() != nil && p.take("strip_condition", "UpdateEntry") {
		p.record(map[string]any{"mode": "strip_condition", "method": "UpdateEntry", "directory": r.GetDirectory(), "name": r.GetEntry().GetName()})
		r.Condition = nil
	}
	return mutate(p, ctx, "UpdateEntry", r.GetDirectory(), r.GetEntry().GetName(), func(c context.Context) (*filerpb.UpdateEntryResponse, error) {
		return p.up.UpdateEntry(c, r)
	})
}

func (p *proxy) DeleteEntry(ctx context.Context, r *filerpb.DeleteEntryRequest) (*filerpb.DeleteEntryResponse, error) {
	return mutate(p, ctx, "DeleteEntry", r.GetDirectory(), r.GetName(), func(c context.Context) (*filerpb.DeleteEntryResponse, error) {
		return p.up.DeleteEntry(c, r)
	})
}

func (p *proxy) LookupDirectoryEntry(ctx context.Context, r *filerpb.LookupDirectoryEntryRequest) (*filerpb.LookupDirectoryEntryResponse, error) {
	return forward(p, ctx, func(c context.Context) (*filerpb.LookupDirectoryEntryResponse, error) { return p.up.LookupDirectoryEntry(c, r) })
}

func (p *proxy) AssignVolume(ctx context.Context, r *filerpb.AssignVolumeRequest) (*filerpb.AssignVolumeResponse, error) {
	return forward(p, ctx, func(c context.Context) (*filerpb.AssignVolumeResponse, error) { return p.up.AssignVolume(c, r) })
}

func (p *proxy) LookupVolume(ctx context.Context, r *filerpb.LookupVolumeRequest) (*filerpb.LookupVolumeResponse, error) {
	return forward(p, ctx, func(c context.Context) (*filerpb.LookupVolumeResponse, error) { return p.up.LookupVolume(c, r) })
}

func (p *proxy) GetFilerConfiguration(ctx context.Context, r *filerpb.GetFilerConfigurationRequest) (*filerpb.GetFilerConfigurationResponse, error) {
	return forward(p, ctx, func(c context.Context) (*filerpb.GetFilerConfigurationResponse, error) { return p.up.GetFilerConfiguration(c, r) })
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
		a.left, a.forever = n, n == 0
		p.mu.Lock()
		p.arms = append(p.arms, a)
		p.mu.Unlock()
		reply(w, 200, map[string]any{"outcome": "ok", "mode": a.mode, "n": n})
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
			arms = append(arms, map[string]any{"mode": a.mode, "left": a.left, "forever": a.forever})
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
	srv := grpc.NewServer(grpc.MaxRecvMsgSize(64<<20), grpc.MaxSendMsgSize(64<<20))
	filerpb.RegisterSeaweedFilerServer(srv, p)
	go func() { _ = http.Serve(cl, p.control()) }()
	fmt.Printf("{\"listen\":%q,\"control\":%q,\"upstream\":%q}\n", lis.Addr().String(), cl.Addr().String(), *upstream)
	return srv.Serve(lis)
}

// fakeFiler is selftest's upstream: entries by directory and name, an
// update conditional on the IF_CHUNKS_EQUAL field refused when the
// condition is present and asks for chunks the entry does not have.
type fakeFiler struct {
	filerpb.UnimplementedSeaweedFilerServer
	mu      sync.Mutex
	entries map[string]*filerpb.Entry
	conds   int
}

func (f *fakeFiler) CreateEntry(_ context.Context, r *filerpb.CreateEntryRequest) (*filerpb.CreateEntryResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.entries[r.GetDirectory()+"/"+r.GetEntry().GetName()] = r.GetEntry()
	return &filerpb.CreateEntryResponse{}, nil
}

func (f *fakeFiler) UpdateEntry(_ context.Context, r *filerpb.UpdateEntryRequest) (*filerpb.UpdateEntryResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.GetCondition() != nil {
		f.conds++
		return nil, status.Error(codes.FailedPrecondition, "condition not met")
	}
	f.entries[r.GetDirectory()+"/"+r.GetEntry().GetName()] = r.GetEntry()
	return &filerpb.UpdateEntryResponse{}, nil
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

// selftest drives both modes against an in-process fake filer and checks
// the effects; it exits 0 only when every check holds.
func selftest() error {
	ff := &fakeFiler{entries: map[string]*filerpb.Entry{}}
	ul, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	us := grpc.NewServer()
	filerpb.RegisterSeaweedFilerServer(us, ff)
	go func() { _ = us.Serve(ul) }()
	defer us.Stop()
	conn, err := grpc.NewClient(ul.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return err
	}
	defer conn.Close()
	var rec strings.Builder
	var recMu sync.Mutex
	p := newProxy(filerpb.NewSeaweedFilerClient(conn), writerFunc(func(b []byte) (int, error) {
		recMu.Lock()
		defer recMu.Unlock()
		return rec.Write(b)
	}))
	pl, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	ps := grpc.NewServer()
	filerpb.RegisterSeaweedFilerServer(ps, p)
	go func() { _ = ps.Serve(pl) }()
	defer ps.Stop()
	pc, err := grpc.NewClient(pl.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return err
	}
	defer pc.Close()
	c := filerpb.NewSeaweedFilerClient(pc)
	ent := func(name, v string) *filerpb.Entry {
		return &filerpb.Entry{Name: name, Extended: map[string][]byte{"k": []byte(v)}}
	}
	bg := context.Background()
	// 1. Unarmed: forwarded, nothing recorded.
	if _, err := c.CreateEntry(bg, &filerpb.CreateEntryRequest{Directory: "/d", Entry: ent("a", "1")}); err != nil {
		return fmt.Errorf("unarmed create: %v", err)
	}
	// 2. Hold: the caller sees DeadlineExceeded, the write landed.
	p.arms = append(p.arms, &arm{mode: "hold", methods: map[string]bool{"CreateEntry": true}, left: 1})
	ctx, cancel := context.WithTimeout(bg, 200*time.Millisecond)
	_, err = c.CreateEntry(ctx, &filerpb.CreateEntryRequest{Directory: "/d", Entry: ent("b", "1")})
	cancel()
	if status.Code(err) != codes.DeadlineExceeded {
		return fmt.Errorf("held create: caller saw %v, want DeadlineExceeded", err)
	}
	if r, err := c.LookupDirectoryEntry(bg, &filerpb.LookupDirectoryEntryRequest{Directory: "/d", Name: "b"}); err != nil || string(r.GetEntry().GetExtended()["k"]) != "1" {
		return fmt.Errorf("held create: the read after the caller's deadline: %v %v, want the entry (applied)", r, err)
	}
	// 3. The hold was consumed: the next create is plain.
	if _, err := c.CreateEntry(bg, &filerpb.CreateEntryRequest{Directory: "/d", Entry: ent("c", "1")}); err != nil {
		return fmt.Errorf("create after the hold was consumed: %v", err)
	}
	// 4. A conditional update reaches the filer with its condition (refused).
	cond := &filerpb.WriteCondition{}
	if _, err := c.UpdateEntry(bg, &filerpb.UpdateEntryRequest{Directory: "/d", Entry: ent("a", "2"), Condition: cond}); status.Code(err) != codes.FailedPrecondition {
		return fmt.Errorf("conditional update, unarmed: %v, want the filer's refusal", err)
	}
	// 5. strip_condition: the same update applies unconditionally.
	p.arms = append(p.arms, &arm{mode: "strip_condition", methods: map[string]bool{"UpdateEntry": true}, left: 1})
	if _, err := c.UpdateEntry(bg, &filerpb.UpdateEntryRequest{Directory: "/d", Entry: ent("a", "3"), Condition: cond}); err != nil {
		return fmt.Errorf("conditional update with its condition stripped: %v, want applied", err)
	}
	if r, err := c.LookupDirectoryEntry(bg, &filerpb.LookupDirectoryEntryRequest{Directory: "/d", Name: "a"}); err != nil || string(r.GetEntry().GetExtended()["k"]) != "3" {
		return fmt.Errorf("after the stripped update: %v %v, want k=3", r, err)
	}
	if ff.conds != 1 {
		return fmt.Errorf("the filer saw %d conditions, want 1 (the stripped update carried none)", ff.conds)
	}
	recMu.Lock()
	lines := strings.Split(strings.TrimSpace(rec.String()), "\n")
	recMu.Unlock()
	if len(lines) != 2 || !strings.Contains(lines[0], `"mode":"hold"`) || !strings.Contains(lines[1], `"mode":"strip_condition"`) {
		return fmt.Errorf("record: %q, want one hold line then one strip_condition line", lines)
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
