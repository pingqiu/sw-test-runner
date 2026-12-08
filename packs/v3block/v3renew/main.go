//go:build ignore

// v3renew is the L-3 renewal load: many synthetic workspace holders renewing
// their leases against one blockmaster. It is built inside the product
// checkout under test (its go.mod and module cache), as v3ctl is, so the
// runner module never imports the product. The build copies this file and
// packs/v3block/v3renewcore/core.go (its package line rewritten to main):
//
//	tail -n +2 v3renew/main.go > <product>/.runner-v3renew/main.go
//	sed 's/^package v3renewcore$/package main/' v3renewcore/core.go > <product>/.runner-v3renew/core.go
//	(cd <product> && go build -o <bin>/v3renew ./.runner-v3renew)
//
//	v3renew --master ADDR --volumes FILE --out RECORDS.jsonl [--tls-dir DIR] [--heartbeat 2s] [--duration D]
//
// With --tls-dir each synthetic holder dials blockmaster under mutual TLS
// with its own node certificate, DIR/<server_id>.crt and .key (CN = its
// server id, listed in the master's role file as a node), verifying the
// master against DIR/ca.crt: the master's node identity check
// (auth.RequireNode) is exercised for every synthetic holder. Without it, a
// plaintext dial (a loopback master in development mode only).
//
// FILE has one synthetic volume per line: "<volume> <server_id> <data_addr>
// <ctrl_addr>", each placed in the run's cluster spec on its own server id
// with replica r1, the server registered with this host's address. Per volume,
// like one holder process: its own connection, a heartbeat as that server with
// that one slot every --heartbeat (the holder's default cadence), its first
// assignment (checked to name this volume, replica r1 and this server; the
// subscription is then closed: this is a first-assignment-only holder, not the
// holder's whole assignment lifecycle), and from that epoch the product's own
// workspace lease guard (volume.NewWorkspaceLeaseGuard, its Run): its renewal
// schedule, its 2 s renewal timeout and its expiry fence are the product's,
// never this file's. The renewer only wraps the gRPC client to record each
// call, through the core's recorder, which never blocks the guard (a full
// queue drops and fails the run instead).
//
// Lifecycle (core.Run): the start record; every holder and its heartbeat
// registered before they start; on SIGTERM/SIGINT or --duration, the stop
// record first, then the cancel (each guard fences with the product's own
// shutdown cause, attributed from the guard's latched cause, core.Declared),
// the join of every producer, and only then the records' close. Exit 0 only
// for a whole run: no setup failure, no early end, no dropped or unwritten
// record; 1 otherwise; 2 usage.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/seaweedfs/seaweed-block/core/frontend"
	"github.com/seaweedfs/seaweed-block/core/host/volume"
	"github.com/seaweedfs/seaweed-block/core/rpc/control"
	"github.com/seaweedfs/seaweed-block/core/rpc/link"
	"google.golang.org/grpc"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// synthetic is one line of the volumes file.
type synthetic struct {
	Volume, Server, Data, Ctrl string
}

const replica = "r1"

// recordQueue is the recorder's queue: about 30 s of the gate's 2x
// renewal rate (2000 holders, one renewal per ~6.7 s) before a drop.
const recordQueue = 1 << 14

// refusalCodes maps a renewal refusal's typed kind to the code the outcomes
// table holds for verb renew. OTHER (or no detail at all) is not here: an
// untyped refusal, recorded with code "".
// Use the stable wire number so the recorder still builds on older sources.
const busyKind = control.WorkspaceLeaseRefusal_Kind(6)

var refusalCodes = map[control.WorkspaceLeaseRefusal_Kind]string{
	control.WorkspaceLeaseRefusal_BARRIER:  "lease_barrier",
	control.WorkspaceLeaseRefusal_MOVED:    "lease_moved",
	control.WorkspaceLeaseRefusal_DELETED:  "lease_deleted",
	control.WorkspaceLeaseRefusal_IDENTITY: "lease_identity",
	control.WorkspaceLeaseRefusal_FINAL:    "lease_final",
	busyKind:                               "lease_busy",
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
			if r.GetKind() == busyKind {
				kind = "BUSY"
			}
		}
	}
	return code, grpcCode, kind, retryAfter, 0, text
}

// recordingClient is the guard's lease client: the master's own client, each
// call queued for recording (never waited on). It decides nothing.
type recordingClient struct {
	inner control.WorkspaceServiceClient
	rec   *Recorder
}

