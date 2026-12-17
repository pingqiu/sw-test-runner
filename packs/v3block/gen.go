package v3block

// The block model of the random run (runner spec S5). The generic machine
// (package randomrun: seed, time-weighted choice, negative share, name pool,
// coverage, fault schedule, run and replay loops) calls this model through
// randomrun.Model: a small lifecycle shadow of the volumes, the precondition
// of each operation on it, the negatives possible in each state, the effect
// of each outcome, and the coverage cells. The model never judges: the
// checkers judge the history alone. Where the shadow and the product
// disagree, C0's "refusal not expected" (or "declared refusal answered ok")
// shows it.
//
// One operation at a time, across several volumes on one host (two holder
// hosts for a move). A NEGATIVE operation is one the operator pages say must
// be refused, issued with expect=refused. Names come from the pool; each is
// used once (a deleted, delete-reserved or restore-bound name is burnt).
//
// The weights, costs and refusal limits (each with its page line) are data:
// product/operations.json.

import (
	_ "embed"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/declared"
	"github.com/pingqiu/sw-test-runner/randomrun"
)

// GenVersion is recorded in the history's first record; a replay of another
// version is refused. m1-gen/2: the shadow follows the documented refusals
// (reserved and bound names, no attach on an earlier local root or after a
// stop, no ordinary delete of a serving volume), proposes the negatives the
// typed actions can answer, and names every read's lbas. m1-gen/3: a restore
// from a target's snapshot and a release of a target are negatives only while
// the target still names a source chunk. m1-gen/4: an attach or stop
// answered unknown leaves its volume unsettled until a settled record places
// it, and a volume a healthy record lists not serving gets no reads or writes.
//
// m1-gen/5 (host run 4): forced operations (recorded "forced" in gen_step,
// outside the budget): the dirty lbas read back before a stop or move, the
// content read after an attach on a new host, a restore target's inherited
// lbas read first, a pair window before a source or target leaves, the
// lease horizon learnt from observations, and a coverage tail before the
// sweep; a negative is observed on every volume it names.
//
// m1-gen/6: the source-delete negative carries retry_horizon. m1-gen/7
// (host runs 5 and M2-2): the pair window writes across, and a volume whose
// holder the runner killed is offered nothing until it serves again.
// m1-gen/8 (host runs 6): every restore pair gets its window: the target's
// first attach is forced, neither side leaves before the window, a lost
// side is noted in coverage. m1-gen/9: a volume out of the run is observed
// at the end, and read if it still serves. m1-gen/10: C3 by construction:
// each restore pair's two directions (a write on one side read back on the
// other at the same block) are forced steps whose result the model judges
// as C3 does; a direction not exercised (an unknown write, a failed read, a
// masking write) is forced again, a killed, fenced or unsettled side is
// waited for instead of dropping the pair, and the source-to-target
// direction runs as soon as both sides serve. m1-gen/11: every
// snapshot_delete's volume is observed right before it (ObserveBefore), so
// an unknown delete has a clean observation before it to be placed by.
// m1-gen/12: fresh names (GenConfig.Spares): whenever a name leaves the run
// for good (deleted, reserved, bound or unknown) the next spare comes in,
// so the names in play stay at the pool's size while a spare is left;
// with spares, "create a deleted name" is offered on the pool's size of
// names deleted last; the header records the spares. A run without spares
// proposes what m1-gen/11 did. m1-gen/13: restore dependents (the
// RestoreTarget model's AddDep, OpTomb, OpRelease): a restore target's
// delete leaves its source's dependent pending, the release of the target
// from the source is owed at once (forced "release"), and until it
// answers ok neither the source nor that snapshot is deleted (and the
// source is not moved). m1-gen/14: every proposal carries its expected
// outcome row (expect_row, product/expectations.json; expect_rows.go), the
// expect param derived from it. m1-gen/15: the snapshot delete proposed
// right after an ok snapshot delete on the same volume carries the
// pending-intent row (snapdel.intent_pending), and its busy answer
// (unknown) on the operation path (a version-1 HEAD seen) is re-issued
// forced ("intent-retry") at once, up to the row's bound, instead of
// taking the volume out. m1-gen/16: a snapshot delete answered with a
// typed busy code (layout_busy, queue_full) on the operation path keeps its
// volume in the run, the name live, ordinary or pending-intent (after the
// pending-intent bound, no more re-issues), instead of taking it out.
// m1-gen/17: a seen lease lapse counts only from an observation after the
// latest master restart (master_answering clears every sighting: the restart
// re-arms the lease) and once the run's clock-skew margin has passed since
// it on the runner's monotonic clock (leaseSettle).
// m1-gen/18: the coverage tail owes a restore from a kept snapshot and a stop
// when the run answered none ok, and waits out the skew margin before its
// delete of a stopped volume (tailCover, tailLeaseLooks).
// m1-gen/19: a typed busy snapshot delete that keeps its volume owes an
// observation of it first (forced "busy-observe"), before any other operation
// on that volume (observeAfterBusy, awaiting).
// m1-gen/20: the lease-lapse margin comes from the config
// (WorkspaceMaxClockSkew); the tail reads a volume's written blocks before its
// coverage stop.
// m1-gen/21: a lease lapse counts 1.5 x skew + 2 s after its first expired
// sighting.
// m1-gen/22: a move resets the volume's lapse as a stop does: a moved
// volume's delete waits for its lease seen expired by the same rule, and Due
// observes it.
// m1-gen/23: a window's stop or move first reads back what its volume was
// written after the window's read-back was planned (readBackFirst).
// m1-gen/24: TM: a moved volume is started at once (forced move-start).
const GenVersion = "m1-gen/24"

// GenVersionFaults is the generator version recorded in the header when a
// fault schedule is active; a run without faults keeps GenVersion, so an M1
// history replays as before. m2-gen/2: as m1-gen/3. m2-gen/3: no ordinary
// kill of the master; it also learns as m1-gen/4.
// m2-gen/4: as m1-gen/5. m2-gen/5: as m1-gen/6. m2-gen/6: a master outage
// with nothing serving is skipped. m2-gen/7: as m1-gen/7. m2-gen/8: as
// m1-gen/8. m2-gen/9: as m1-gen/9. m2-gen/10: the schedule kills the fault
// processes in turn, the first of each forced (randomrun.NewFaultSchedule),
// so every listed process is reached by construction; with fault_during and
// fault_store, the in-operation faults (randomrun inop.go): a holder kill
// timed into a write and into a snapshot, a store pause around a snapshot,
// each with its target operation forced (TargetOp), and the follow-ups of
// the store pause (AfterStorePause). m2-gen/11: as m1-gen/10. m2-gen/12: as
// m1-gen/11. m2-gen/13: as m1-gen/12 (the fault schedule is drawn as
// before: a spare draws nothing). m2-gen/14: as m1-gen/13. m2-gen/15: as
// m1-gen/14. m2-gen/16: as m1-gen/15. m2-gen/17: as m1-gen/16. m2-gen/18:
// as m1-gen/17.
// m2-gen/19: as m1-gen/18.
// m2-gen/20: as m1-gen/19.
// m2-gen/21: as m1-gen/20.
// m2-gen/22: as m1-gen/21.
// m2-gen/23: as m1-gen/22.
// m2-gen/24: as m1-gen/23 (a master outage's write between the release
// probe's read-back and its stop is read back); and a healthy point is one
// C6 counts (randomrun: no invocation open at its record), so a store
// pause's unknown is placed before its follow-ups change the volume.
// m2-gen/25: as m1-gen/24.
const GenVersionFaults = "m2-gen/25"

//go:embed product/operations.json
var operationsJSON []byte

// genTable is the block's operations table.
var genTable = mustOperations(operationsJSON)

func mustOperations(b []byte) randomrun.Operations {
	t, err := randomrun.ParseOperations(b)
	if err != nil {
		panic("v3block: product/operations.json: " + err.Error())
	}
	return t
}

// genLimit is a documented limit the generator probes (by its id); a limit
// the table lists as not proposed is never one.
func genLimit(id string) randomrun.Limit {
	l, ok := genTable.Limit(id)
	if !ok || !l.IsProposed() {
		panic("v3block: product/operations.json has no proposed limit " + id)
	}
	return l
}

// DefaultWeights are shares of run time per operation (operations.json).
var DefaultWeights = genTable.DefaultWeights()

// OpCost is an operation's rough duration in seconds on one host
// (operations.json).
var OpCost = genTable.Costs()

// MaxSnapshots is the per-volume snapshot limit (the "eleventh snapshot"
// limit's value: HEAD names at most this many snapshots). Without a
// retention policy an eleventh is refused, snapshot_limit, and nothing
// changes (outcomes.json; row neg.eleventh_snapshot); with retention an
// eleventh can succeed by pruning the oldest. The generator's pool volumes
// have no retention policy, so for every volume it proposes an eleventh on,
// the refusal is the rule.
var MaxSnapshots = genLimit("eleventh_snapshot").Value

// Volume lifecycle states of the generator's shadow.
const (
	stUnborn   = "unborn"   // a pool name not yet created
	stCreated  = "created"  // created (or a restore target), no holder serving
	stServing  = "serving"  // attached: a holder serves it
	stStopped  = "stopped"  // its holder was stopped: HEAD is sealed for its epoch
	stMoved    = "moved"    // moved to the other host, not yet attached there
	stDeleted  = "deleted"  // deleted: the name is burnt
	stReserved = "reserved" // a delete was admitted (the name reserved) and then refused: never serves again, the name is burnt
	stBound    = "bound"    // a pool name bound by a refused restore: never created, the name is burnt
	stUnknown  = "unknown"  // an outcome the runner could not decide: no further op on it
	// unsettled: an attach or stop answered unknown; offered nothing but
	// observation until a "settled" record places it (held: serving again;
	// not_held: stopped).
	stUnsettled = "unsettled"
)

// The limits a negative operation probes: each is a refusal an operator page
// documents; the names and page lines are in product/operations.json (VL
// volume-lifecycle.md, SD standalone-deployment.md, OG operator-guide.md, all
// under docs/, in the comments below).
//
// The documented refusals NOT proposed (every attach refusal, and a restore
// into a deleted name: the typed action cannot answer them refused) are rows
// of the same table with proposed false and why. The shadow still keeps
// Ordinary from proposing those attaches.
var (
	limCreateDeleted   = genLimit("create_deleted").Name            // VL:201-204
	limDeleteAttached  = genLimit("delete_attached").Name           // VL:409-411, VL:527
	limDeleteSource    = genLimit("delete_source").Name             // VL:413-415, SD:653; side effect OG:193-196
	limDeleteSnapDep   = genLimit("delete_snapshot_dependent").Name // SD:692
	limEleventhSnap    = genLimit("eleventh_snapshot").Name         // design page only: docs/design/invariants.md:1092
	limRestoreExisting = genLimit("restore_existing").Name          // VL:88-90, SD:672
	limRestoreTarget   = genLimit("restore_from_target").Name       // SD:965, SD:973 (refused: nothing changes, the target name stays free)
	limReleaseLive     = genLimit("release_live").Name              // SD:696
)

// placementHost is the holder host every volume of the run's cluster spec is
// placed on: its first host (the spec's placements name v.Hosts[0]; ops.go,
// volset.go). A move takes a volume to the other one.
const placementHost = 0

// free says no restore target depends on v: none live (targets), none
// whose delete may have left its dependent (pending). The product refuses
// a volume's delete while a snapshot of it has a dependent
// (snapshot_has_dependents; RestoreTarget.AddDep).
func (m *blockModel) free(v *genVol) bool {
	return len(v.targets) == 0 && len(m.depPending[v.name]) == 0
}

// snapFree says no restore target depends on snapshot s of v, live or
// pending its release.
func (m *blockModel) snapFree(v *genVol, s string) bool {
	if v.targets[s] != "" {
		return false
	}
	for _, sn := range m.depPending[v.name] {
		if sn == s {
			return false
		}
	}
	return true
}

// burnt says a name can never be created or restored into again.
func burnt(state string) bool {
	return state == stDeleted || state == stReserved || state == stBound
}

// GenOp is one proposed operation: the typed action (v3_op_*), the volume it
// acts on, its params (volume included) and the limit a negative probes.
type GenOp = randomrun.Op

