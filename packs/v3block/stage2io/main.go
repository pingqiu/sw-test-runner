//go:build ignore

// Command stage2io writes, verifies and zero-checks blocks of one sw-block volume over NVMe/TCP, in user space.
//
//	stage2io write  -addr H:P -nqn NQN -journal J -seed S -lbas SPEC [-flush-every N] [-gen G]
//	stage2io verify -addr H:P -nqn NQN -journal J
//	stage2io zero   -addr H:P -nqn NQN -lbas SPEC
//	stage2io pace   -addr H:P -nqn NQN -lbas SPEC -log L [-interval 50ms] [-stop-file F] [-max-duration 2h] [-seed S]
//
// -dev PATH instead of -addr/-nqn uses a local block device (the kernel's NVMe host already connected to the
// volume): O_DIRECT reads and writes, and a flush is fsync. Every mode takes either form.
//
// write, verify and zero move contiguous LBAs in extents of up to -extent blocks (default 256, 1 MiB): one O_DIRECT
// call per extent on a device, so a load is not bound by the latency of one 4 KiB request at a time. Every block is
// still judged on its own (extent.go): a verify compares each block's sha256 with its journal entry, and an extent
// whose read fails is read again block by block, so a read error names its LBA. verify reads in ascending LBA order.
// pace stays one block per write by design.
//
// pace is a guest during a snapshot: one block written then flushed every -interval, cycling over -lbas, until
// -stop-file exists or -max-duration passes. Each op is one line in -log: start_ns write_ns flush_ns lba result
// (result ok or the error). Busy retries count in the latency. It does not journal: its LBAs must be outside any
// journaled set.
//
// A block is written and, after the flush that covers it succeeds, appended to the journal as
// {"lba":N,"sha":"hex","gen":G}. verify reads every journaled LBA (the last entry per LBA wins) and
// compares sha256. SPEC is a comma list of: N (one LBA), A-B (inclusive range), stride:FROM:STEP:COUNT.
// Exit 0 = every check held; 1 = a check failed (counts on stdout); 2 = usage or connection error.
package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/seaweedfs/seaweed-block/core/frontend/nvme"
)

const blockSize = 4096

// entry, appendEntries and readJournal are in journal.go; runs, checkRun and zeroRun in extent.go (both copied
// beside this file at build).

// statusErr is a completed command with a non-zero NVMe status. DNR clear (bit 15) means retryable, as for
// the backend's busy / not-ready refusals; a Linux guest retries those (a measured guest made 6 tries in all).
type statusErr struct {
	op     string
	status uint16
}

func (e *statusErr) Error() string { return fmt.Sprintf("%s status 0x%04x", e.op, e.status) }
func (e *statusErr) busy() bool    { return e.status != 0 && e.status&0x8000 == 0 }

const guestTries = 6

// busyStats counts busy refusals across a run.
type busyStats struct {
	refusals, maxConsecutive, exhausted int
}

// retry runs op until it succeeds, fails with a non-busy error, or has been refused busy guestTries times.
func (s *busyStats) retry(op func() error) error {
	consecutive := 0
	for try := 1; ; try++ {
		err := op()
		var se *statusErr
		if err == nil || !errors.As(err, &se) || !se.busy() {
			return err
		}
		s.refusals++
		consecutive++
		if consecutive > s.maxConsecutive {
			s.maxConsecutive = consecutive
		}
		if try >= guestTries {
			s.exhausted++
			return fmt.Errorf("retry exhausted after %d busy refusals: %w", try, err)
		}
	}
}

// dev is one block target: NVMe/TCP in user space (conn), or a local block device (blockdev).
type dev interface {
	write(lba uint64, data []byte, d time.Duration) error
	flush(d time.Duration) error
	read(lba uint64, d time.Duration) ([]byte, error)
	// readN and writeN move n contiguous blocks from lba in one call where the target can (a device), else block
	// by block.
	readN(lba uint64, n int, d time.Duration) ([]byte, error)
	writeN(lba uint64, data []byte, d time.Duration) error
	close()
}

