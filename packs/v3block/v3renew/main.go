//go:build ignore

// v3renew is the L-3 renewal load: many synthetic workspace holders renewing
// their leases against one blockmaster. It is built inside the product
// checkout under test (its go.mod and module cache), as v3ctl is, so the
// runner module never imports the product:
//
//	cp v3renew/main.go <product>/.runner-v3renew/main.go
//	(cd <product> && go build -o <bin>/v3renew ./.runner-v3renew)
//
//	v3renew --master ADDR --volumes FILE --out RECORDS.jsonl [--heartbeat 2s]
//
// FILE has one synthetic volume per line: "<volume> <server_id> <data_addr>
// <ctrl_addr>", each placed in the run's cluster spec on its own server id
// with replica r1, the server registered with this host's address. Per volume,
// like one holder process: a heartbeat as that server with that one slot
// every --heartbeat (the holder's default cadence), the assignment stream for
// the volume, and, from the first assigned epoch, the product's own workspace
// lease guard (volume.NewWorkspaceLeaseGuard, its Run): its renewal schedule,
// its 2 s renewal timeout and its expiry fence are the product's, never this
// file's. The renewer only wraps the gRPC client to record each call.
//
// Records (one JSON object per line, flushed per line, wall clock of this
// host): start (the volume count), stop (when it was told to stop: every
// fence after it is the renewer's own), assigned, renew (each renewal call), ack, fence (the guard fenced:
// its cause), heartbeat_error (the first and then every 100th per volume),
// setup_error. It runs until SIGTERM/SIGINT or --duration, then cancels every
// guard (a cancelled guard fences with "shutdown requested", recorded as
// declared). Exit 0 after a clean stop; 2 usage; 1 setup failure.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/seaweedfs/seaweed-block/core/frontend"
	"github.com/seaweedfs/seaweed-block/core/host/volume"
	"github.com/seaweedfs/seaweed-block/core/rpc/control"
	"github.com/seaweedfs/seaweed-block/core/rpc/link"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// synthetic is one line of the volumes file.
type synthetic struct {
	Volume, Server, Data, Ctrl string
}

// record is one output line. Times are this host's wall clock in ns.
type record struct {
	Op           string `json:"op"`
	Volume       string `json:"volume"`
	Server       string `json:"server,omitempty"`
	Replica      string `json:"replica,omitempty"`
	Epoch        uint64 `json:"epoch,omitempty"`
	StartNs      int64  `json:"start_ns,omitempty"`
	EndNs        int64  `json:"end_ns,omitempty"`
	Code         string `json:"code"`                   // "ok", a typed refusal code, or "" (untyped)
	GrpcCode     string `json:"grpc_code,omitempty"`    // the call's status code
	RefusalKind  string `json:"refusal_kind,omitempty"` // the WorkspaceLeaseRefusal detail's kind, when present
	RetryAfterNs int64  `json:"retry_after_ns,omitempty"`
	ValidForNs   int64  `json:"valid_for_ns,omitempty"`
	Error        string `json:"error,omitempty"`
	Cause        string `json:"cause,omitempty"`
	Declared     bool   `json:"declared,omitempty"` // a fence the renewer caused (its own stop)
	Count        int    `json:"count,omitempty"`    // start: the synthetic volumes of this run
}

// refusalCodes maps a renewal refusal's typed kind to the code the outcomes
// table holds for verb renew. OTHER (or no detail at all) is not here: an
// untyped refusal, recorded with code "".
var refusalCodes = map[control.WorkspaceLeaseRefusal_Kind]string{
	control.WorkspaceLeaseRefusal_BARRIER:  "lease_barrier",
	control.WorkspaceLeaseRefusal_MOVED:    "lease_moved",
	control.WorkspaceLeaseRefusal_DELETED:  "lease_deleted",
	control.WorkspaceLeaseRefusal_IDENTITY: "lease_identity",
	control.WorkspaceLeaseRefusal_FINAL:    "lease_final",
}

// classify is the record of one renewal answer.
func classify(fact *control.WorkspaceLeaseFact, err error) (code, grpcCode, kind string, retryAfter, validFor int64, text string) {
	if err == nil {
		return "ok", "OK", "", 0, fact.GetValidForNs(), ""
	}
	st, _ := status.FromError(err)
	grpcCode, text = st.Code().String(), st.Message()
	for _, d := range st.Details() {
		if r, ok := d.(*control.WorkspaceLeaseRefusal); ok {
			kind, retryAfter = r.GetKind().String(), r.GetRetryAfterNs()
			code = refusalCodes[r.GetKind()]
		}
	}
	return code, grpcCode, kind, retryAfter, 0, text
}