type genVol struct {
	name     string
	state    string
	host     int               // the holder host it serves (or moved) on
	snaps    []string          // live snapshot names
	targets  map[string]string // snapshot name -> restore target volume (live)
	source   string            // for a restore target (or a bound name): its source volume
	fromSnap string            // for a restore target (or a bound name): the snapshot it was restored from
	lbas     map[int]bool      // lbas with acknowledged content (written here, or inherited by a restore target)
	snapLBAs map[string][]int  // live snapshot name -> the lbas with content when it was taken
	snapSeq  int
	// A restore target's root names the source's chunk until the target
	// rewrites that chunk and the write is committed (a read fill does not
	// re-own it); every lba here lies in one chunk. inherited: the source
	// snapshot had content, so the target's root names a source chunk.
	// rewrote: the target has had a write answered ok (or, in a fault run,
	// unknown) since its restore; snapRewrote: the same, as it stood when
	// each live snapshot was taken. While a root names a source chunk the
	// product refuses a restore from that snapshot and a release of the
	// target (layout/snapshots.go:102-107, layout/delete.go:250-257).
	inherited   bool
	rewrote     bool
	snapRewrote map[string]bool
	// held[h]: a holder on host h served this volume once, so h has a local
	// root for it. The local root is per host and the runner never moves it
	// aside, so an attach on a host that held the volume earlier is against
	// the operator rule (VL:190-192) and, once HEAD has advanced past that
	// root, refused (VL:155-160): it is never proposed.
	held [2]bool
	// unresolved counts writes with an unknown outcome not yet resolved by a
	// read at a healthy point (fault runs only): the volume stays serving and
	// writable, but is not stopped or moved until they are resolved, so the
	// resolving read finds it where the write left it.
	unresolved int
	// fenced: a healthy record listed it not serving; it is offered no reads
	// or writes until a later healthy record does not.
	fenced bool
	// dirty: lbas written (ok, or unknown in a fault run) since that lba's
	// last ok read. A stop or move would leave them unread for good (no
	// attach after a stop): they are read back first (Before).
	dirty map[int]bool
	// writes counts the writes learnt on it (any outcome): a window's stop
	// reads back what was written after its planned read-back (winNext).
	writes int
	// moved: moved since its last attach; its next attach (on the new host)
	// is followed by a read of its whole content (due).
	moved bool
	// noStart: moved in a run with GenConfig.MoveNeverStart (moveStart): no
	// attach on the new host is proposed (attach.moved never holds for it);
	// it is deleted once the lease the move issued is seen lapsed.
	noStart bool

	// killed: the run killed its holder (kill ok or unknown); offered
	// nothing but observation (no negative either: they assume a live
	// holder) until its restart answers ok (restarted) and a healthy record
	// shows it serving. Guest I/O to a dead holder holds.
	killed, restarted bool
	// inheritedLBAs: a restore target's content at its restore, read first
	// after its first attach (C2); attached: it has been attached once.
	inheritedLBAs []int
	attached      bool
	// pairDone: the restore pairs (source|target) settled: both C3
	// directions exercised or given up, or the pair lost (pairs.go).
	pairDone map[string]bool
	// leaseLapsed: the volume's latest observation shows its lease expired
	// ("lease state: expired" in the workspace part); leaseObsAt: the drawn
	// count at its last lease observation (Due observes a stopped volume
	// every leaseObserveEvery drawn operations until it lapses).
	leaseLapsed bool
	// lapseSeenMono: the runner's monotonic clock (the record's mono_ns) of
	// the first observation, since the latest master restart and since the
	// lease was last seen live, that shows the lease expired (0: none). The
	// lapse counts (leaseLapsed) only once the run's clock-skew margin has
	// passed since it (leaseSettle).
	lapseSeenMono int64
	leaseObsAt    int
	// obsServing: its latest observation shows it still serving (a granted
	// lease, HEAD neither detached nor deleted).
	obsServing bool
	// The pending delete intent (row snapdel.intent_pending): intentAt is
	// the drawn count when a snapshot delete on it last answered ok (that
	// delete left a delete intent cleaning settles later, in the volume's
	// one pending list slot); intentBusy counts the busy answers (unknown)
	// of the pending-intent delete of snapshot intentName, re-issued forced
	// ("intent-retry") until it answers ok or reaches intentBusyBound.
	intentAt   int
	intentBusy int
	intentName string
	// awaitObs: a typed busy snapshot delete kept this volume and its
	// observation (forced "busy-observe", first in the owed queue) has not
	// been learnt yet: no other operation on it is offered until then.
	awaitObs bool
	// headV1: its latest observation shows a version-1 HEAD (head_version
	// 1 or more): a snapshot delete takes the operation path, whose busy
	// answer comes after the holder's own resume (Learn, intent-retry).
	headV1 bool
}

// leaseSettle makes a seen lapse count (leaseLapsed) once lapseMarginNs has
// passed on the runner's monotonic clock since the first "lease state:
// expired" sighting of the current run of sightings. At faf420c1 the status
// prints "expired" from D - skew/2 on (the host validity is D - skew/2 - now,
// core/authority/workspace_lease_view.go:174-181; cmd/sw-block/
// workspace_show.go:55-61), and a delete is admitted from D + skew on
// (core/authority/workspace.go:485-503, format level 1), D the master's
// granted deadline: so "expired" may show 1.5 skews before the delete is
// admitted. No sighting comes before D - skew/2, so 1.5 skews later, plus a
// fixed slack for a slewed wall clock (the status computes "expired" from
// the deadline's wall value), is never before D + skew. No expiry_ns and no
// wall time are read. With no skew configured the lapse counts at its
// sighting. A master restart re-arms every lease (its start
// sets each deadline to now + TTL, core/authority/authority.go:330-336), so
// master_answering clears every sighting (Observed).
func (m *blockModel) leaseSettle() {
	for _, v := range m.vols {
		if !v.leaseLapsed && v.lapseSeenMono > 0 && (m.skewNs == 0 || m.lastMono-v.lapseSeenMono >= lapseMarginNs(m.skewNs)) {
			v.leaseLapsed = true
		}
	}
}

// lapseSlackNs: the fixed slack on top of 1.5 skews (a slewed wall clock can
// show "expired" a little early).
const lapseSlackNs = int64(2 * time.Second)

// lapseMarginNs: how long after the first expired sighting a lapse counts,
// 1.5 x skew + lapseSlackNs.
func lapseMarginNs(skewNs int64) int64 { return skewNs + skewNs/2 + lapseSlackNs }

// leaseObserveEvery is how many drawn operations apart a stopped volume
// whose lease is not seen expired is observed (Due).
const leaseObserveEvery = 10

// blockModel is the block product's randomrun.Model. Its zero value is a
// Driver (replay needs no state).
type blockModel struct {
	// elapsed, plan: the run's clock and planned duration (Clock; nil and 0
	// without a plan); late: RG's late window kept by them (gen_late.go).
	elapsed   func() time.Duration
	plan      time.Duration
	lateNoted bool
	late      lateState
	// coverRestored, coverStopped: an ordinary restore, an ordinary stop
	// answered ok in this run (the tail owes one of each otherwise).
	coverRestored, coverStopped bool
	// lastMono: the latest record's mono_ns the model read; skewNs: the run
	// header's workspace_max_clock_skew_ns (0 until read: no margin, a sighting
	// counts at once, as before the rule).
	lastMono, skewNs int64
	blocks           int // lbas 0..blocks-1 are used for writes and reads
	faulty           bool
	// cutVols are the volumes on the cut host (the run plan's cut_volumes);
	// cutOpen: a network cut of that host is open now (FaultRan). While it
	// is, those volumes take only writes (fence probes): no read, no other
	// operation, no negative (cutBlocks).
	cutVols map[string]bool
	cutOpen bool
	// cutProbed: the blocks the open cut's fence probes wrote, by volume
	// (reset when a cut opens): each probe of a cut writes another block,
	// so every unknown probe stays resolvable by a read after the heal.
	cutProbed map[string]map[int]bool
	// cutOpened: a cut volume's attach was answered (the opening is over).
	cutOpened bool
	vols      map[string]*genVol
	order     []string // pool order
	drawn     int      // drawn (not forced) operations learnt
	tail      tailState
	due       []GenOp  // forced operations owed, in order (Due)
	notes     []string // coverage notes (Notes)
	// pairReady: the drawn count when both sides of a pending pair first
	// served.
	pairReady map[string]int
	// C3 by construction (pairs.go): the learnt operations' clock, each
	// volume's latest write per lba since it was learnt, each pair's state
	// and the forced windows of its directions.
	clock int
	lastW map[string]map[int]wrote
	c3    map[string]*c3Pair
	wins  []*pairWin
	hold  holdCost
	// asideChosen: the run's pair for the release probe is chosen (setAside).
	asideChosen bool
	// Fresh names (GenConfig.Spares; refill): the spares in the order they
	// are taken, how many are taken, the pool's size (the names in play
	// never fall below it while a spare is left), and the names out of the
	// run for good (gone) and those deleted, each in the order the model
	// learnt it. slots[k] is pool slot k's occupant: pool name k at the
	// start, then each spare that took the slot; announced holds the
	// gen_slot records owed (Announce).
	spares    []string
	nextSpare int
	poolSize  int
	gone      map[string]bool
	deleted   []string
	slots     []string
	announced []randomrun.Announcement

	// depPending: the restore dependents a deleted target may have left on its
	// source (source -> target -> snapshot), until the release answers ok
	// (RestoreTarget.OpRelease). The product's delete of a target
	// (RestoreTarget.OpTomb) releases a source only while the target's
	// roots still name its chunks (chunkstore DeleteVolume: foreignOwners),
	// which the shadow cannot be sure of: the source's delete, and the
	// delete of that snapshot, wait for the release.
	depPending map[string]map[string]string

	// The store's capacity (storeCapacity): the floor of its filesystem's
	// free GiB, and the reason the run stops ("" while it goes on).
	storeFloor      float64
	storeStop       string
	storeUnread     int // store samples not read in a row
	storeUnreadStop int // that many stop the run (0: never)
	// storeMaster, storeDir: the run's store, which a sample must name.
	storeMaster, storeDir string

	// moveNeverStart: GenConfig.MoveNeverStart (moveStart).
	moveNeverStart bool

	// answerCode is the typed code (result.code) of operation opno's own
	// answer, verb on volume, in the run's history ("" when none, or no
	// history): set by v3_gen_run (lastAnswerCode). Learn reads it only for
	// a pending-intent snapshot delete answered unknown.
	answerCode func(opno int, verb, volume string) string
}

// pairDelay is how many drawn operations the target -> source window waits
// once both sides serve (the source -> target window does not wait).
const pairDelay = 10

// tailState is where the coverage tail stands (Tail).
type tailState struct {
	stage    int
	observe  []string // volumes to observe next
	deleted  []string // volumes the tail deleted
	stoppedC string   // the stopped candidate observed for its lease
	// looks: the tail's lease observations of stoppedC while its sighting
	// waits out the skew margin (tailLeaseLooks at most).
	looks int
	// cover: the coverage steps (one restore, one stop) the run still owes
	// C2/C3 and C7, once each: 0 to do, 1 snapshot taken for the restore, 2 done.
	coverRestore, coverStop int
	coverStopVol            string // the volume the coverage stop reads, then stops
	// The volumes out of the run (unknown) with acknowledged content: each
	// observed, and read when that observation shows it still serving.
	outInit  bool
	outVols  []string
	outCheck string
	outReads []GenOp
}

var _ randomrun.Model = (*blockModel)(nil)

func (m *blockModel) Operations() randomrun.Operations { return genTable }

func (m *blockModel) Begin(pool []string, faults bool) error {
	if m.blocks <= 0 {
		return fmt.Errorf("blocks are required")
	}
	m.faulty, m.vols, m.order, m.pairReady = faults, map[string]*genVol{}, nil, map[string]int{}
	m.clock, m.lastW, m.c3, m.wins = 0, map[string]map[int]wrote{}, map[string]*c3Pair{}, nil
	m.nextSpare, m.poolSize, m.gone, m.deleted = 0, len(pool), map[string]bool{}, nil
	m.depPending = map[string]map[string]string{}
	m.slots, m.announced = slices.Clone(pool), nil
	for k, n := range pool {
		m.addName(n)
		if len(m.spares) > 0 {
			m.announced = append(m.announced, slotRecord(k, n, "", ""))
		}
	}
	seen := map[string]bool{}
	for _, n := range m.spares {
		if !spareRe.MatchString(n) || m.vols[n] != nil || seen[n] {
			return fmt.Errorf("spare %q: not a volume name, repeated, or a pool name", n)
		}
		seen[n] = true
	}
	return nil
}

// spareRe is a volume name as the cluster spec takes it (specVolumes).
var spareRe = regexp.MustCompile(`^[a-z][a-z0-9-]{0,30}$`)

// addName brings name n into play, unborn, last in the order.
func (m *blockModel) addName(n string) {
	m.vols[n] = &genVol{name: n, state: stUnborn, targets: map[string]string{}, lbas: map[int]bool{}, snapLBAs: map[string][]int{},
		snapRewrote: map[string]bool{}, dirty: map[int]bool{}, pairDone: map[string]bool{}}
	m.order = append(m.order, n)
}

// outForGood: a name the run will never offer an operation again: burnt
// (a committed delete is a permanent tombstone in the product,
// core/lifecycle/deletion_reservations.go:22-23; a reserved or bound name
// is never created either) or unknown (the shadow cannot say what it is).
func outForGood(state string) bool { return burnt(state) || state == stUnknown }