// blockdev is a local block device opened with O_DIRECT; the deadline argument is unused (the kernel's own
// timeouts apply).
type blockdev struct{ f *os.File }

func openDev(path string) (*blockdev, error) {
	f, err := os.OpenFile(path, os.O_RDWR|syscall.O_DIRECT, 0)
	if err != nil {
		return nil, err
	}
	return &blockdev{f: f}, nil
}

// aligned returns a blockSize buffer aligned to blockSize, as O_DIRECT needs.
func aligned() []byte { return alignedN(1) }

// alignedN returns an n-block buffer aligned to blockSize.
func alignedN(n int) []byte {
	raw := make([]byte, (n+1)*blockSize)
	off := int(uintptr(unsafe.Pointer(&raw[0])) & (blockSize - 1))
	if off != 0 {
		off = blockSize - off
	}
	return raw[off : off+n*blockSize : off+n*blockSize]
}

func (b *blockdev) readN(lba uint64, n int, _ time.Duration) ([]byte, error) {
	buf := alignedN(n)
	if _, err := b.f.ReadAt(buf, int64(lba)*blockSize); err != nil {
		return nil, err
	}
	return buf, nil
}

func (b *blockdev) writeN(lba uint64, data []byte, _ time.Duration) error {
	buf := alignedN(len(data) / blockSize)
	copy(buf, data)
	_, err := b.f.WriteAt(buf, int64(lba)*blockSize)
	return err
}

func (b *blockdev) write(lba uint64, data []byte, _ time.Duration) error {
	buf := aligned()
	copy(buf, data)
	_, err := b.f.WriteAt(buf, int64(lba)*blockSize)
	return err
}

func (b *blockdev) flush(_ time.Duration) error { return b.f.Sync() }

func (b *blockdev) read(lba uint64, _ time.Duration) ([]byte, error) {
	buf := aligned()
	if _, err := b.f.ReadAt(buf, int64(lba)*blockSize); err != nil {
		return nil, err
	}
	return buf, nil
}

func (b *blockdev) close() { _ = b.f.Close() }

type conn struct {
	admin, io net.Conn
	r         *nvme.Reader
	w         *nvme.Writer
	cid       uint16
}

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	mode := os.Args[1]
	fs := flag.NewFlagSet(mode, flag.ExitOnError)
	addr := fs.String("addr", "", "NVMe/TCP listener host:port")
	nqn := fs.String("nqn", "", "subsystem NQN")
	journal := fs.String("journal", "", "journal file")
	seed := fs.Uint64("seed", 0, "data seed")
	gen := fs.Uint64("gen", 1, "write generation (a later overwrite uses a higher one)")
	lbas := fs.String("lbas", "", "LBA spec")
	flushEvery := fs.Int("flush-every", 1, "blocks per flush (each journaled only after its flush)")
	opTimeout := fs.Duration("op-timeout", 30*time.Second, "per dial/op deadline")
	paceLog := fs.String("log", "", "pace: per-op latency log")
	interval := fs.Duration("interval", 50*time.Millisecond, "pace: time between op starts")
	stopFile := fs.String("stop-file", "", "pace: stop once this file exists")
	maxDur := fs.Duration("max-duration", 2*time.Hour, "pace: stop after this long")
	devPath := fs.String("dev", "", "a local block device instead of -addr/-nqn")
	extent := fs.Int("extent", 256, "write/verify/zero: the most contiguous blocks moved in one call")
	expect := fs.Int("expect", -1, "verify: the number of distinct LBAs the journal must hold (exit 2 otherwise)")
	_ = fs.Parse(os.Args[2:])
	var c dev
	switch {
	case *devPath != "" && *addr == "" && *nqn == "":
		d, err := openDev(*devPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "stage2io: open %s: %v\n", *devPath, err)
			os.Exit(2)
		}
		c = d
	case *devPath == "" && *addr != "" && *nqn != "":
		nc, err := dial(*addr, *nqn, *opTimeout)
		if err != nil {
			fmt.Fprintf(os.Stderr, "stage2io: dial %s: %v\n", *addr, err)
			os.Exit(2)
		}
		c = nc
	default:
		usage()
	}
	defer c.close()
	switch mode {
	case "write":
		os.Exit(doWrite(c, *journal, *seed, *gen, *lbas, *flushEvery, *extent, *opTimeout))
	case "verify":
		os.Exit(doVerify(c, *journal, *expect, *extent, *opTimeout))
	case "zero":
		os.Exit(doZero(c, *lbas, *extent, *opTimeout))
	case "pace":
		os.Exit(doPace(c, *paceLog, *journal, *seed, *lbas, *interval, *stopFile, *maxDur, *opTimeout))
	default:
		usage()
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: stage2io write|verify|zero|pace (-addr H:P -nqn NQN | -dev PATH) [-journal J] [-seed S] [-lbas SPEC]")
	os.Exit(2)
}