type writer struct {
	mu sync.Mutex
	w  *bufio.Writer
	f  *os.File
}

func (w *writer) put(r record) {
	b, err := json.Marshal(r)
	if err != nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.w.Write(append(b, '\n'))
	w.w.Flush()
}

// recordingClient is the guard's lease client: the master's own client, each
// call recorded. It decides nothing.
type recordingClient struct {
	inner control.WorkspaceServiceClient
	out   *writer
	v     synthetic
}

func (c *recordingClient) RenewWorkspaceLease(ctx context.Context, id *control.WorkspaceIdentity, opts ...grpc.CallOption) (*control.WorkspaceLeaseFact, error) {
	start := time.Now()
	fact, err := c.inner.RenewWorkspaceLease(ctx, id, opts...)
	end := time.Now()
	code, grpcCode, kind, retryAfter, validFor, text := classify(fact, err)
	c.out.put(record{Op: "renew", Volume: id.GetVolumeId(), Server: id.GetServerId(), Replica: id.GetReplicaId(), Epoch: id.GetEpoch(),
		StartNs: start.UnixNano(), EndNs: end.UnixNano(), Code: code, GrpcCode: grpcCode, RefusalKind: kind, RetryAfterNs: retryAfter, ValidForNs: validFor, Error: text})
	return fact, err
}