// refill keeps the names in play at the pool's size with fresh names: each
// name newly out of the run for good is noted (and, deleted, kept in the
// deleted order), and each pool slot whose occupant is out of the run for
// good takes the next spare, in slot order, while one is left: the spare
// comes in unborn, last in the order (so a spare's place in the order is
// its place in the cluster spec, which lists the pool, then the spares),
// and a gen_slot record is owed. It runs after every learning (Learn,
// Observed, FaultRan); it draws nothing from the run's random stream, so
// the fault schedule and every proposal before the first name leaves are
// those of a run without spares. Without spares it does nothing: such a
// run is the run as before.
func (m *blockModel) refill() {
	if len(m.spares) == 0 {
		return
	}
	for _, n := range m.order {
		if v := m.vols[n]; outForGood(v.state) && !m.gone[n] {
			m.gone[n] = true
			if v.state == stDeleted {
				m.deleted = append(m.deleted, n)
			}
		}
	}
	for k, occ := range m.slots {
		if m.nextSpare >= len(m.spares) {
			break
		}
		if v := m.vols[occ]; outForGood(v.state) {
			n := m.spares[m.nextSpare]
			m.nextSpare++
			m.addName(n)
			m.slots[k] = n
			m.announced = append(m.announced, slotRecord(k, n, occ, v.state))
		}
	}
}

// slotRecord is a gen_slot record: pool slot k is held by name from this
// record on; replaces and its state name the occupant it took over from
// (none at the run's start, when each pool name holds its own slot). The
// resource sampler follows each slot's occupant by these records.
func slotRecord(k int, name, replaces, state string) randomrun.Announcement {
	r := map[string]any{"slot": k, "name": name}
	if replaces != "" {
		r["replaces"], r["replaced_state"] = replaces, state
	}
	return randomrun.Announcement{Verb: "gen_slot", Result: r}
}

// Announce drains the gen_slot records owed (randomrun.Announcer): one per
// pool name at the start of a run with spares, then one each time a spare
// takes a slot.
func (m *blockModel) Announce() []randomrun.Announcement {
	out := m.announced
	m.announced = nil
	return out
}

var _ randomrun.Announcer = (*blockModel)(nil)

// probeDeleted: "create a deleted name" is offered on deleted name n. With
// spares, only on the pool's size of names deleted last: the names deleted
// grow with the run, and one negative per deleted name would crowd out the
// other limits; without spares (at most the pool deleted), on every one.
func (m *blockModel) probeDeleted(n string) bool {
	if len(m.spares) == 0 {
		return true
	}
	return slices.Contains(m.deleted[max(0, len(m.deleted)-m.poolSize):], n)
}

func (m *blockModel) Header(h map[string]any) {
	h["blocks"] = m.blocks
	if m.storeFloor > 0 {
		h["store_floor_disk_gib"] = m.storeFloor
	}
	if m.storeMaster != "" {
		h["store"] = map[string]any{"weed_master": m.storeMaster, "store_dir": m.storeDir}
	}
	if m.storeUnreadStop > 0 {
		h["store_unread_stop"] = m.storeUnreadStop
	}
	if len(m.spares) > 0 {
		h["spares"] = slices.Clone(m.spares)
	}
	if m.moveNeverStart {
		h["move_never_start"] = true
	}
}

func (m *blockModel) State(vol string) string { return m.vols[vol].state }

// Resolved: the volume's unknown writes were resolved by a read at a healthy point.
func (m *blockModel) Resolved(vol string) {
	if v := m.vols[vol]; v != nil {
		v.unresolved = 0
	}
}

func op(action, vol string, kv ...string) GenOp {
	p := map[string]string{"volume": vol}
	for i := 0; i+1 < len(kv); i += 2 {
		p[kv[i]] = kv[i+1]
	}
	return GenOp{Action: action, Volume: vol, Params: p}
}

// lbas picks 1..4 distinct lbas, space separated (parseLBAs' form).
func (m *blockModel) lbas(r *rand.Rand) string {
	n := 1 + r.IntN(min(4, m.blocks))
	set := map[int]bool{}
	var out []string
	for len(out) < n {
		b := r.IntN(m.blocks)
		if !set[b] {
			set[b] = true
			out = append(out, strconv.Itoa(b))
		}
	}
	return strings.Join(out, " ")
}

// readLBAs picks the lbas a read names, always explicitly (never "written":
// the handler's own written set does not know a restore target's inherited
// content): 1..4 distinct lbas with acknowledged content, or, when there are
// none, one random lba (a block never written reads zero).
func (m *blockModel) readLBAs(r *rand.Rand, v *genVol) string {
	if len(v.lbas) == 0 {
		return strconv.Itoa(r.IntN(m.blocks))
	}
	have := make([]int, 0, len(v.lbas))
	for b := range v.lbas {
		have = append(have, b)
	}
	slices.Sort(have)
	pick := r.Perm(len(have))[:1+r.IntN(min(4, len(have)))]
	slices.Sort(pick)
	out := make([]string, len(pick))
	for i, j := range pick {
		out[i] = strconv.Itoa(have[j])
	}
	return strings.Join(out, " ")
}

// sortedLBAs lists a set of lbas in order.
func sortedLBAs(set map[int]bool) []int {
	out := make([]int, 0, len(set))
	for b := range set {
		out = append(out, b)
	}
	slices.Sort(out)
	return out
}

// firstName is the first pool name (in pool order) that ok accepts, or "".
func (m *blockModel) firstName(ok func(v *genVol) bool) string {
	for _, n := range m.order {
		if ok(m.vols[n]) {
			return n
		}
	}
	return ""
}

// Ordinary lists every operation whose precondition holds on the shadow and
// that the operator pages do not say is refused.
func (m *blockModel) Ordinary(r *rand.Rand, next int) []GenOp {
	var cs []GenOp
	withheld := 0
	defer func() { m.hold.withhold(withheld) }()
	add := func(o GenOp) {
		o = m.row(o, m.ordinaryRow(o))
		if m.cutBlocks(o) || m.endsLastCutVolume(o) || m.awaiting(o) {
			withheld++
			return
		}
		// A side of a pending restore pair is not stopped, moved or deleted
		// before its pair window (C3).
		if (o.Action == "v3_op_stop" || o.Action == "v3_op_move" || o.Action == "v3_op_delete") && m.held(m.vols[o.Volume]) {
			withheld++
			return
		}
		// RG's late window (gen_late.go): only writes and reads in the run's
		// late phase; a delete before it once its volume is quiet.
		if m.lateHeld(o) {
			return
		}
		if o.Action == "v3_op_delete" && !m.quiet(o.Volume) {
			m.late.quietHeld++
			return
		}
		cs = append(cs, o)
	}
	unborn := m.firstName(func(v *genVol) bool { return v.state == stUnborn })
	if unborn != "" {
		add(op("v3_op_create", unborn))
	}
	for _, n := range m.order {
		v := m.vols[n]
		if v.killed {
			continue // its holder was killed: nothing but observation until it serves again
		}
		switch v.state {
		case stCreated:
			if !v.held[v.host] {
				add(op("v3_op_attach", n, "host", strconv.Itoa(v.host)))
			}
			if m.free(v) {
				add(op("v3_op_delete", n))
			}
		case stStopped, stReserved:
			// No attach after a stop: a sealed HEAD stays sealed for its own
			// epoch and is not re-granted (VL:336-337, VL:381); the way back is
			// a clean move to the same host, which v3_op_move cannot issue. A
			// reserved volume never serves again (OG:193-195); its delete is
			// rerun with the same request id once its dependents are gone.
			// After a stop the lease horizon refuses a delete first
			// (VL:409-411): it is proposed once an observation shows the
			// lease expired (a reserved volume is past it).
			if m.free(v) && (v.state == stReserved || v.leaseLapsed) {
				add(op("v3_op_delete", n))
			}
		case stMoved:
			// Attach only where no earlier local root lies (VL:190-192). A
			// clean move to a host that never started is deleted without a
			// seal (VL:486-494), once the lease the move issued has lapsed:
			// the master refuses it "live until" before, as after a stop
			// (core/authority/workspace.go:485-498).
			// A moved volume is started at once (forced move-start), or, with
			// MoveNeverStart, never (noStart; moveStart).
			if !v.held[v.host] && !v.noStart {
				add(op("v3_op_attach", n, "host", strconv.Itoa(v.host)))
			}
			if m.free(v) && v.leaseLapsed {
				add(op("v3_op_delete", n))
			}
		case stServing:
			if !v.fenced {
				// The set-aside target stays unwritten until its release
				// probe ran (the probe may wait for its source's lease).
				if m.probeTarget(v) {
					withheld++
				} else {
					w := op("v3_op_write", n, "lbas", m.lbas(r), "round", fmt.Sprintf("g%d", next))
					if m.cutOpen && m.cutVols[n] {
						// A fence probe: one lba no earlier probe of this cut
						// wrote, and a short I/O bound, as past the fence it
						// does not answer; its operation's deadline then fits
						// the cut's span (OpBound). With every block probed,
						// the volume takes no further probe in this cut.
						if b, ok := m.freshProbeLBA(n, strings.Fields(w.Params["lbas"])[0]); ok {
							w.Params["lbas"] = strconv.Itoa(b)
							w.Params["io_seconds"] = strconv.Itoa(cutProbeIOSeconds)
							add(w)
						}
					} else {
						add(w)
					}
				}
				add(op("v3_op_read", n, "lbas", m.readLBAs(r, v)))
			}
			if len(v.snaps) < MaxSnapshots {
				add(op("v3_op_snapshot", n, "name", fmt.Sprintf("%s-s%d", n, v.snapSeq+1)))
			}
			for _, s := range v.snaps {
				if m.snapFree(v, s) && !(v.intentBusy > 0 && s == v.intentName) {
					add(op("v3_op_snapshot_delete", n, "name", s))
					// A snapshot of a restore target names its source's chunks
					// and cannot be restored (SD:688, SD:693).
					// Not from a source set aside for the release probe: its
					// stop would end a second pair's C3 directions.
					if unborn != "" && v.source == "" {
						if m.probeSource(v) {
							m.hold.probeRestores++
						} else {
							add(op("v3_op_restore", n, "snapshot", s, "target_volume", unborn))
						}
					}
					break
				}
			}
			if v.unresolved > 0 {
				break // stays where its unknown writes left it until they are resolved
			}
			add(op("v3_op_stop", n))
			if v.source == "" && m.free(v) {
				add(op("v3_op_move", n))
			}
		}
	}
	if m.cutOpening() {
		// A net-cut run opens by bringing the pool's first cut volume to
		// serve: the creates up to it while it is unborn, then its attach
		// (NetCutOpening), so the schedule's first cut finds a volume to
		// probe.
		first := m.firstName(func(v *genVol) bool { return m.cutVols[v.name] })
		unborn := m.vols[first].state == stUnborn
		var opening []GenOp
		for _, o := range cs {
			if (unborn && o.Action == "v3_op_create") || (!unborn && o.Action == "v3_op_attach" && o.Volume == first) {
				opening = append(opening, o)
			} else {
				withheld++
			}
		}
		if len(opening) > 0 {
			return opening
		}
	}
	if m.probesOnly() {
		// Inside a cut, only the fence probes: every other operation waits,
		// also when no probe is left (every block of the cut volumes probed
		// in this cut). The empty list draws nothing: a drawn operation is
		// dispatched at once (only queued ones are withheld), so falling
		// back to every candidate would run other operations in the cut.
		// The run then ends (pool exhausted), and its finish uncuts.
		var probes []GenOp
		for _, o := range cs {
			if m.FenceProbe(o) {
				probes = append(probes, o)
			} else {
				withheld++
			}
		}
		return probes
	}
	return m.lateFocus(cs) // RG's late phase: the kept volume furthest behind its quota (gen_late.go)
}