func parseLBAs(spec string) ([]uint64, error) {
	var out []uint64
	for _, part := range strings.Split(spec, ",") {
		part = strings.TrimSpace(part)
		switch {
		case part == "":
		case strings.HasPrefix(part, "stride:"):
			f := strings.Split(part, ":")
			if len(f) != 4 {
				return nil, fmt.Errorf("bad stride %q", part)
			}
			from, e1 := strconv.ParseUint(f[1], 10, 64)
			step, e2 := strconv.ParseUint(f[2], 10, 64)
			n, e3 := strconv.ParseUint(f[3], 10, 64)
			if e1 != nil || e2 != nil || e3 != nil || step == 0 {
				return nil, fmt.Errorf("bad stride %q", part)
			}
			for i := uint64(0); i < n; i++ {
				out = append(out, from+i*step)
			}
		case strings.Contains(part, "-"):
			f := strings.SplitN(part, "-", 2)
			a, e1 := strconv.ParseUint(f[0], 10, 64)
			b, e2 := strconv.ParseUint(f[1], 10, 64)
			if e1 != nil || e2 != nil || b < a {
				return nil, fmt.Errorf("bad range %q", part)
			}
			for l := a; l <= b; l++ {
				out = append(out, l)
			}
		default:
			l, err := strconv.ParseUint(part, 10, 64)
			if err != nil {
				return nil, fmt.Errorf("bad lba %q", part)
			}
			out = append(out, l)
		}
	}
	return out, nil
}

func block(seed, gen, lba uint64) []byte {
	var k [24]byte
	binary.LittleEndian.PutUint64(k[0:], seed)
	binary.LittleEndian.PutUint64(k[8:], gen)
	binary.LittleEndian.PutUint64(k[16:], lba)
	s := sha256.Sum256(k[:])
	out := make([]byte, 0, blockSize)
	for len(out) < blockSize {
		out = append(out, s[:]...)
	}
	return out
}