func (c *recordingClient) RenewWorkspaceLease(ctx context.Context, id *control.WorkspaceIdentity, opts ...grpc.CallOption) (*control.WorkspaceLeaseFact, error) {
	start := time.Now()
	fact, err := c.inner.RenewWorkspaceLease(ctx, id, opts...)
	end := time.Now()
	code, grpcCode, kind, retryAfter, validFor, text := classify(fact, err)
	c.rec.Put(Record{Op: "renew", Volume: id.GetVolumeId(), Server: id.GetServerId(), Replica: id.GetReplicaId(), Epoch: id.GetEpoch(),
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
	c.rec.Put(Record{Op: "ack", Volume: q.GetIdentity().GetVolumeId(), Server: q.GetIdentity().GetServerId(), Epoch: q.GetIdentity().GetEpoch(),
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

// heartbeats reports v every `every` until ctx ends.
func heartbeats(ctx context.Context, obs control.ObservationServiceClient, v synthetic, every time.Duration, rec *Recorder) {
	failures := 0
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		rpcCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		_, err := obs.ReportHeartbeat(rpcCtx, heartbeat(v))
		cancel()
		if err != nil && ctx.Err() == nil {
			if failures%100 == 0 {
				rec.Put(Record{Op: "heartbeat_error", Volume: v.Volume, Server: v.Server, StartNs: time.Now().UnixNano(), Code: "", Error: err.Error()})
			}
			failures++
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// dial opens the holder's own connection: mutual TLS with its own node
// certificate when tlsDir is set, plaintext otherwise.
func dial(master, tlsDir string, v synthetic) (*grpc.ClientConn, error) {
	if tlsDir == "" {
		return link.DialMasterFromEnv(master)
	}
	creds, err := link.ClientCredentials(link.TLSFiles{Cert: filepath.Join(tlsDir, v.Server+".crt"), Key: filepath.Join(tlsDir, v.Server+".key"), CA: filepath.Join(tlsDir, "ca.crt")}, "")
	if err != nil {
		return nil, err
	}
	return link.DialMaster(master, creds)
}

// holderSteps are one synthetic holder's product steps for the core's
// StartHolder (its setup accounting, recording and fence attribution are the
// core's, tested in the runner): its own connection, its heartbeats, its
// first assignment, and the product's lease guard, constructed and run until
// it fences, answering the guard's latched cause.
func holderSteps(master, tlsDir string, v synthetic, every time.Duration, rec *Recorder) HolderSteps {
	var conn *grpc.ClientConn
	return HolderSteps{
		Volume: v.Volume, Server: v.Server,
		Dial: func() (io.Closer, error) {
			c, err := dial(master, tlsDir, v)
			conn = c
			return c, err
		},
		Heartbeats: func(ctx context.Context) {
			heartbeats(ctx, control.NewObservationServiceClient(conn), v, every, rec)
		},
		Assign: func(ctx context.Context) (uint64, error) { return firstAssignment(ctx, conn, v) },
		Guard: func(ctx context.Context, epoch uint64) (string, error, error) {
			id := &control.WorkspaceIdentity{VolumeId: v.Volume, ReplicaId: replica, ServerId: v.Server, Epoch: epoch}
			g, err := volume.NewWorkspaceLeaseGuard(noProjection{}, &recordingClient{inner: control.NewWorkspaceServiceClient(conn), rec: rec}, id, noStop, nil)
			if err != nil {
				return "", nil, err
			}
			runErr := g.Run(ctx)
			cause := g.FenceCause()
			return cause, runErr, nil
		},
	}
}

// firstAssignment takes the volume's first line at a nonzero epoch that names
// this volume, replica r1 and this server, on a subscription of its own that
// is closed once it answers (or on ctx); a fact naming anything else is
// skipped. A stream error re-subscribes after a pause.
func firstAssignment(ctx context.Context, conn *grpc.ClientConn, v synthetic) (uint64, error) {
	asn := control.NewAssignmentServiceClient(conn)
	var last error
	for ctx.Err() == nil {
		sctx, cancel := context.WithCancel(ctx)
		stream, err := asn.SubscribeAssignments(sctx, &control.SubscribeRequest{VolumeId: v.Volume, ReplicaId: replica, ServerId: v.Server})
		for err == nil {
			fact, rerr := stream.Recv()
			if rerr != nil {
				err = rerr
				break
			}
			if fact.GetEpoch() > 0 && fact.GetVolumeId() == v.Volume && fact.GetReplicaId() == replica && fact.GetServerId() == v.Server {
				cancel()
				return fact.GetEpoch(), nil
			}
			last = fmt.Errorf("skipped an assignment naming volume %q replica %q server %q epoch %d", fact.GetVolumeId(), fact.GetReplicaId(), fact.GetServerId(), fact.GetEpoch())
		}
		cancel()
		if err != nil {
			last = err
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
	outPath := flag.String("out", "", "the records file (JSON lines, created; must not exist)")
	every := flag.Duration("heartbeat", 2*time.Second, "each synthetic holder's heartbeat cadence (the holder's default)")
	duration := flag.Duration("duration", 0, "stop after this long (0: on SIGTERM/SIGINT only)")
	tlsDir := flag.String("tls-dir", "", "each holder's node certificate DIR/<server_id>.crt/.key and DIR/ca.crt (mutual TLS); empty: plaintext")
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
	f, err := os.OpenFile(*outPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		fmt.Fprintln(os.Stderr, "v3renew:", err)
		os.Exit(1)
	}
	rec := NewRecorder(f, recordQueue)
	sig, stopSignals := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stopSignals()
	trigger := make(chan struct{})
	go func() {
		var timeout <-chan time.Time
		if *duration > 0 {
			timeout = time.After(*duration)
		}
		select {
		case <-sig.Done():
		case <-timeout:
		}
		close(trigger)
	}()
	setup := &Setup{TypedBusyBuild: busyKind.Descriptor().Values().ByNumber(6) != nil}
	now := func() int64 { return time.Now().UnixNano() }
	runErr := Run(trigger, rec, len(vs), now, setup, func(ctx context.Context, wg *sync.WaitGroup) {
		for _, v := range vs {
			StartHolder(ctx, wg, holderSteps(*master, *tlsDir, v, *every, rec), rec, setup, now)
		}
	})
	if runErr != nil {
		fmt.Fprintln(os.Stderr, "v3renew:", runErr)
	}
	os.Exit(ExitCode(runErr))
}