// Negatives lists operations that must be refused now, each tagged with the
// limit it probes; they carry their row, and expect=refused from it. Each is proposed only where no
// other documented refusal would answer first, so the limit names the cause.
func (m *blockModel) Negatives() []GenOp {
	if m.probesOnly() || m.cutOpening() {
		return nil // only fence probes run inside a cut; nothing else in a net-cut run's opening
	}
	if m.lateNegatives() {
		return nil // RG's settle hour and late window: no negative (gen_late.go)
	}
	var cs []GenOp
	withheld := 0 // held candidates, counted once per enumeration
	defer func() { m.hold.withhold(withheld) }()
	add := func(o GenOp, limit string) {
		o = m.row(o, negativeRow(limit))
		o.Negative = limit
		if m.cutBlocks(o) || m.awaiting(o) {
			withheld++
			return
		}
		cs = append(cs, o)
	}
	unborn := m.firstName(func(v *genVol) bool { return v.state == stUnborn })
	for _, n := range m.order {
		v := m.vols[n]
		if v.state == stUnknown || v.killed {
			continue
		}
		switch v.state {
		case stDeleted:
			if m.probeDeleted(n) {
				add(op("v3_op_create", n), limCreateDeleted)
			}
		case stServing:
			add(op("v3_op_delete", n), limDeleteAttached)
			// Answered unknown (the actions cannot prove it changed
			// nothing), it takes its volume out of the run: not on a side of
			// a pending restore pair, whose C3 directions it would end.
			if len(v.snaps) >= MaxSnapshots && !oldPairs && m.held(v) {
				withheld++
			} else if len(v.snaps) >= MaxSnapshots {
				add(op("v3_op_snapshot", n, "name", fmt.Sprintf("%s-s%d", n, v.snapSeq+1)), limEleventhSnap)
			}
			if len(v.snaps) > 0 {
				s := v.snaps[0]
				if v.source != "" {
					// Only a snapshot taken before the target's first write still
					// names a source chunk, and only if it inherited one.
					s = ""
					for _, x := range v.snaps {
						if v.inherited && !v.snapRewrote[x] {
							s = x
							break
						}
					}
				}
				if v.source == "" {
					// Into a name that exists, not this restore's own replay
					// (target_exists).
					if t := m.firstName(func(t *genVol) bool {
						return t.name != n && (t.state == stCreated || t.state == stServing || t.state == stStopped ||
							t.state == stMoved || t.state == stBound) && !(t.source == n && t.fromSnap == s)
					}); t != "" {
						add(op("v3_op_restore", n, "snapshot", s, "target_volume", t), limRestoreExisting)
					}
				} else if unborn != "" && s != "" {
					add(op("v3_op_restore", n, "snapshot", s, "target_volume", unborn), limRestoreTarget)
				}
			}
		case stStopped:
			// Within the lease horizon the horizon refuses first, not this
			// limit: probed only once an observation shows the lease expired.
			// retry_horizon: the declared delete retries while the answer is
			// the lease-horizon refusal before persistence (a plain refusal,
			// nothing changed) and returns the first other answer, the one
			// judged against this limit. Never on "delete while attached",
			// whose expected refusal is the horizon itself.
			if len(v.targets) > 0 && v.leaseLapsed {
				add(op("v3_op_delete", n, "retry_horizon", "true"), limDeleteSource)
			}
		}
		// Snapshots with a live restore target: their delete is refused, through
		// the holder while it serves, store direct otherwise; a live target is
		// not released while it names a source chunk (it inherited one and has
		// not written since its restore).
		// The snapshot delete is declared answered unknown (outcomes.json:
		// snapshot_has_dependents, layout_refused), and an unknown answer takes
		// its volume out of the run: withheld while the source is on a side of
		// a pending restore pair (until both its C3 directions are exercised
		// or given up; the release probe's stopped source included, whose
		// release it would otherwise never let issue), and offered again once
		// the pair is settled, so the refusal keeps its coverage.
		if v.state == stServing || v.state == stStopped || v.state == stReserved {
			hold := !oldPairs && (m.held(v) || m.probeSource(v))
			for s, t := range v.targets {
				if hold {
					withheld++
				} else {
					add(op("v3_op_snapshot_delete", n, "name", s), limDeleteSnapDep)
				}
				tv := m.vols[t]
				if ts := tv.state; (ts == stCreated || ts == stServing || ts == stStopped) && tv.inherited && !tv.rewrote {
					add(op("v3_op_release", n, "target_volume", t), limReleaseLive)
				}
			}
		}
	}
	// Candidates came partly from map iteration: order them on a key that
	// identifies each one, so the same seed always picks the same operation.
	key := func(o GenOp) string {
		p := o.Params
		return strings.Join([]string{o.Action, o.Volume, o.Negative, p["name"], p["snapshot"], p["target_volume"]}, "|")
	}
	slices.SortFunc(cs, func(a, b GenOp) int { return strings.Compare(key(a), key(b)) })
	return cs
}

// Learn applies an operation's outcome (ok, refused, unknown) to the shadow.
// A refused ordinary operation changes nothing (C0 reports it as unexpected).
// A refused negative changes nothing either. Two negatives have a documented
// side effect, and the typed action answers them unknown, since its code
// cannot prove nothing persisted; for these two the shadow applies the
// documented effect instead of taking the volume out:
//   - a source delete refused for a snapshot dependent (snapshot_has_dependents,
//     answered unknown) has committed its reservation first: the volume is
//     reserved (OG:193-195). Answered refused (not_admitted before
//     persistence: the lease horizon has not passed) it reserved nothing.
//   - a restore from a snapshot of a restore target answered unknown may
//     have left the target's pending record: the name bound; the source is
//     unchanged. Answered refused (restore_source_not_own) it changed nothing:
//     the target name stays free (SD:973 at the pin).
//
// Any other unknown outcome, and a negative answered ok, take the volumes out
// of the run: the shadow cannot say what changed.
//
// In a fault run an unknown write is different: a write never changes the
// lifecycle state, so the volume stays serving, its lbas count as having
// content (a read may name them), and the write is counted unresolved until a
// read at a healthy point resolves it.
func (m *blockModel) Learn(o GenOp, outcome string) {
	defer m.refill()
	m.lateLearn(o, outcome)
	v := m.vols[o.Volume]
	if o.Action == "v3_op_attach" && m.cutVols[o.Volume] {
		m.cutOpened = true // the opening's attach answered, whatever its outcome (cutOpening)
	}
	m.c3Learn(o, outcome)
	if o.Forced == "pair" || o.Forced == "probe" {
		m.winLearnt(o)
	}
	if o.Forced != "" {
		// learnt, whatever its outcome: no longer due
		if i := slices.IndexFunc(m.due, func(d GenOp) bool { return sameOp(d, o) }); i >= 0 {
			m.due = slices.Delete(m.due, i, i+1)
		}
	}
	if o.Forced == "" {
		m.drawn++
	}
	if o.Action == "v3_op_observe" && v != nil {
		v.awaitObs = false
	}
	if o.Action == "v3_op_write" && o.Negative == "" && v != nil {
		v.writes++
	}
	if o.Forced == "lease" && v != nil {
		v.leaseObsAt = m.drawn
	}
	if o.Action == "v3_op_read" && outcome == "ok" && v != nil {
		for _, f := range strings.Fields(o.Params["lbas"]) {
			if b, err := strconv.Atoi(f); err == nil {
				delete(v.dirty, b)
			}
		}
	}
	if o.Action == "v3_op_write" && m.cutOpen && m.cutVols[o.Volume] && o.Params["io_seconds"] != "" {
		// A fence probe ran, whatever its outcome: its block is this cut's.
		if m.cutProbed == nil {
			m.cutProbed = map[string]map[int]bool{}
		}
		if m.cutProbed[o.Volume] == nil {
			m.cutProbed[o.Volume] = map[int]bool{}
		}
		for _, f := range strings.Fields(o.Params["lbas"]) {
			if b, err := strconv.Atoi(f); err == nil {
				m.cutProbed[o.Volume][b] = true
			}
		}
	}
	if outcome == "unknown" && o.Action == "v3_op_read" {
		return // a read changes nothing, whatever its outcome
	}
	if outcome == "unknown" && o.Action == "v3_op_write" && m.faulty && o.Negative == "" {
		for _, f := range strings.Fields(o.Params["lbas"]) {
			if n, err := strconv.Atoi(f); err == nil {
				v.lbas[n] = true
				v.dirty[n] = true
			}
		}
		v.unresolved++
		v.rewrote = true // it may have persisted: the target may no longer name the source
		return
	}
	if outcome == tr.OutcomeRefused || outcome == tr.OutcomeRefusedEffect || outcome == tr.OutcomeUnknown {
		switch o.Negative {
		case limDeleteSource:
			// refused_effect: the documented effect, the reservation committed
			// (OG:193-196). While the outcome map has no page-pinned row for it
			// the answer stays unknown, and unknown applies the same effect.
			if outcome == tr.OutcomeRefusedEffect || outcome == tr.OutcomeUnknown {
				v.state = stReserved
			}
			return
		case limRestoreTarget:
			if outcome == tr.OutcomeUnknown {
				t := m.vols[o.Params["target_volume"]]
				t.state, t.source, t.fromSnap = stBound, o.Volume, o.Params["snapshot"]
			}
			return
		}
	}
	if o.Action == "v3_op_release" && o.Negative == "" {
		// The release of a deleted target from its source's dependents
		// (RestoreTarget.OpRelease) changes only those dependents: answered
		// ok the dependent is gone; any other answer leaves it pending (the
		// source's delete waits for it, over-protecting).
		if outcome == tr.OutcomeOK {
			delete(m.depPending[o.Volume], o.Params["target_volume"])
		}
		return
	}
	if outcome == tr.OutcomeRefusedEffect {
		// A refusal with an effect the shadow does not model: it cannot say
		// what changed, so the volumes leave the run, as for unknown.
		v.state = stUnknown
		if t := o.Params["target_volume"]; t != "" {
			m.vols[t].state = stUnknown
		}
		return
	}
	// An attach or stop answered unknown: its volume's intended state is
	// unsettled until a settled record places it (Observed).
	if outcome == "unknown" && o.Negative == "" && (o.Action == "v3_op_attach" || o.Action == "v3_op_stop") {
		v.state = stUnsettled
		return
	}
	if outcome == "unknown" && o.Negative == "" && o.Params[declared.ExpectRowParam] == "snapdel.intent_pending" && v.headV1 && m.busyAnswer(o) {
		// The second delete while the first one's intent may be pending: a
		// busy answer (the completion's typed code layout_busy or
		// queue_full: retryable, nothing dropped) is re-issued forced, the
		// same delete, at once, until it answers ok, within the runner's
		// retry budget (intentBusyBound); after the budget's last busy
		// answer nothing more is re-issued and the volume stays in the run
		// (a typed busy answer took no effect: below). No
		// wait between: on the operation path (a version-1 HEAD,
		// core/host/volume/chunk_control.go:1133-1137) the holder resumes
		// the same operation for holderDeleteResume, 30 s (:1213), kicking
		// maintenance every 100 ms (:1150-1185), and the re-issue is itself
		// the next kick. On a version-0 HEAD (the
		// v10 path: delete by name, no resumed operation) or with no HEAD
		// version seen, a busy answer spans no such cleaning: the volume
		// leaves the run. Any other unknown (a fault hit, a transport
		// failure) may have interrupted the delete, whose resume is not
		// modelled: the volume leaves the run.
		v.intentBusy++
		v.intentName = o.Params["name"]
		if v.intentBusy < intentBusyBound {
			m.due = append(m.due, forced(op("v3_op_snapshot_delete", o.Volume, "name", o.Params["name"]), "intent-retry"))
			return
		}
		v.intentBusy, v.intentName = 0, ""
		// The bound ends the re-issues; the volume stays when the answer's
		// rows declare it took no effect, as below.
		if m.busyPlaced(o) {
			m.observeAfterBusy(v)
			return
		}
	}
	if outcome == "unknown" && o.Negative == "" && o.Action == "v3_op_snapshot_delete" && v.headV1 && m.busyPlaced(o) {
		// An ordinary snapshot delete answered busy with a code whose
		// outcome rows declare placement first_observation (layout_busy;
		// queue_full declares none) on the operation path took no effect:
		// its operation id is fresh and never sent again, nothing else runs
		// it (outcomes.json's first_observation rows; C6 places it 'did
		// not' by the next observation), and after a holder restart the
		// product keeps deletes busy for up to one maintenance interval,
		// retryable, no loss (core/frontend/durable/provider_chunk.go
		// :1196-1198, :1422-1437 at product faf420c1). The volume stays in
		// the run with the name live, so a later proposal deletes it again;
		// taking it out left the name never deleted (V2's stuck intent).
		m.observeAfterBusy(v)
		return
	}
	if outcome == "unknown" || (outcome == "ok" && o.Negative != "") {
		v.state = stUnknown
		if t := o.Params["target_volume"]; t != "" {
			m.vols[t].state = stUnknown
		}
		return
	}
	if o.Negative != "" {
		return
	}
	if outcome != "ok" {
		return
	}
	switch o.Action {
	case "v3_op_create":
		v.state = stCreated
	case "v3_op_attach":
		v.state, v.fenced, v.leaseLapsed, v.lapseSeenMono = stServing, false, false, 0 // a new holder and lease
		v.held[v.host] = true
		if v.source != "" && !v.attached && len(v.inheritedLBAs) > 0 {
			// C2: a restore target's first reads are its inherited lbas,
			// before anything writes them.
			m.due = append(m.due, m.readsOf(v, v.inheritedLBAs, "inherited")...)
		}
		v.attached = true
		if v.moved {
			// The move's own data check: every acknowledged lba read once on
			// the new host.
			v.moved = false
			m.due = append(m.due, m.readsOf(v, sortedLBAs(v.lbas), "attach-check")...)
		}
	case "v3_op_write":
		for _, f := range strings.Fields(o.Params["lbas"]) {
			if b, err := strconv.Atoi(f); err == nil {
				v.lbas[b] = true
				v.dirty[b] = true
			}
		}
		v.rewrote = true
	case "v3_op_snapshot":
		v.snapSeq++
		v.snaps = append(v.snaps, o.Params["name"])
		v.snapLBAs[o.Params["name"]] = sortedLBAs(v.lbas)
		v.snapRewrote[o.Params["name"]] = v.rewrote
	case "v3_op_snapshot_delete":
		v.snaps = slices.DeleteFunc(v.snaps, func(s string) bool { return s == o.Params["name"] })
		delete(v.snapLBAs, o.Params["name"])
		delete(v.snapRewrote, o.Params["name"])
		v.intentAt, v.intentBusy, v.intentName = m.drawn, 0, ""
	case "v3_op_restore":
		// The target's content is the source's at the snapshot.
		t := m.vols[o.Params["target_volume"]]
		// A restore target serves where its own placement says, as any volume
		// (SD:664-672), not on its source's current host.
		t.state, t.source, t.fromSnap, t.host = stCreated, o.Volume, o.Params["snapshot"], placementHost
		for _, b := range v.snapLBAs[o.Params["snapshot"]] {
			t.lbas[b] = true
		}
		t.inherited, t.rewrote = len(v.snapLBAs[o.Params["snapshot"]]) > 0, false
		t.inheritedLBAs = slices.Clone(v.snapLBAs[o.Params["snapshot"]])
		// The target's first attach, forced soon, while the source serves.
		m.due = append(m.due, forced(op("v3_op_attach", t.name, "host", strconv.Itoa(placementHost)), "pair-attach"))
		v.targets[o.Params["snapshot"]] = t.name
		m.coverRestored = true
	case "v3_op_stop":
		v.state, v.leaseLapsed, v.lapseSeenMono, v.leaseObsAt = stStopped, false, 0, m.drawn
		m.coverStopped = true
	case "v3_op_move":
		// The move issues the new holder's lease (core/authority/
		// workspace.go:504): a lapse seen before it was the old lease's.
		v.state, v.host, v.moved = stMoved, 1-v.host, true
		v.leaseLapsed, v.lapseSeenMono, v.leaseObsAt = false, 0, m.drawn
		m.moveStart(v)
	case "v3_op_delete":
		v.state = stDeleted
		if v.source != "" {
			// RestoreTarget.OpTomb: the target is gone, but its source's
			// dependent may stay (the delete releases only a source the
			// target's roots still name chunks of): it is pending, and the
			// release (RestoreTarget.OpRelease) is owed now, as the
			// scenario's own sequence runs it (delete the target, then
			// release it from its source).
			src := m.vols[v.source]
			for s, t := range src.targets {
				if t == v.name {
					delete(src.targets, s)
					if m.depPending[src.name] == nil {
						m.depPending[src.name] = map[string]string{}
					}
					m.depPending[src.name][v.name] = s
					m.due = append(m.due, forced(op("v3_op_release", src.name, "target_volume", v.name), "release"))
				}
			}
		}
	}
}