func doWrite(c dev, journal string, seed, gen uint64, spec string, flushEvery, extent int, opTimeout time.Duration) int {
	var bs busyStats
	lbas, err := parseLBAs(spec)
	if err != nil || journal == "" || flushEvery < 1 {
		fmt.Fprintf(os.Stderr, "stage2io write: %v (journal and -lbas required, flush-every >= 1)\n", err)
		return 2
	}
	f, err := os.OpenFile(journal, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		fmt.Fprintln(os.Stderr, "stage2io write:", err)
		return 2
	}
	jw := bufio.NewWriter(f)
	start := time.Now()
	var pending []entry
	acked, failed := 0, 0
	var journalErr error
	var lat []time.Duration
	t0 := time.Now()
	for i, l := range lbas {
		data := block(seed, gen, l)
		sum := sha256.Sum256(data)
		pending = append(pending, entry{LBA: l, SHA: hex.EncodeToString(sum[:]), Gen: gen})
		if len(pending) == flushEvery || i == len(lbas)-1 {
			// the group's blocks go out in contiguous extents; none is journaled before the flush that covers it
			group := make([]uint64, len(pending))
			for k, e := range pending {
				group[k] = e.LBA
			}
			var werr error
			for _, r := range runs(group, extent) {
				buf := make([]byte, 0, len(r)*blockSize)
				for _, x := range r {
					buf = append(buf, block(seed, gen, x)...)
				}
				if werr = bs.retry(func() error { return c.writeN(r[0], buf, opTimeout) }); werr != nil {
					fmt.Fprintf(os.Stderr, "stage2io write lbas %d-%d: %v\n", r[0], r[len(r)-1], werr)
					break
				}
			}
			if werr != nil {
				failed += len(pending)
				break
			}
			if err := bs.retry(func() error { return c.flush(opTimeout) }); err != nil {
				fmt.Fprintf(os.Stderr, "stage2io flush after lba %d: %v\n", l, err)
				failed += len(pending)
				break
			}
			if journalErr = appendEntries(jw, pending); journalErr != nil {
				fmt.Fprintf(os.Stderr, "stage2io write: journal: %v\n", journalErr)
				break
			}
			acked += len(pending)
			pending = pending[:0]
			lat = append(lat, time.Since(t0))
			t0 = time.Now()
		}
	}
	if journalErr == nil {
		journalErr = jw.Flush()
	}
	if journalErr == nil {
		journalErr = f.Sync()
	}
	if err := f.Close(); journalErr == nil {
		journalErr = err
	}
	el := time.Since(start).Seconds()
	sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
	p := func(q float64) float64 {
		if len(lat) == 0 {
			return 0
		}
		return lat[int(q*float64(len(lat)-1))].Seconds() * 1000
	}
	fmt.Printf("BUSY op=write refusals=%d max_consecutive=%d exhausted=%d\n", bs.refusals, bs.maxConsecutive, bs.exhausted)
	fmt.Printf("WRITE acked=%d failed=%d seconds=%.1f MBps=%.1f group_p50_ms=%.1f group_p99_ms=%.1f\n",
		acked, failed, el, float64(acked)*blockSize/1e6/el, p(0.5), p(0.99))
	if journalErr != nil {
		// the device took the blocks, but the journal that proves them is incomplete: not evidence
		fmt.Printf("JOURNAL error=%q\n", journalErr.Error())
		return 2
	}
	if failed > 0 {
		return 1
	}
	return 0
}

func doVerify(c dev, journal string, expect, extent int, opTimeout time.Duration) int {
	var bs busyStats
	f, err := os.Open(journal)
	if err != nil {
		fmt.Fprintln(os.Stderr, "stage2io verify:", err)
		return 2
	}
	last, err := readJournal(f, expect)
	f.Close()
	if err != nil {
		// a journal that is not whole, or does not cover the load, is not evidence: nothing in it is verified
		fmt.Printf("JOURNAL error=%q\n", err.Error())
		return 2
	}
	if len(last) == 0 {
		fmt.Println("VERIFY journaled=0 (nothing to verify is a failure)")
		return 1
	}
	ok, bad, rerr := 0, 0, 0
	keys := make([]uint64, 0, len(last))
	for l := range last {
		keys = append(keys, l)
	}
	start := time.Now()
	judge := func(r []uint64, data []byte) {
		good, wrong := checkRun(r, data, last)
		ok += len(good)
		for _, l := range wrong {
			bad++
			if bad <= 5 {
				fmt.Fprintf(os.Stderr, "stage2io verify lba %d: sha mismatch (gen %d)\n", l, last[l].Gen)
			}
		}
	}
	for _, r := range runs(keys, extent) {
		var data []byte
		err := bs.retry(func() (e error) { data, e = c.readN(r[0], len(r), opTimeout); return })
		if err == nil && len(data) == len(r)*blockSize {
			judge(r, data)
			continue
		}
		// the extent's read failed: read it again block by block, so each error names its own LBA
		for _, l := range r {
			var one []byte
			if err := bs.retry(func() (e error) { one, e = c.read(l, opTimeout); return }); err != nil || len(one) != blockSize {
				rerr++
				fmt.Fprintf(os.Stderr, "stage2io verify lba %d: %v\n", l, err)
				continue
			}
			judge([]uint64{l}, one)
		}
	}
	el := time.Since(start).Seconds()
	fmt.Printf("BUSY op=verify refusals=%d max_consecutive=%d exhausted=%d\n", bs.refusals, bs.maxConsecutive, bs.exhausted)
	// the summary line is the runner's contract (ops_load.go parses it whole); the rate is a line of its own
	fmt.Printf("VERIFY journaled=%d ok=%d mismatched=%d read_errors=%d\n", len(last), ok, bad, rerr)
	fmt.Printf("VERIFY_RATE seconds=%.1f MBps=%.1f\n", el, float64(len(last))*blockSize/1e6/max(el, 1e-9))
	if bad > 0 || rerr > 0 {
		return 1
	}
	return 0
}