func (c *recordingClient) AckWorkspaceRevoked(ctx context.Context, q *control.WorkspaceRevocationAck, opts ...grpc.CallOption) (*control.WorkspaceEmpty, error) {
	start := time.Now()
	r, err := c.inner.AckWorkspaceRevoked(ctx, q, opts...)
	code := "ok"
	if err != nil {
		code = ""
	}
	c.out.put(record{Op: "ack", Volume: q.GetIdentity().GetVolumeId(), Server: q.GetIdentity().GetServerId(), Epoch: q.GetIdentity().GetEpoch(),
		StartNs: start.UnixNano(), EndNs: time.Now().UnixNano(), Code: code, Error: errText(err)})
	return r, err
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// noProjection is the guard's base view: a synthetic volume serves nothing,
// and the guard's Run never reads it.
type noProjection struct{}

func (noProjection) Projection() frontend.Projection { return frontend.Projection{} }

func noStop(context.Context) (uint64, error) { return 0, nil }

func parseVolumes(path string) ([]synthetic, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out []synthetic
	seen := map[string]bool{}
	for i, line := range strings.Split(string(raw), "\n") {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		if len(f) != 4 {
			return nil, fmt.Errorf("line %d: want <volume> <server_id> <data_addr> <ctrl_addr>, got %q", i+1, line)
		}
		if seen[f[0]] {
			return nil, fmt.Errorf("line %d: volume %s twice", i+1, f[0])
		}
		seen[f[0]] = true
		out = append(out, synthetic{f[0], f[1], f[2], f[3]})
	}
	if len(out) == 0 {
		return nil, errors.New("no volumes")
	}
	return out, nil
}

// heartbeat is the holder's report for one synthetic volume (its one slot).
func heartbeat(v synthetic) *control.HeartbeatReport {
	return &control.HeartbeatReport{ServerId: v.Server, SentAt: timestamppb.Now(), Reachable: true, Eligible: true, ReadsLevel: volume.ReadsFormatLevel,
		Slots: []*control.HeartbeatSlot{{VolumeId: v.Volume, ReplicaId: replica, DataAddr: v.Data, CtrlAddr: v.Ctrl, Reachable: true, Eligible: true}}}
}

const replica = "r1"

// holder runs one synthetic holder until ctx ends, on its own connection
// to the master (each holder process dials its own).
func holder(ctx context.Context, master string, v synthetic, every time.Duration, out *writer, wg *sync.WaitGroup) {
	defer wg.Done()
	conn, err := link.DialMasterFromEnv(master)
	if err != nil {
		out.put(record{Op: "setup_error", Volume: v.Volume, Server: v.Server, StartNs: time.Now().UnixNano(), Error: "dial: " + err.Error()})
		return
	}
	defer conn.Close()
	obs := control.NewObservationServiceClient(conn)
	go func() {
		failures := 0
		tick := time.NewTicker(every)
		defer tick.Stop()
		for {
			rpcCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			_, err := obs.ReportHeartbeat(rpcCtx, heartbeat(v))
			cancel()
			if err != nil && ctx.Err() == nil {
				if failures%100 == 0 {
					out.put(record{Op: "heartbeat_error", Volume: v.Volume, Server: v.Server, StartNs: time.Now().UnixNano(), Error: err.Error()})
				}
				failures++
			}
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
	epoch, err := assigned(ctx, conn, v)
	if err != nil {
		if ctx.Err() == nil {
			out.put(record{Op: "setup_error", Volume: v.Volume, Server: v.Server, StartNs: time.Now().UnixNano(), Error: err.Error()})
		}
		return
	}
	out.put(record{Op: "assigned", Volume: v.Volume, Server: v.Server, Replica: replica, Epoch: epoch, StartNs: time.Now().UnixNano(), Code: "ok"})
	id := &control.WorkspaceIdentity{VolumeId: v.Volume, ReplicaId: replica, ServerId: v.Server, Epoch: epoch}
	g, err := volume.NewWorkspaceLeaseGuard(noProjection{}, &recordingClient{inner: control.NewWorkspaceServiceClient(conn), out: out, v: v}, id, noStop, nil)
	if err != nil {
		out.put(record{Op: "setup_error", Volume: v.Volume, Server: v.Server, StartNs: time.Now().UnixNano(), Error: err.Error()})
		return
	}
	runErr := g.Run(ctx)
	out.put(record{Op: "fence", Volume: v.Volume, Server: v.Server, Epoch: epoch, StartNs: time.Now().UnixNano(), Cause: g.FenceCause(), Error: errText(runErr), Declared: ctx.Err() != nil})
}

// assigned waits on the volume's assignment stream for its first line at a
// nonzero epoch, re-subscribing after a stream error, until ctx ends.
func assigned(ctx context.Context, conn *grpc.ClientConn, v synthetic) (uint64, error) {
	asn := control.NewAssignmentServiceClient(conn)
	var last error
	for ctx.Err() == nil {
		stream, err := asn.SubscribeAssignments(ctx, &control.SubscribeRequest{VolumeId: v.Volume, ReplicaId: replica, ServerId: v.Server})
		if err == nil {
			for {
				fact, rerr := stream.Recv()
				if rerr != nil {
					err = rerr
					break
				}
				if fact.GetEpoch() > 0 && fact.GetReplicaId() == replica {
					return fact.GetEpoch(), nil
				}
			}
		}
		last = err
		if status.Code(err) == codes.Canceled {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
	if last == nil {
		last = ctx.Err()
	}
	return 0, fmt.Errorf("no assignment: %v", last)
}

func main() {
	master := flag.String("master", "", "blockmaster address")
	volumesPath := flag.String("volumes", "", "the synthetic volumes file")
	outPath := flag.String("out", "", "the records file (JSON lines, appended)")
	every := flag.Duration("heartbeat", 2*time.Second, "each synthetic holder's heartbeat cadence (the holder's default)")
	duration := flag.Duration("duration", 0, "stop after this long (0: on SIGTERM/SIGINT only)")
	flag.Parse()
	if *master == "" || *volumesPath == "" || *outPath == "" || *every <= 0 {
		fmt.Fprintln(os.Stderr, "usage: v3renew --master ADDR --volumes FILE --out RECORDS.jsonl [--heartbeat 2s] [--duration D]")
		os.Exit(2)
	}
	vs, err := parseVolumes(*volumesPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "v3renew:", err)
		os.Exit(2)
	}
	f, err := os.OpenFile(*outPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		fmt.Fprintln(os.Stderr, "v3renew:", err)
		os.Exit(1)
	}
	out := &writer{w: bufio.NewWriter(f), f: f}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	if *duration > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, *duration)
		defer cancel()
	}
	out.put(record{Op: "start", StartNs: time.Now().UnixNano(), Code: "ok", Count: len(vs)})
	go func() {
		<-ctx.Done()
		out.put(record{Op: "stop", StartNs: time.Now().UnixNano(), Code: "ok"})
	}()
	var wg sync.WaitGroup
	for _, v := range vs {
		wg.Add(1)
		go holder(ctx, *master, v, *every, out, &wg)
	}
	wg.Wait()
	out.mu.Lock()
	out.w.Flush()
	f.Close()
	out.mu.Unlock()
}