// moveStart: at v's ok move, its start on the new host is owed at once,
// its attach first in the owed queue (forced move-start, before any drawn
// operation and any lease observation: Due). TM (checks.json start_after)
// wants the start after a clean move within 30 s of it, or not before 65 s,
// and the generator keeps no clock: a start drawn later lands whenever other
// volumes' operations finish, so it can fall between the two. Generated runs
// so exercise only TM's within-30-s branch; the not-before-65-s branch and a
// move never started are a targeted scenario's
// (scenarios/v3block/tm-start-after-move.yaml). With MoveNeverStart (a
// test's explicit opt-in, off in every generated run) no move is started:
// the volume is deleted once the move's lease lapses (VL:486-494), and a
// coverage note names it.
func (m *blockModel) moveStart(v *genVol) {
	if m.moveNeverStart {
		v.noStart = true
		m.notes = append(m.notes, "moved, never started: "+v.name+" (TM's start not judged for it)")
		return
	}
	m.due = append([]GenOp{forced(op("v3_op_attach", v.name, "host", strconv.Itoa(v.host)), "move-start")}, m.due...)
}

// Cells are the coverage cells, ordinary and negative alike, by the state of
// the operation's volume (delete|serving is only the negative "delete while
// attached"; delete is ordinary from created, stopped, moved and reserved).
func (m *blockModel) Cells() map[string][]string {
	return map[string][]string{
		"v3_op_create": {stUnborn, stDeleted}, "v3_op_attach": {stCreated, stMoved},
		"v3_op_write": {stServing}, "v3_op_read": {stServing}, "v3_op_snapshot": {stServing},
		"v3_op_snapshot_delete": {stServing, stStopped}, "v3_op_restore": {stServing}, "v3_op_stop": {stServing},
		"v3_op_move": {stServing}, "v3_op_delete": {stCreated, stStopped, stMoved, stReserved, stServing},
		"v3_op_release": {stServing, stStopped},
	}
}

// sweepReadSize is the most lbas one sweep read names (a read's size).
const sweepReadSize = 4

// readsOf is the reads of lbas on v, at most a read's size each, forced for
// reason.
func (m *blockModel) readsOf(v *genVol, lbas []int, reason string) []GenOp {
	var out []GenOp
	for i := 0; i < len(lbas); i += sweepReadSize {
		var f []string
		for _, b := range lbas[i:min(i+sweepReadSize, len(lbas))] {
			f = append(f, strconv.Itoa(b))
		}
		out = append(out, forced(op("v3_op_read", v.name, "lbas", strings.Join(f, " ")), reason))
	}
	return out
}

// pairWrite is the pair window's forced write of one lba on v.
func (m *blockModel) pairWrite(v *genVol, lba int, round string) GenOp {
	return forced(op("v3_op_write", v.name, "lbas", strconv.Itoa(lba), "round", "p-"+strings.ReplaceAll(round, "|", "-")), "pair")
}

// sameOp says two proposals are the same operation (number aside).
func sameOp(a, b GenOp) bool {
	return a.Action == b.Action && a.Volume == b.Volume && a.Forced == b.Forced && maps.Equal(a.Params, b.Params)
}

// Before an ordinary stop or move (not on a fenced or killed volume: it
// cannot be read), C1: the volume's dirty lbas are read back.
func (m *blockModel) Before(o GenOp) []GenOp {
	if m.cutBlocks(o) {
		return nil
	}
	v := m.vols[o.Volume]
	if o.Negative != "" || v == nil || v.fenced || v.killed || (o.Action != "v3_op_stop" && o.Action != "v3_op_move") {
		return nil
	}
	return m.readsOf(v, sortedLBAs(v.dirty), "readback")
}

// A restore pair (source, target) is pending until both of its C3
// directions are exercised or given up, or a side is lost (pairs.go). While
// it is pending neither side is offered an ordinary stop, move or delete
// (negatives are, but the eleventh snapshot), the target's first attach is
// forced right after the restore (on its placement host, waiting while the
// source's holder is down), and the windows are queued as both serve.

// pairKey names a pair.
func pairKey(src, tgt *genVol) string { return src.name + "|" + tgt.name }

// pairs lists the live restore pairs, in a stable order.
func (m *blockModel) pairs() [][2]*genVol {
	var out [][2]*genVol
	for _, n := range m.order {
		v := m.vols[n]
		for _, s := range slices.Sorted(maps.Keys(v.targets)) {
			out = append(out, [2]*genVol{v, m.vols[v.targets[s]]})
		}
	}
	return out
}

// dueState says whether an owed operation runs now ("go"), waits for its
// volume to come back ("wait": fenced, killed, unsettled), or is dropped
// ("drop": its volume left for good, or a forced attach whose pair no
// longer allows it).
func (m *blockModel) dueState(o GenOp) string {
	if m.cutBlocks(o) {
		return "wait" // its volume is on the cut host: after the uncut's heal
	}
	v := m.vols[o.Volume]
	if o.Action == "v3_op_release" {
		// The release writes the source's HEAD, not through its holder: it
		// runs whatever the holder's state, waits while the source is not
		// settled, and is dropped when the source left the run (its
		// dependent then stays pending: nothing deletes the source).
		switch {
		case v == nil || v.state == stUnknown || v.state == stDeleted || m.depPending[v.name][o.Params["target_volume"]] == "":
			return "drop"
		case v.state == stUnsettled:
			return "wait"
		}
		return "go"
	}
	if o.Action == "v3_op_attach" && o.Forced == "move-start" {
		// The start owed at a move: at once while the volume is still
		// moved and not started on its new host; dropped otherwise.
		if v == nil || v.state != stMoved || v.held[v.host] || v.noStart {
			return "drop"
		}
		return "go"
	}
	if o.Action == "v3_op_attach" {
		src := m.vols[v.source]
		switch {
		case v.state != stCreated || v.held[v.host] || src == nil:
			return "drop"
		case src.state == stServing && !src.killed && !src.fenced:
			return "go"
		case !oldPairs && (src.state == stUnsettled || src.state == stServing):
			// The source's holder was killed or fenced, or its state is not
			// settled yet: the target's first attach waits for it (C3).
			return "wait"
		}
		return "drop"
	}
	switch {
	case v.state == stUnsettled, v.state == stServing && (v.fenced || v.killed):
		return "wait"
	case v.state == stServing:
		return "go"
	}
	return "drop"
}

// Due is the first owed operation that can run now (the pairs settled
// first): owed operations wait while their volume is fenced, killed or
// unsettled, and are dropped when it left for good. Then the lease
// observations.
func (m *blockModel) Due() []GenOp {
	m.lateOrigin()
	if m.probesOnly() {
		return nil // owed operations wait for the uncut's heal
	}
	m.pairCheck()
	for i := 0; i < len(m.due); i++ {
		switch m.dueState(m.due[i]) {
		case "go":
			if m.lateOut(m.due[i]) {
				continue // RG's late window: out of scope, withheld (gen_late.go)
			}
			return []GenOp{m.due[i]}
		case "drop":
			m.due = slices.Delete(m.due, i, i+1)
			i--
		}
	}
	if o, ok := m.winNext(); ok && !m.lateOut(o) {
		return []GenOp{o}
	}
	// RG (gen_late.go): the keepers' creates and attaches early; the
	// settle's stops and the coverage tail before the late window.
	if o, ok := m.keeperNext(); ok {
		return []GenOp{o}
	}
	if o, ok := m.settleNext(); ok {
		return []GenOp{o}
	}
	// The lease horizon is learnt from observations, never from the clock: a
	// stopped or moved volume whose lease is not seen expired is observed
	// every leaseObserveEvery drawn operations.
	for _, n := range m.order {
		v := m.vols[n]
		if !m.tailScope(n) {
			continue // RG's late window: only POOL's leases matter now (gen_late.go)
		}
		if (v.state == stStopped || v.state == stMoved) && !v.leaseLapsed && v.lapseSeenMono == 0 && m.drawn-v.leaseObsAt >= leaseObserveEvery && !m.cutBlocks(m.Observe(n)) {
			return []GenOp{forced(m.Observe(n), "lease")}
		}
	}
	return nil
}

// Notes are the model's coverage notes: the pairs not exercised, and why.
func (m *blockModel) Notes() []string {
	out := slices.Clone(m.notes)
	if m.skewNs > 0 {
		out = append(out, fmt.Sprintf("lease margin applied: %s after a lapse sighting (workspace_max_clock_skew)", time.Duration(m.skewNs)))
	}
	if len(m.spares) > 0 {
		out = append(out, fmt.Sprintf("fresh names: %d of %d spares taken, for names out of the run for good", m.nextSpare, len(m.spares)))
	}
	return append(out, m.lateNotes()...)
}

// Sweep is the end-of-run sweep (C1, C2/C3, C7 need it): for every serving
// volume, reads of every lba with acknowledged content (written, or inherited
// by a restore target) in batches of a read's size, then one observation; one
// observation of every other volume that exists or was deleted (created,
// stopped, moved, reserved, deleted). An unborn or bound name has nothing to
// see, and a volume whose state is unknown is out of the run.
func (m *blockModel) Sweep() []GenOp {
	var out []GenOp
	for _, n := range m.order {
		v := m.vols[n]
		switch v.state {
		case stServing:
			// RG's late window (gen_late.go): an IDLE volume is observed only.
			if v.fenced || v.killed || m.late.idle[n] {
				out = append(out, withRow(m.Observe(n), "observe.sweep"))
				continue
			}
			have := sortedLBAs(v.lbas)
			for i := 0; i < len(have); i += sweepReadSize {
				var f []string
				for _, b := range have[i:min(i+sweepReadSize, len(have))] {
					f = append(f, strconv.Itoa(b))
				}
				out = append(out, withRow(op("v3_op_read", n, "lbas", strings.Join(f, " ")), "forced.read_check"))
			}
			out = append(out, withRow(m.Observe(n), "observe.sweep"))
		case stCreated, stStopped, stMoved, stReserved, stDeleted, stUnsettled, stUnknown:
			// A volume out of the run is observed too (always safe): it lets
			// C6 place its unknown.
			out = append(out, withRow(m.Observe(n), "observe.sweep"))
		}
	}
	return out
}