func doZero(c dev, spec string, extent int, opTimeout time.Duration) int {
	lbas, err := parseLBAs(spec)
	if err != nil || len(lbas) == 0 {
		fmt.Fprintf(os.Stderr, "stage2io zero: %v (-lbas required)\n", err)
		return 2
	}
	ok, bad, checked := 0, 0, 0
	for _, r := range runs(lbas, extent) {
		checked += len(r)
		data, err := c.readN(r[0], len(r), opTimeout)
		if err == nil && len(data) == len(r)*blockSize {
			nz := len(zeroRun(r, data))
			ok, bad = ok+len(r)-nz, bad+nz
			continue
		}
		for _, l := range r { // the extent's read failed: block by block, an error counts as not zero
			one, err := c.read(l, opTimeout)
			if err == nil && len(one) == blockSize && len(zeroRun([]uint64{l}, one)) == 0 {
				ok++
			} else {
				bad++
			}
		}
	}
	fmt.Printf("ZERO checked=%d zero=%d nonzero_or_error=%d\n", checked, ok, bad)
	if bad > 0 {
		return 1
	}
	return 0
}

func dial(addr, nqn string, opTimeout time.Duration) (c *conn, err error) {
	c = &conn{}
	defer func() {
		if err != nil {
			c.close()
		}
	}()
	cd := nvme.ConnectData{HostID: [16]byte{0x5e, 0xa2}, SubNQN: nqn, HostNQN: "nqn.2026-11.io.seaweedfs:stage2io"}
	var cntlID uint16
	for qid := uint32(0); qid <= 1; qid++ {
		nc, err := net.DialTimeout("tcp", addr, 5*time.Second)
		if err != nil {
			return c, err
		}
		if qid == 0 {
			c.admin = nc
		} else {
			c.io = nc
		}
		_ = nc.SetDeadline(time.Now().Add(opTimeout))
		r, w := nvme.NewReader(nc), nvme.NewWriter(nc)
		if err := w.SendHeaderOnly(0x0, &nvme.ICRequest{PDUMaxR2T: 1}, 120); err != nil {
			return c, fmt.Errorf("ICReq: %w", err)
		}
		if ch, err := r.Dequeue(); err != nil || ch.Type != 0x1 {
			return c, fmt.Errorf("ICResp: type %v err %v", ch, err)
		}
		if err := r.Receive(&nvme.ICResponse{}); err != nil {
			return c, fmt.Errorf("ICResp body: %w", err)
		}
		cd.CNTLID = 0xFFFF
		if qid == 1 {
			cd.CNTLID = cntlID
		}
		buf := make([]byte, 1024)
		cd.Marshal(buf)
		c.cid++
		cmd := nvme.CapsuleCommand{OpCode: 0x7F, FCType: 0x01, CID: c.cid, D10: qid << 16}
		if err := w.SendWithData(0x4, 0, &cmd, 64, buf); err != nil {
			return c, fmt.Errorf("connect qid %d: %w", qid, err)
		}
		resp, err := response(r)
		if err != nil || resp.Status != 0 {
			return c, fmt.Errorf("connect qid %d: status 0x%04x err %v", qid, resp.Status, err)
		}
		if qid == 0 {
			cntlID = uint16(resp.DW0 & 0xFFFF)
		} else {
			c.r, c.w = r, w
		}
	}
	return c, nil
}

func response(r *nvme.Reader) (nvme.CapsuleResponse, error) {
	var resp nvme.CapsuleResponse
	ch, err := r.Dequeue()
	if err != nil || ch.Type != 0x5 {
		return resp, fmt.Errorf("response: type %v err %v", ch, err)
	}
	return resp, r.Receive(&resp)
}