// Observed learns from observe records (not from the invokes):
//   - observe (a volume's observation): its workspace part's lease state;
//     "lease state: expired" lets a stopped volume be deleted, and the
//     source negative be probed, past the lease horizon;
//   - settled {volume, state, evidence}: an unsettled volume placed by
//     observation; held means serving again (ordinary operations offered),
//     not_held means stopped. A volume that is not unsettled is not moved;
//   - healthy (any look): a serving volume in result.not_serving is fenced
//     (no reads or writes) until a later healthy record leaves it out;
//     result.third_state [{volume, why}] takes the volume out of the run.
func (m *blockModel) Observed(r tr.HistoryRecord) {
	defer m.refill()
	if r.MonoNs > m.lastMono {
		m.lastMono = r.MonoNs
	}
	defer m.leaseSettle()
	switch r.Verb {
	case "gen_step":
		m.lateStep(r) // RG's late window: the history's operations, by its clock (gen_late.go)
	case "resource_sample":
		m.storeCapacity(r)
	case "master_answering":
		// The master answers again after a restart: it re-arms every
		// workspace lease from its own state (a stopped volume's delete is
		// then refused "live until <expiry>: workspace forced move lease
		// expiry plus clock-skew margin has not elapsed", not_admitted, before
		// persistence), so a lapse seen before the restart is stale. Every
		// volume forgets it; a delete after a stop waits again for an
		// observation that shows the lease expired (Due observes a stopped
		// volume every leaseObserveEvery drawn operations).
		for _, v := range m.vols {
			v.leaseLapsed, v.lapseSeenMono = false, 0
		}
	case "run_header":
		if n, ok := r.Result["workspace_max_clock_skew_ns"].(float64); ok && n > 0 {
			m.skewNs = int64(n)
		}
	case "observe":
		// The workspace part of a volume's observation: its lease state.
		if v := m.vols[r.Volume]; v != nil {
			ws, _ := r.Result["workspace"].(map[string]any)
			text, _ := ws["text"].([]any)
			lapsed, granted := false, false
			for _, l := range text {
				lapsed = lapsed || l == "lease state: expired"
				granted = granted || l == "lease state: granted"
			}
			// The first sighting of the lapse since it was last seen live (or
			// since the latest master restart) dates it; a later sighting
			// keeps that date. Seen live: no lapse.
			if !lapsed {
				v.leaseLapsed, v.lapseSeenMono = false, 0
			} else if v.lapseSeenMono == 0 {
				v.lapseSeenMono = max(r.MonoNs, 1)
			}
			// Still serving, as far as an observation tells: a granted lease,
			// and a HEAD neither detached nor deleted.
			head, _ := r.Result["head"].(map[string]any)
			hs, _ := head["state"].(string)
			v.obsServing = granted && hs != "detached" && hs != "deleted"
			if hv, ok := r.Result["head_version"].(float64); ok {
				v.headV1 = hv >= 1
			}
		}
	case "settled":
		vol, _ := r.Result["volume"].(string)
		v := m.vols[vol]
		if v == nil || v.state != stUnsettled {
			return
		}
		switch r.Result["state"] {
		case "held":
			v.state, v.fenced = stServing, false
			v.held[v.host] = true
			if v.source != "" && !v.attached && len(v.inheritedLBAs) > 0 {
				// C2: an attach settled held is its first attach.
				m.due = append(m.due, m.readsOf(v, v.inheritedLBAs, "inherited")...)
			}
			v.attached = true
		case "not_held":
			v.state = stStopped
		}
	case VerbHealthyRecord:
		ns, ok := r.Result["not_serving"].([]any)
		if ok {
			out := map[string]bool{}
			for _, x := range ns {
				if s, ok := x.(string); ok {
					out[s] = true
				}
			}
			for _, v := range m.vols {
				v.fenced = out[v.name] && v.state == stServing
			}
			// A restarted holder serves again once a healthy record shows it:
			// healthy, or not listed not serving and named among the holders.
			holders, _ := r.Result["holders"].(map[string]any)
			for _, v := range m.vols {
				h, _ := holders[v.name].(map[string]any)
				if v.killed && v.restarted && (r.Result["healthy"] == true || (!out[v.name] && h["pid"] != nil)) {
					v.killed, v.restarted = false, false
				}
			}
		}
		third, _ := r.Result["third_state"].([]any)
		for _, x := range third {
			e, _ := x.(map[string]any)
			vol, _ := e["volume"].(string)
			if v := m.vols[vol]; v != nil {
				v.state = stUnknown
			}
		}
	}
}

// observeAfterBusy owes an observation of v first, before any other
// operation on it (awaitObs): C6 places a typed busy snapshot delete by the
// first readable observation after it with nothing changing the volume
// between, and a drawn stop, move, delete or attach first would leave it
// unplaceable for good.
func (m *blockModel) observeAfterBusy(v *genVol) {
	v.awaitObs = true
	m.due = append([]GenOp{forced(m.Observe(v.name), "busy-observe")}, m.due...)
}

// awaiting says o touches a volume whose post-busy observation is owed
// (its subject, or a restore's or release's target).
func (m *blockModel) awaiting(o GenOp) bool {
	for _, n := range []string{o.Volume, o.Params["target_volume"]} {
		if v := m.vols[n]; v != nil && v.awaitObs {
			return true
		}
	}
	return false
}

// tailLeaseLooks bounds the tail's lease observations of its stopped
// candidate while its expired sighting waits out the run's skew margin.
const tailLeaseLooks = 60

// tailCover is the tail's coverage steps, before its deletes: when the run
// answered no ordinary restore ok, one restore from a kept snapshot (a
// snapshot taken first when the source has none free) into an unborn name,
// its pair windows then run as any restore's (C2, C3); when the run
// answered no ordinary stop ok, one stop of a free serving volume, which the
// tail's delete stages then delete once its lease lapse counts (C7). Each
// once; a step with no candidate is skipped (the coverage note names it).
func (m *blockModel) tailCover() (GenOp, bool) {
	t := &m.tail
	serving := func(v *genVol) bool {
		return v.state == stServing && !v.fenced && !v.killed && v.unresolved == 0 && !m.held(v)
	}
	if !m.coverRestored && t.coverRestore < 2 {
		// A snapshot with at least one block, over every free serving
		// source (C2 judges nothing when no restored block is read); the
		// tail's own snapshot only of a volume with acknowledged blocks.
		unborn := m.firstName(func(v *genVol) bool { return v.state == stUnborn })
		isSrc := func(v *genVol) bool { return serving(v) && v.source == "" && !m.probeSource(v) }
		if unborn == "" {
			t.coverRestore = 2
			m.notes = append(m.notes, "tail coverage: no restore (no unborn name)")
		} else {
			for _, name := range m.order {
				v := m.vols[name]
				if !isSrc(v) {
					continue
				}
				for _, s := range v.snaps {
					if m.snapFree(v, s) && len(v.snapLBAs[s]) > 0 {
						t.coverRestore = 2
						o := op("v3_op_restore", name, "snapshot", s, "target_volume", unborn)
						o = m.row(o, m.ordinaryRow(o))
						o.Forced = "tail"
						return o, true
					}
				}
			}
			if t.coverRestore == 0 {
				if src := m.firstName(func(v *genVol) bool { return isSrc(v) && len(v.lbas) > 0 && len(v.snaps) < MaxSnapshots }); src != "" {
					t.coverRestore = 1
					v := m.vols[src]
					o := op("v3_op_snapshot", src, "name", fmt.Sprintf("%s-s%d", src, v.snapSeq+1))
					o = m.row(o, m.ordinaryRow(o))
					o.Forced = "tail"
					return o, true
				}
			}
			t.coverRestore = 2
			m.notes = append(m.notes, "tail coverage: no restore (no free snapshot with a block on a free serving source)")
		}
	}
	if !m.coverStopped && t.coverStop == 0 {
		// The volume's dirty blocks are read back first, as a drawn stop's
		// are (Before), queued as the tail's reads, which it runs before
		// anything else: the end sweep reads only serving volumes, so a
		// volume stopped with unread writes would leave C1 "written, never
		// read afterwards".
		t.coverStop = 1
		if n := m.firstName(func(v *genVol) bool { return serving(v) && m.free(v) && v.source == "" && !m.probeSource(v) }); n != "" {
			t.coverStopVol = n
			if v := m.vols[n]; len(v.dirty) > 0 {
				// As a drawn stop gets (Before): its dirty lbas read back.
				t.outReads = append(t.outReads, m.readsOf(v, sortedLBAs(v.dirty), "readback")...)
				o := t.outReads[0]
				t.outReads = t.outReads[1:]
				return o, true
			}
		} else {
			t.coverStop = 2
			m.notes = append(m.notes, "tail coverage: no stop (no free serving volume)")
		}
	}
	if !m.coverStopped && t.coverStop == 1 {
		t.coverStop = 2
		if v := m.vols[t.coverStopVol]; v != nil && serving(v) && m.free(v) {
			o := op("v3_op_stop", v.name)
			o = m.row(o, m.ordinaryRow(o))
			o.Forced = "tail"
			return o, true
		}
		m.notes = append(m.notes, "tail coverage: no stop ("+t.coverStopVol+" no longer free and serving after its reads)")
	}
	return GenOp{}, false
}

// VerbHealthyRecord is the healthy record's verb (randomrun's contract).
const VerbHealthyRecord = randomrun.VerbHealthy

// Tail is the coverage tail (C7), deterministic from the state, one
// operation at a time (first what is still owed, the pending pair windows
// included):
//  1. delete one created volume that was never attached (pool order), if any;
//  2. delete one stopped volume without targets whose observation shows its
//     lease expired; when none does yet, observe the first candidate once
//     and delete it if that observation shows it expired;
//  3. observe each volume the tail deleted;
//  4. create a deleted name (the first in pool order): a negative, refused.
func (m *blockModel) tailOps() (GenOp, bool) {
	t := &m.tail
	// First the owed operations, with every pending pair window queued now
	// (the budget is spent: no drawn operation will start the delay's end).
	m.settlePairs(true)
	// Out of the run: each volume taken out (unknown, a third state, or never
	// settled) with acknowledged
	// content is observed; if that observation shows it still serving, its
	// content is read (read only, never written), so C1 is not left with
	// unread blocks.
	if m.late.earlyTail == 1 && !m.late.inSettle && !m.late.endTail {
		// The tail ran early in RG's settle (gen_late.go): at the run's end
		// the volumes out of the run since are observed too.
		m.late.endTail, t.outInit = true, false
	}
	if !t.outInit {
		t.outInit = true
		for _, n := range m.order {
			if v := m.vols[n]; (v.state == stUnknown || v.state == stUnsettled) && len(v.lbas) > 0 && !m.late.outSeen[n] && m.tailScope(n) {
				t.outVols = append(t.outVols, n)
				if m.late.outSeen == nil {
					m.late.outSeen = map[string]bool{}
				}
				m.late.outSeen[n] = true
			}
		}
	}
	if t.outCheck != "" {
		v := m.vols[t.outCheck]
		t.outCheck = ""
		if v.obsServing {
			t.outReads = m.readsOf(v, sortedLBAs(v.lbas), "tail")
		}
	}
	if len(t.outReads) > 0 {
		o := t.outReads[0]
		t.outReads = t.outReads[1:]
		return o, true
	}
	if len(t.outVols) > 0 {
		n := t.outVols[0]
		t.outVols, t.outCheck = t.outVols[1:], n
		m.vols[n].obsServing = false
		return forced(m.Observe(n), "tail"), true
	}
	for i := 0; i < len(m.due); i++ {
		switch m.dueState(m.due[i]) {
		case "go":
			o := m.due[i]
			m.due = slices.Delete(m.due, i, i+1)
			o.Forced = "tail"
			return o, true
		case "drop":
			m.due = slices.Delete(m.due, i, i+1)
			i--
		}
	}
	// A pair window keeps its reason ("pair"): the model learns its steps
	// as C3 judges them, and forces a direction again when one was not
	// exercised.
	if o, ok := m.winNext(); ok {
		return o, true
	}
	// A release probe waiting for its source's lease to be seen expired:
	// at the end no drawn operation brings the lease observation, so the
	// tail observes the source, at most probeLeaseLooks times.
	if o, ok := m.probeLeaseLook(); ok {
		return o, true
	}
	if o, ok := m.tailCover(); ok {
		return o, true
	}
	for {
		switch t.stage {
		case 0:
			t.stage = 1
			if n := m.firstName(func(v *genVol) bool {
				return v.state == stCreated && !v.held[0] && !v.held[1] && m.free(v) && v.source == "" && m.tailScope(v.name) && m.tailQuiet(v.name)
			}); n != "" {
				t.deleted = append(t.deleted, n)
				return withRow(op("v3_op_delete", n), "tail.delete"), true
			}
		case 1:
			stopped := func(v *genVol) bool {
				return v.state == stStopped && m.free(v) && m.tailScope(v.name) && m.tailQuiet(v.name)
			}
			if n := m.firstName(func(v *genVol) bool { return stopped(v) && v.leaseLapsed }); n != "" {
				t.stage = 3
				t.deleted = append(t.deleted, n)
				return withRow(op("v3_op_delete", n), "tail.delete"), true
			}
			t.stage = 3
			if n := m.firstName(stopped); n != "" {
				t.stage, t.stoppedC = 2, n
				return withRow(m.Observe(n), "observe.tail"), true
			}
		case 2:
			// The sighting counts only once the skew margin has passed since
			// it (leaseSettle): observe again until it does, at most
			// tailLeaseLooks times, then delete.
			v := m.vols[t.stoppedC]
			if v.state == stStopped && !v.leaseLapsed && t.looks < tailLeaseLooks {
				t.looks++
				return withRow(m.Observe(v.name), "observe.tail"), true
			}
			t.stage = 3
			// Its age again now: the looks took time, and a delete runs only
			// while its volume is too young for RG to judge (gen_late.go).
			if v.state == stStopped && v.leaseLapsed && m.tailQuiet(v.name) {
				t.deleted = append(t.deleted, v.name)
				return withRow(op("v3_op_delete", v.name), "tail.delete"), true
			}
		case 3:
			t.stage, t.observe = 4, nil
			for _, n := range t.deleted {
				if m.vols[n].state == stDeleted {
					t.observe = append(t.observe, n)
				}
			}
		case 4:
			if len(t.observe) > 0 {
				n := t.observe[0]
				t.observe = t.observe[1:]
				return withRow(m.Observe(n), "observe.tail"), true
			}
			t.stage = 5
			if n := m.firstName(func(v *genVol) bool { return v.state == stDeleted }); n != "" {
				o := withRow(op("v3_op_create", n), "tail.create_deleted")
				o.Negative = limCreateDeleted
				return o, true
			}
		default:
			return GenOp{}, false
		}
	}
}

// Driver side: how a block proposal is executed.

func (m *blockModel) Version(faults bool) string {
	if faults {
		return GenVersionFaults
	}
	return GenVersion
}

// ObserveSubjects: a restore or a release names its source and its target
// (the typed restore records the target as its subject); every other
// operation its own volume.
func (m *blockModel) ObserveSubjects(o GenOp) []string {
	if o.Action == "v3_op_restore" || o.Action == "v3_op_release" {
		return []string{o.Volume, o.Params["target_volume"]}
	}
	return []string{o.Volume}
}

var _ randomrun.SubjectNamer = (*blockModel)(nil)

// ObserveBefore: a snapshot_delete's volume is observed right before it
// (randomrun.BeforeObserver). The holder's route can answer it unknown
// (layout_busy after its bounded resume), and the checkers place such a
// delete by HEAD's snapshot names after it against a clean observation
// before it (nothing between): without this one, a delete right after
// another operation on its volume has none.
func (m *blockModel) ObserveBefore(o GenOp) bool {
	return observeBeforeDelete && o.Action == "v3_op_snapshot_delete"
}

// observeBeforeDelete is ObserveBefore's switch, on in every run: a test turns it off to prove the
// observation adds records only (no random draw, no other operation, no change of the fault schedule).
var observeBeforeDelete = true

var _ randomrun.BeforeObserver = (*blockModel)(nil)

// RG's late window waits with nothing to draw (gen_late.go Pace).
var _ randomrun.Pacer = (*blockModel)(nil)
var _ randomrun.FaultHolder = (*blockModel)(nil)

// Calls issues a write over several lbas one lba per call (the handler
// records one operation per lba either way), so that every lba's outcome
// counts.
func (m *blockModel) Calls(o GenOp) []map[string]string {
	if o.Action != "v3_op_write" {
		return []map[string]string{o.Params}
	}
	var calls []map[string]string
	for _, lba := range strings.Fields(o.Params["lbas"]) {
		p := map[string]string{}
		for k, v := range o.Params {
			p[k] = v
		}
		p["lbas"] = lba
		calls = append(calls, p)
	}
	return calls
}

// Observe is v3_op_observe of one volume (it answers "observed", no outcome).
func (m *blockModel) Observe(vol string) GenOp {
	return withRow(GenOp{Action: "v3_op_observe", Volume: vol, Params: map[string]string{"volume": vol}}, "observe.volume")
}

// Resolution (kb C6): an unknown write is resolved by reading its lbas, any
// other unknown by observing its volume and a restore's target. A read
// changes nothing, so an unknown read has nothing to resolve.
func (m *blockModel) Resolution(o GenOp) (*GenOp, []string) {
	switch o.Action {
	case "v3_op_read":
		return nil, nil
	case "v3_op_write":
		r := withRow(GenOp{Action: "v3_op_read", Volume: o.Volume, Params: map[string]string{"volume": o.Volume, "lbas": o.Params["lbas"]}}, "forced.read_check")
		return &r, nil
	}
	return nil, []string{o.Volume, o.Params["target_volume"]}
}

// Fault is v3_op_kill or v3_op_restart of the process; a network cut is
// v3_op_fault_apply_net (the heal variant: its bounds from the product's
// facts, genNetCut) and its uncut v3_op_fault_restore_net, the same typed
// actions a scenario drives (actions.json).
func (m *blockModel) Fault(e randomrun.FaultEvent) GenOp {
	switch e.Action {
	case randomrun.FaultNetCut:
		return GenOp{Action: "v3_op_fault_apply_net", Params: map[string]string{
			"failsafe_seconds": strconv.Itoa(genNetCut.failsafeSeconds), "max_cut_seconds": strconv.Itoa(genNetCut.spanSeconds),
			"barrier_seconds": strconv.Itoa(genNetCut.barrierSeconds)}}
	case randomrun.FaultNetUncut:
		return GenOp{Action: "v3_op_fault_restore_net", Params: map[string]string{}}
	}
	return GenOp{Action: "v3_op_" + e.Action, Params: map[string]string{"process": e.Process}}
}

// NetCutSpan is the cut-span bound (randomrun.NetCutter): the documented
// guest connect's ctrl_loss_tmo minus the heal's wait, so the guest keeps
// its controller through the heal (genNetCut).
func (m *blockModel) NetCutSpan() (int, bool) { return genNetCut.spanSeconds, genNetCutOK }

// Healthy is v3_op_healthy (wait: its wait_seconds).
func (m *blockModel) Healthy(wait string) GenOp {
	p := map[string]string{}
	if wait != "" {
		p["wait_seconds"] = wait
	}
	return withRow(GenOp{Action: "v3_op_healthy", Params: p}, "observe.healthy")
}

func (m *blockModel) ValidProcess(p string) bool { return ValidFaultProcess(p) }

// MasterOutage: the master and the short-outage bound, from
// product/checks.json (master_outage, fault_targets).
func (m *blockModel) MasterOutage() (string, int, bool) {
	return genOutage.master, genOutage.maxSeconds, genOutageOK
}

// Look is v3_op_healthy look=single: one look, no wait.
func (m *blockModel) Look() GenOp {
	return withRow(GenOp{Action: "v3_op_healthy", Params: map[string]string{"look": "single"}}, "observe.healthy")
}

// cutLookSeconds bounds the look inside a cut's fence hold (CutLook): a
// status read (2 s) and a listener read per held volume the cut leaves,
// and per cut-off held volume per host the cut leaves; under the fence
// (checks.json net_cut serving_bound_seconds, 20 s), so the hold still
// waits for it.
const cutLookSeconds = 10

// CutLook (randomrun.CutLooker) is v3_op_cut_look of the hosts a cut of
// host leaves: their held volumes' serving observations, so host 1's
// continuity through the cut is observed (NH V2), and the cut-off
// volumes asked of those hosts, so a second holder is observed (NH V3).
func (m *blockModel) CutLook(host string) (GenOp, time.Duration) {
	return withRow(GenOp{Action: "v3_op_cut_look", Params: map[string]string{"cut_host": host}}, "observe.cut_look"), cutLookSeconds * time.Second
}

// OutageRestart is v3_op_restart of the master, ready within the outage bound.
func (m *blockModel) OutageRestart() GenOp {
	return GenOp{Action: "v3_op_restart", Params: map[string]string{"process": genOutage.master, "ready_seconds": strconv.Itoa(genOutage.maxSeconds)}}
}

// FaultRan learns a holder kill or restart that ran ("blockvolume:<k>", the
// k-th spec volume): a kill answered ok or unknown leaves its holder dead;
// its restart answered ok waits for a healthy record showing it serving,
// any other answer takes the volume out (a third state is C6's).
func (m *blockModel) FaultRan(action, process, outcome string) {
	defer m.refill()
	switch action {
	case randomrun.FaultNetCut:
		m.cutOpen = outcome != tr.OutcomeRefused // a refused cut cut nothing
		m.cutProbed = nil                        // a new cut: no block probed yet
		return
	case randomrun.FaultNetUncut:
		// Only a proven uncut ends the cut; the uncut's healthy point says
		// what serves again.
		if outcome == tr.OutcomeOK {
			m.cutOpen = false
		}
		return
	}
	rest, ok := strings.CutPrefix(process, "blockvolume:")
	k, err := strconv.Atoi(rest)
	if !ok || err != nil || k < 0 || k >= len(m.order) {
		return
	}
	v := m.vols[m.order[k]]
	switch {
	case action == FaultKill && (outcome == tr.OutcomeOK || outcome == tr.OutcomeUnknown):
		v.killed, v.restarted = true, false
		if m.inDependency(v) {
			if m.pending(v) {
				m.hold.depKillsIn++
			} else {
				m.hold.depKillsOut++
			}
		}
	case action == FaultRestart && v.killed && outcome == tr.OutcomeOK:
		v.restarted = true
	case action == FaultRestart && v.killed:
		v.killed, v.state = false, stUnknown
	}
}

// KillTarget resolves a scheduled holder kill "blockvolume:<i>" at kill
// time: among the volumes that hold now (serving and not fenced, in the
// model's order) the (i mod n)-th, named by its place in the spec
// ("blockvolume:<k>", the spec's volumes being the pool, then the spares,
// in order, as the model's: v3_gen_run checks it). None holding: ok false.
// Another process name is its own target.
func (m *blockModel) KillTarget(scheduled string) (string, bool) {
	rest, isHolder := strings.CutPrefix(scheduled, "blockvolume:")
	i, err := strconv.Atoi(rest)
	if !isHolder || err != nil {
		return scheduled, true
	}
	var holding []int
	for k, n := range m.order {
		// RG's late window (gen_late.go): only POOL's holders.
		if v := m.vols[n]; v.state == stServing && !v.fenced && !v.killed && m.tailScope(n) {
			holding = append(holding, k)
		}
	}
	if len(holding) == 0 {
		return "", false
	}
	return "blockvolume:" + strconv.Itoa(holding[i%len(holding)]), true
}

// OutageWrites is one write on every serving volume, of one lba (after mod
// blocks: no draw from the run's random stream), in pool order.
func (m *blockModel) OutageWrites(after int) []GenOp {
	if m.scoped() {
		// RG's late window (gen_late.go): a master outage is shared (the
		// master, not a POOL volume): none, so the run skips it.
		m.late.outageSkipped++
		return nil
	}
	var out []GenOp
	for _, n := range m.order {
		if v := m.vols[n]; v.state == stServing && !v.killed && !m.probeTarget(v) {
			out = append(out, withRow(op("v3_op_write", n, "lbas", strconv.Itoa(after%m.blocks), "round", fmt.Sprintf("o%d", after)), "fault.outage_write"))
		}
	}
	return out
}

// GenConfig sets a block run: the generic config and the lbas used.
type GenConfig struct {
	Seed     uint64
	Ops      int            // the most operations to propose
	Pool     []string       // volume names, each used once
	Blocks   int            // lbas 0..Blocks-1 are used for writes and reads
	Negative float64        // share of operations that must be refused (default 0.1)
	Weights  map[string]int // relative share of TIME per operation; default DefaultWeights

	// Spares: fresh volume names, each used once, taken in order whenever a
	// name leaves the run for good, so the names in play stay at the pool's
	// size while a spare is left (refill). The cluster spec declares them up
	// front, after the pool (a name the spec does not hold cannot be
	// created): their number bounds the names the run can burn, which the
	// run plan's port block bounds (v3_run_plan spares).
	Spares []string
	// PlanSeconds: the planned duration (randomrun.Config.PlanSeconds).
	PlanSeconds int
	// StoreFloorDiskGiB: the store's filesystem's free bytes below this
	// many GiB in a capacity sample end the run "store capacity"
	// (storeCapacity; 0: no floor; out of writable volumes ends it always).
	StoreFloorDiskGiB float64
	// StoreUnreadStop: that many store samples in a row not read end the
	// run "store capacity unknown" (0: never).
	StoreUnreadStop int
	// StoreMaster and StoreDir: the run's store (its weed master's host:port
	// and the store's directory), the only one whose samples stop it.
	StoreMaster, StoreDir string
	// WorkspaceMaxClockSkew: the master's --workspace-max-clock-skew (the
	// scenario's workspace_max_clock_skew, a v3_gen_run param or var): a seen
	// lease lapse counts only once this much has passed since its sighting
	// (leaseSettle). 0: no margin. Read from the config, not from the
	// run_header record: the generator reads past every record before its
	// own gen_header, and run_header precedes it.
	WorkspaceMaxClockSkew time.Duration

	// M2 process faults (gen_faults.go); off when Faults is 0.
	Faults         float64  // chance of a kill after each operation while nothing is down
	FaultProcesses []string // the processes the schedule may kill
	RestartWithin  int      // a kill's restart comes within this many operations (default DefaultRestartWithin)
	MasterOutage   float64  // chance of a short master outage after each operation outside a kill's interval
	NetCut         float64  // chance of a heal cut of NetCutHost after each operation where nothing else is scheduled
	NetCutHost     string   // the host a net cut cuts (T8's "host0")
	NetCutVolumes  []string // the volumes on that host (the run plan's cut_volumes)
	// In-operation faults (randomrun inop.go): kills timed into an operation
	// of each InOp.During action, a store pause around one of InOp.StoreAction.
	InOp       randomrun.InOpFaults
	StoreBound int
	// MoveNeverStart: no moved volume is started (moveStart); a test's
	// explicit opt-in for the moved-and-deleted path, off in every
	// generated run (v3_gen_run never sets it). Recorded in the header.
	MoveNeverStart bool
}

// Generator is the generic generator over the block model; the model's
// shadow stays reachable for the tests.
type Generator struct {
	*randomrun.Generator
	m    *blockModel
	vols map[string]*genVol
}