func (c *conn) cmd(op uint8, lba uint64, blocks int) nvme.CapsuleCommand {
	c.cid++
	cmd := nvme.CapsuleCommand{OpCode: op, CID: c.cid, NSID: 1}
	if blocks > 0 {
		cmd.D10, cmd.D11, cmd.D12 = uint32(lba), uint32(lba>>32), uint32(blocks-1)
	}
	return cmd
}

func doPace(c dev, logPath, journal string, seed uint64, spec string, interval time.Duration, stopFile string, maxDur, opTimeout time.Duration) int {
	var bs busyStats
	lbas, err := parseLBAs(spec)
	if err != nil || len(lbas) == 0 || logPath == "" || interval <= 0 {
		fmt.Fprintf(os.Stderr, "stage2io pace: %v (-lbas and -log required, -interval > 0)\n", err)
		return 2
	}
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		fmt.Fprintln(os.Stderr, "stage2io pace:", err)
		return 2
	}
	defer f.Close()
	lw := bufio.NewWriter(f)
	var jf *os.File
	var jw *bufio.Writer
	if journal != "" {
		if jf, err = os.OpenFile(journal, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err != nil {
			fmt.Fprintln(os.Stderr, "stage2io pace:", err)
			return 2
		}
		jw = bufio.NewWriter(jf)
	}
	var recErr error // a log or journal write that failed: the record of the load is incomplete
	end := time.Now().Add(maxDur)
	next := time.Now()
	ops, failed := 0, 0
	var lat []time.Duration
	for i := 0; time.Now().Before(end); i++ {
		if stopFile != "" {
			if _, err := os.Stat(stopFile); err == nil {
				break
			}
		}
		if d := time.Until(next); d > 0 {
			time.Sleep(d)
		}
		next = next.Add(interval)
		l := lbas[i%len(lbas)]
		data := block(seed, uint64(i/len(lbas))+1, l)
		t0 := time.Now()
		werr := bs.retry(func() error { return c.write(l, data, opTimeout) })
		t1 := time.Now()
		ferr := werr
		if werr == nil {
			ferr = bs.retry(func() error { return c.flush(opTimeout) })
		}
		t2 := time.Now()
		res := "ok"
		if ferr != nil {
			res = strings.ReplaceAll(ferr.Error(), " ", "_")
			failed++
		}
		ops++
		lat = append(lat, t2.Sub(t0))
		if _, err := fmt.Fprintf(lw, "%d %d %d %d %s\n", t0.UnixNano(), t1.Sub(t0).Nanoseconds(), t2.Sub(t1).Nanoseconds(), l, res); err != nil && recErr == nil {
			recErr = err
		}
		if ferr == nil && jw != nil {
			sum := sha256.Sum256(data)
			if err := appendEntries(jw, []entry{{LBA: l, SHA: hex.EncodeToString(sum[:]), Gen: uint64(i/len(lbas)) + 1}}); err != nil && recErr == nil {
				recErr = err
			}
		}
		if i%20 == 0 {
			if err := lw.Flush(); err != nil && recErr == nil {
				recErr = err
			}
		}
		if recErr != nil {
			break
		}
	}
	if err := lw.Flush(); err != nil && recErr == nil {
		recErr = err
	}
	if jw != nil {
		if err := jw.Flush(); err != nil && recErr == nil {
			recErr = err
		}
		if err := jf.Sync(); err != nil && recErr == nil {
			recErr = err
		}
		if err := jf.Close(); err != nil && recErr == nil {
			recErr = err
		}
	}
	sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
	p := func(q float64) float64 {
		if len(lat) == 0 {
			return 0
		}
		return lat[int(q*float64(len(lat)-1))].Seconds() * 1000
	}
	fmt.Printf("BUSY op=pace refusals=%d max_consecutive=%d exhausted=%d\n", bs.refusals, bs.maxConsecutive, bs.exhausted)
	fmt.Printf("PACE ops=%d failed=%d op_p50_ms=%.2f op_p99_ms=%.2f op_max_ms=%.2f\n", ops, failed, p(0.5), p(0.99), p(1))
	if recErr != nil {
		fmt.Printf("JOURNAL error=%q\n", recErr.Error())
		return 2
	}
	if failed > 0 {
		return 1
	}
	return 0
}