// NewGenerator validates the config and starts a run.
func NewGenerator(cfg GenConfig) (*Generator, error) {
	if cfg.Blocks <= 0 {
		return nil, fmt.Errorf("generator: ops, a name pool and blocks are required")
	}
	m := &blockModel{blocks: cfg.Blocks, spares: slices.Clone(cfg.Spares), storeFloor: cfg.StoreFloorDiskGiB, storeUnreadStop: cfg.StoreUnreadStop,
		storeMaster: cfg.StoreMaster, storeDir: cfg.StoreDir, skewNs: cfg.WorkspaceMaxClockSkew.Nanoseconds(), moveNeverStart: cfg.MoveNeverStart}
	if math.IsNaN(cfg.StoreFloorDiskGiB) || math.IsInf(cfg.StoreFloorDiskGiB, 0) || cfg.StoreFloorDiskGiB < 0 {
		return nil, fmt.Errorf("generator: store floor %v GiB is not a finite number of 0 or more", cfg.StoreFloorDiskGiB)
	}
	if cfg.NetCut != 0 {
		if len(cfg.NetCutVolumes) == 0 {
			return nil, fmt.Errorf("generator: net cuts need the cut host's volumes (cut_volumes)")
		}
		m.cutVols = map[string]bool{}
		for _, v := range cfg.NetCutVolumes {
			if !slices.Contains(cfg.Pool, v) {
				return nil, fmt.Errorf("generator: cut volume %q is not in the pool", v)
			}
			m.cutVols[v] = true
		}
	}
	g, err := randomrun.New(randomrun.Config{Seed: cfg.Seed, Ops: cfg.Ops, Pool: cfg.Pool, Negative: cfg.Negative, Weights: cfg.Weights, PlanSeconds: cfg.PlanSeconds,
		Faults: cfg.Faults, FaultProcesses: cfg.FaultProcesses, RestartWithin: cfg.RestartWithin, MasterOutage: cfg.MasterOutage,
		NetCut: cfg.NetCut, NetCutHost: cfg.NetCutHost,
		InOp: cfg.InOp, StoreBound: cfg.StoreBound}, m)
	if err != nil {
		return nil, err
	}
	return &Generator{Generator: g, m: m, vols: m.vols}, nil
}

// cutProbeIOSeconds is the I/O bound of a write on a cut volume during a cut
// (io_seconds): past the fence it hangs to its bound, and the cut-span
// bound must hold through it (t8-netcut's past_fence_io_seconds).
const cutProbeIOSeconds = 10

// OpBound is the longest operation o may take (randomrun.OpBounder), from
// the description alone: for each of its calls (Calls), the action's
// runner deadline for those params (runnerDeadline: an exception's, or a
// declared action's, shortened by an io.within_param), times its items (a
// device action's each list) and its attempts (a declared rerun's, with
// their pauses). An action or a list it cannot bound states none.
func (m *blockModel) OpBound(o GenOp) (time.Duration, bool) {
	if reconnectBoundWrite(o.Action, o.Params) {
		// The static cut admission budget cannot know the run's reconnect
		// window. The runner heals an open cut before issuing this write.
		return 0, false
	}
	var a *declared.Action
	for i := range blockActions.File.Actions {
		if blockActions.File.Actions[i].Action == o.Action {
			a = &blockActions.File.Actions[i]
		}
	}
	var total time.Duration
	for _, p := range m.Calls(o) {
		d, err := runnerDeadline(o.Action, p)
		if err != nil || d <= 0 {
			return 0, false
		}
		if a != nil && a.Each != "" {
			items := strings.Fields(p[a.Each])
			if len(items) == 0 || slices.ContainsFunc(items, func(s string) bool { _, err := strconv.Atoi(s); return err != nil }) {
				return 0, false // an alias (written) or nothing: not bounded here
			}
			d *= time.Duration(len(items))
		}
		if a != nil && a.Retry != nil && a.Retry.MaxAttempts > 1 {
			n := time.Duration(a.Retry.MaxAttempts)
			d = d*n + time.Duration(a.Retry.EverySeconds)*time.Second*(n-1)
		}
		if a != nil && a.Retry != nil && a.Retry.Replay != nil {
			d += time.Duration(a.Retry.Replay.WithinSeconds) * time.Second
		}
		total += d
	}
	if o.Action == "v3_op_delete" || o.Action == "v3_op_snapshot_delete" {
		// Budget one preflight read even if stepBound already budgets a
		// pre-delete observation: that read can have an unusable listing.
		observe, err := runnerDeadline("v3_op_observe", nil)
		if err != nil || observe <= 0 {
			return 0, false
		}
		total += observe
	}
	return total, total > 0
}

// cutOpening: a net-cut run whose opening is on: no cut volume's attach
// answered yet, and the pool's first cut volume still on its way to serve
// (unborn or created). An opening answered otherwise (a create or the
// attach not ok) ends it: the run goes on, and a cut with nothing to probe
// is skipped (recorded).
func (m *blockModel) cutOpening() bool {
	if m.cutVols == nil || m.cutOpened {
		return false
	}
	first := m.vols[m.firstName(func(v *genVol) bool { return m.cutVols[v.name] })]
	return first != nil && (first.state == stUnborn || first.state == stCreated)
}

// NetCutOpening (randomrun.NetCutOpener): the operations a net-cut run's
// opening takes (cutOpening): the creates up to the pool's first cut
// volume, then its attach. The schedule places no cut before them.
func (m *blockModel) NetCutOpening(pool []string) int {
	for i, n := range pool {
		if m.cutVols[n] {
			return i + 2
		}
	}
	return 0
}

// endsLastCutVolume: in a net-cut run, o would end the serving of the
// last cut volume that serves (an ordinary stop, move or delete of it), so
// a later cut would have nothing to probe: it is not proposed.
func (m *blockModel) endsLastCutVolume(o GenOp) bool {
	if m.cutVols == nil || !m.cutVols[o.Volume] || o.Negative != "" ||
		(o.Action != "v3_op_stop" && o.Action != "v3_op_move" && o.Action != "v3_op_delete") {
		return false
	}
	if v := m.vols[o.Volume]; v == nil || v.state != stServing {
		return false
	}
	for n := range m.cutVols {
		if v := m.vols[n]; n != o.Volume && v.state == stServing && !v.killed {
			return false
		}
	}
	return true
}

// probesOnly: a cut is open and the cut host has a volume to probe: only
// fence probes are proposed (every other operation waits for the uncut).
// freshProbeLBA is the block a fence probe of volume n writes: drawn (its
// first proposed lba), else the next one up (mod blocks) that no probe of
// the open cut wrote; false when every block was probed in this cut.
func (m *blockModel) freshProbeLBA(n, drawn string) (int, bool) {
	start, _ := strconv.Atoi(drawn)
	for i := 0; i < m.blocks; i++ {
		b := (start + i) % m.blocks
		if !m.cutProbed[n][b] {
			return b, true
		}
	}
	return start, false
}

func (m *blockModel) probesOnly() bool { return m.cutOpen && m.CanProbe() }

// CanProbe (randomrun.Prober): a cut volume serves now, writable (not
// fenced, killed, or set aside for a release probe), so a fence probe can
// be proposed.
func (m *blockModel) CanProbe() bool {
	for _, n := range m.order {
		if v := m.vols[n]; m.cutVols[n] && v.state == stServing && !v.fenced && !v.killed && !m.probeTarget(v) {
			return true
		}
	}
	return false
}

// FenceProbe (randomrun.FenceProber): a write on a cut volume with the
// probe's short I/O bound, of one lba.
func (m *blockModel) FenceProbe(o GenOp) bool {
	return o.Action == "v3_op_write" && m.cutVols[o.Volume] && o.Negative == "" &&
		o.Params["io_seconds"] == strconv.Itoa(cutProbeIOSeconds) && len(strings.Fields(o.Params["lbas"])) == 1
}

// FenceSeconds is the fence after a cut: the serving bound (checks.json
// net_cut serving_bound_seconds).
func (m *blockModel) FenceSeconds() int { return genNetCut.servingSeconds }

// MaxAttempts is a declared rerun's most attempts (randomrun.AttemptCounter);
// 1 for an action without one.
func (m *blockModel) MaxAttempts(action string) int {
	for _, a := range blockActions.File.Actions {
		if a.Action == action && a.Retry != nil {
			return max(a.Retry.MaxAttempts, 1)
		}
	}
	return 1
}

// NeverRefused (randomrun.Unrefusable): a device action (a guest read,
// write or flush) answers ok or unknown, never refused (declared/device.go).
func (m *blockModel) NeverRefused(action string) bool {
	for _, a := range blockActions.File.Actions {
		if a.Action == action {
			return a.Kind == "device"
		}
	}
	return false
}

// cutBlocks says whether o may not be proposed now because it touches a
// volume on the cut host (its volume, or a restore's target) while the cut
// is open: everything but an ordinary write. A read past the fence answers
// unknown with nothing to resolve it, and expect not_ok is never generated
// (randomrun refuses it), so the generator does not propose it at all.
func (m *blockModel) cutBlocks(o GenOp) bool {
	if !m.cutOpen || !(m.cutVols[o.Volume] || m.cutVols[o.Params["target_volume"]]) {
		return false
	}
	// Only a fence probe: an ordinary write of one lba with the probe's short
	// I/O bound (Ordinary makes them); a due or window write waits.
	return o.Action != "v3_op_write" || o.Negative != "" || o.Params["io_seconds"] != strconv.Itoa(cutProbeIOSeconds) || len(strings.Fields(o.Params["lbas"])) != 1
}

// Withhold drops a queued operation the cut now blocks (randomrun.Withholder):
// a stop or move drawn before the cut, with its read-backs. Its dirty lbas
// stay dirty, so the next stop or move reads them back first.
func (m *blockModel) Withhold(o GenOp) bool {
	return m.cutBlocks(o) || (m.probesOnly() && !m.FenceProbe(o))
}

// candidate is one possible next operation with its weight.
type candidate struct {
	op     GenOp
	weight float64
}

func candidates(cs []randomrun.Candidate) []candidate {
	out := make([]candidate, len(cs))
	for i, c := range cs {
		out[i] = candidate{c.Op, c.Weight}
	}
	return out
}

// ordinary and negatives are the candidates the generic generator would
// choose from now (ordinary ones draw from the run's random stream).
func (g *Generator) ordinary() []candidate  { return candidates(g.Candidates(false)) }
func (g *Generator) negatives() []candidate { return candidates(g.Candidates(true)) }

// storeCapacity learns from a capacity sample of this run's store: a
// resource_sample of kind store naming the run's weed master and store
// directory (StoreMaster, StoreDir; a run that names none, or a sample of
// another store, stops nothing). The feed starts at the run's header, so a
// sample an earlier run left is not this run's. Each value the sample read
// is judged on its own: out of writable volumes (no writable volume and no
// free volume slot, both read), or the filesystem's free bytes below the
// floor (StoreFloorDiskGiB; df of the store's directory, read even when the
// weed master was not), stops the run "store capacity" (StopReason), the
// coverage noting the sample's numbers. A sample whose capacity values
// (the free and writable volumes, the free bytes) were not all read leaves
// the capacity unknown: StoreUnreadStop of them in a row stop the run
// "store capacity unknown"; one that read them resets the count (a used
// bytes not read is not a capacity unknown).
func (m *blockModel) storeCapacity(r tr.HistoryRecord) {
	if m.storeStop != "" || r.Result["kind"] != "store" || m.storeMaster == "" || m.storeDir == "" ||
		r.Result["weed_master"] != m.storeMaster || r.Result["store_dir"] != m.storeDir {
		return
	}
	n := func(k string) (float64, bool) { v, ok := r.Result[k].(float64); return v, ok }
	free, okFree := n("free_volumes")
	writable, okWritable := n("writable_volumes")
	disk, okDisk := n("disk_free_bytes")
	max, _ := n("max_volumes")
	used, _ := n("used_bytes")
	why := ""
	switch {
	case okFree && okWritable && writable == 0 && free == 0:
		why = "out of writable volumes"
	case okDisk && m.storeFloor > 0 && disk < m.storeFloor*(1<<30):
		why = fmt.Sprintf("its filesystem below the floor of %g GiB", m.storeFloor)
	}
	if why != "" {
		m.storeStop = "store capacity"
		m.notes = append(m.notes, fmt.Sprintf("store capacity: %s (sample seq %d, sweep %v, %v): %v of %v volume slots free, %v writable volumes, %v bytes used, %v bytes free on its filesystem",
			why, r.Seq, r.Result["tick"], r.Result["state"], r.Result["free_volumes"], max, r.Result["writable_volumes"], used, r.Result["disk_free_bytes"]))
		return
	}
	if okFree && okWritable && okDisk {
		m.storeUnread = 0
		return
	}
	m.storeUnread++
	if m.storeUnreadStop > 0 && m.storeUnread >= m.storeUnreadStop {
		m.storeStop = "store capacity unknown"
		m.notes = append(m.notes, fmt.Sprintf("store capacity unknown: %d store samples in a row without their capacity values, the last seq %d, sweep %v: %v",
			m.storeUnread, r.Seq, r.Result["tick"], r.Result["absent"]))
	}
}

// StopReason is the run's stop from the store's capacity (randomrun.Stopper).
func (m *blockModel) StopReason() string { return m.storeStop }

var _ randomrun.Stopper = (*blockModel)(nil)