func (c *conn) write(lba uint64, data []byte, d time.Duration) error {
	_ = c.io.SetDeadline(time.Now().Add(d))
	cmd := c.cmd(0x01, lba, len(data)/blockSize)
	if err := c.w.SendHeaderOnly(0x4, &cmd, 64); err != nil {
		return err
	}
	ch, err := c.r.Dequeue()
	if err != nil || ch.Type != 0x9 {
		return fmt.Errorf("want R2T, got type %v err %v", ch, err)
	}
	var r2t nvme.R2THeader
	if err := c.r.Receive(&r2t); err != nil {
		return err
	}
	h2c := nvme.H2CDataHeader{CCCID: cmd.CID, TAG: r2t.TAG, DATAL: uint32(len(data))}
	if err := c.w.SendWithData(0x6, 0, &h2c, 16, data); err != nil {
		return err
	}
	if resp, err := response(c.r); err != nil || resp.Status != 0 {
		if err != nil {
			return fmt.Errorf("write: %w", err)
		}
		return &statusErr{"write", resp.Status}
	}
	return nil
}

func (c *conn) flush(d time.Duration) error {
	_ = c.io.SetDeadline(time.Now().Add(d))
	cmd := c.cmd(0x00, 0, 0)
	if err := c.w.SendHeaderOnly(0x4, &cmd, 64); err != nil {
		return err
	}
	if resp, err := response(c.r); err != nil || resp.Status != 0 {
		if err != nil {
			return fmt.Errorf("flush: %w", err)
		}
		return &statusErr{"flush", resp.Status}
	}
	return nil
}

func (c *conn) read(lba uint64, d time.Duration) ([]byte, error) {
	_ = c.io.SetDeadline(time.Now().Add(d))
	cmd := c.cmd(0x02, lba, 1)
	if err := c.w.SendHeaderOnly(0x4, &cmd, 64); err != nil {
		return nil, err
	}
	var data []byte
	for {
		ch, err := c.r.Dequeue()
		if err != nil {
			return nil, err
		}
		if ch.Type == 0x5 {
			var resp nvme.CapsuleResponse
			if err := c.r.Receive(&resp); err != nil || resp.Status != 0 {
				if err != nil {
					return nil, fmt.Errorf("read: %w", err)
				}
				return nil, &statusErr{"read", resp.Status}
			}
			break
		}
		if ch.Type != 0x7 {
			return nil, fmt.Errorf("unexpected PDU type 0x%x", ch.Type)
		}
		var dh nvme.C2HDataHeader
		if err := c.r.Receive(&dh); err != nil {
			return nil, err
		}
		part := make([]byte, c.r.Length())
		if err := c.r.ReceiveData(part); err != nil {
			return nil, err
		}
		data = append(data, part...)
	}
	if len(data) != blockSize {
		return nil, fmt.Errorf("read %d bytes, want %d", len(data), blockSize)
	}
	return data, nil
}

// readN and writeN on the user-space NVMe/TCP connection move one block per command (its read and write carry
// one block): correct, not fast; the bulk path is the kernel's device (-dev).
func (c *conn) readN(lba uint64, n int, d time.Duration) ([]byte, error) {
	out := make([]byte, 0, n*blockSize)
	for i := 0; i < n; i++ {
		one, err := c.read(lba+uint64(i), d)
		if err != nil {
			return nil, err
		}
		out = append(out, one...)
	}
	return out, nil
}

func (c *conn) writeN(lba uint64, data []byte, d time.Duration) error {
	for i := 0; i*blockSize < len(data); i++ {
		if err := c.write(lba+uint64(i), data[i*blockSize:(i+1)*blockSize], d); err != nil {
			return err
		}
	}
	return nil
}

func (c *conn) close() {
	for _, nc := range []net.Conn{c.io, c.admin} {
		if nc != nil {
			_ = nc.Close()
		}
	}
}
