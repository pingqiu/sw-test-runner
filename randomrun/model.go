// Package randomrun is the generic random-run machine: a seeded generator
// that proposes one typed operation at a time and learns each outcome, the
// run loop that executes the proposals through a product's typed action
// handlers and records them, the fault schedule, replay of a recorded run,
// and the nightly seeds and verdict.
//
// It knows no product. A product describes itself in two parts: its
// operations table (weights, costs and refusal limits, read from the
// product's description files; see Operations), and a Model in its own
// package: the state the generator keeps, the preconditions (which ordinary
// and which negative operations are possible in a state), the effect of each
// outcome on that state, and the coverage cells it defines. The generator
// never judges: the checkers judge the history alone.
//
// The interface is what the first product needs and nothing more.
package randomrun

import (
	"fmt"
	"math/rand/v2"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// ScenarioOnlyExpect is the expect value a written scenario step may declare
// and a generated or random plan never may: expect "not_ok" (an I/O
// expected not to answer ok) excuses that answer in C0, so a model drawing
// it could hide a product failure behind a declaration.
const ScenarioOnlyExpect = "not_ok"

// ProbeSeriesOnlyExpect is the expect value only the probe series declares
// (packs/v3block/probeseries.go, a cut volume's probes after the heal) and
// a generated, random, loop or replayed plan never may: expect
// "recovering" excuses a refusal or no answer in C0 as well.
const ProbeSeriesOnlyExpect = "recovering"

// refusedExpect is why a generated plan may not declare expect v; "" when
// it may.
func refusedExpect(v string) string {
	switch v {
	case ScenarioOnlyExpect:
		return "a written scenario step's only"
	case ProbeSeriesOnlyExpect:
		return "the probe series' only"
	}
	return ""
}

// CheckGenerated refuses an operation of a generated or random plan that
// declares the scenario-only or the probe-series-only expect.
func CheckGenerated(o Op) error {
	if why := refusedExpect(o.Params["expect"]); why != "" {
		return fmt.Errorf("generated operation %s %s declares expect %q: that declaration is %s, never a generated plan's", o.Action, o.Volume, o.Params["expect"], why)
	}
	return nil
}

// Op is one proposed operation: the typed action and its params.
type Op struct {
	No       int               // operation number in the run, from 1
	Action   string            // the typed action
	Volume   string            // the subject it acts on (the history record's volume)
	Params   map[string]string // the action's params
	Negative string            // the limit a negative operation probes; "" for an ordinary one
	Forced   string            // why the model forced it (Before, Due, the tail); "" for a drawn one
}

// Driver is the product's side of executing a proposal. Replay needs only
// this part.
type Driver interface {
	// Version is the generator version recorded in a run's header; faults
	// says a fault schedule is active. A replay accepts exactly these two.
	Version(faults bool) string
	// Calls splits a proposal into the params of each handler call: one call,
	// unless the product records the operation in parts (each part's outcome
	// counts, and the worst is the operation's).
	Calls(o Op) []map[string]string
	// Observe is the observation of one subject. Its handler records what it
	// saw and answers no outcome.
	Observe(subject string) Op
	// Resolution says how an operation answered unknown is resolved at a
	// healthy point: by running check (resolved only when check answers ok;
	// otherwise it stays pending for the next healthy point), or by observing
	// the named subjects ("" names none). Neither means nothing to resolve.
	Resolution(o Op) (check *Op, observe []string)
	// Fault is the operation that runs one fault event.
	Fault(e FaultEvent) Op
	// Healthy is the operation that asks for a healthy point (wait: the
	// seconds it may poll, "" for its default). Its handler records an
	// observation with verb "healthy" and answers healthy="true" at one (the
	// handler verb contract: doc.go).
	Healthy(wait string) Op
	// ValidProcess says whether a fault schedule may name process p.
	ValidProcess(p string) bool
	// MasterOutage names the product's master process and its short-outage
	// bound in seconds (an outage this short interrupts nothing); ok false
	// when the product states none.
	MasterOutage() (master string, maxSeconds int, ok bool)
	// Look is a single-look health record: one look, no wait; its record
	// says so (result.look "single").
	Look() Op
	// OutageRestart is the master's restart in a short outage, bounded by
	// the outage bound.
	OutageRestart() Op
}

// NetCutter is an optional part of a Driver: the longest a network cut may
// last, in seconds, before the run uncuts it early (the guest's
// controller-loss timeout minus the time the heal may take after the
// uncut, so the guest keeps its device through the heal); ok false: no
// bound.
type NetCutter interface {
	NetCutSpan() (seconds int, ok bool)
}

// Withholder is an optional part of a Model: a queued operation (one the
// model asked for before a drawn one, Model.Before, or that drawn one) it
// withholds when its turn comes is dropped, not run: a fault that came
// between (a network cut of its subject's host) makes it one the model
// would not propose now. The model owes a dropped read-back again with the
// next operation that needs it.
type Withholder interface {
	Withhold(o Op) bool
}

// Stopper is an optional part of a Model: a reason the run must propose
// nothing more, from what the model learnt (the block model's "store
// capacity": a capacity sample showing the store full). Asked where a new
// operation would be drawn, like the planned duration; non-empty ends the
// run with that reason (Generator.Ended), the coverage tail and the sweep
// running as at any end.
type Stopper interface {
	StopReason() string
}

// Announcer is an optional part of a Driver: records the model owes the
// history about its own state, each an observe record of client gen with
// its verb and result (the block model's gen_slot: which name holds which
// pool slot). The run drains them after the header, before each
// operation's gen_step and before the coverage, so a record lands before
// the first operation that could follow from it. Announcing draws nothing
// and changes no proposal.
type Announcer interface {
	Announce() []Announcement
}

// Announcement is one record an Announcer owes.
type Announcement struct {
	Verb   string
	Result map[string]any
}

// OpBounder is an optional part of a Driver: the longest an operation may
// take (its declared deadlines, every call and attempt of it), so a cut
// holds its span bound through it; false when none is stated.
type OpBounder interface {
	OpBound(o Op) (time.Duration, bool)
}

// AttemptCounter is an optional part of a Driver: the most attempts a step
// of action may make (a declared rerun's), so a cut's bound counts the
// observations between them; 1 without it.
type AttemptCounter interface {
	MaxAttempts(action string) int
}

// Unrefusable is an optional part of a Driver: an action whose answers are
// never refused (an I/O answers ok or unknown), so no observation follows
// its step unless it is a negative.
type Unrefusable interface {
	NeverRefused(action string) bool
}

// FenceProber is an optional part of a Driver: the operations that probe
// a cut host's fence (FenceProbe), and the fence's seconds after a cut (the
// serving bound): a cut's first probe is held until it has passed.
type FenceProber interface {
	FenceProbe(o Op) bool
	FenceSeconds() int
}

// CutLooker is an optional part of a Driver: a look at the hosts a network
// cut of host leaves serving (an observation, never an operation: it
// answers no outcome and runs no product change), run once in each cut's
// fence hold, before the hold's wait, when its bound fits that wait; the
// wait is then what is left of it, so the first fence probe still runs at
// or after the fence.
type CutLooker interface {
	CutLook(host string) (o Op, bound time.Duration)
}

// Prober is an optional part of a Model: whether the cut host has
// anything to probe now; a cut without is skipped (recorded).
type Prober interface {
	CanProbe() bool
}

// NetCutOpener is an optional part of a Model: the operations a net-cut
// run of pool opens with, which bring a cut host's volume to serve; the
// schedule places no network cut before them (AddNetCuts' from).
type NetCutOpener interface {
	NetCutOpening(pool []string) int
}

// SubjectNamer is an optional part of a Driver: the subjects an operation
// names, observed around a negative or a refusal (default: its Volume).
// An operation on a pair (a restore into a target) names both, so the
// refusal is shown to have changed neither.
type SubjectNamer interface {
	ObserveSubjects(o Op) []string
}

// BeforeObserver is an optional part of a Driver: an operation whose
// subjects are observed once each right before it (an ordinary one; a
// negative has its two before already), so a checker that places its
// unknown answer has a clean observation before it with nothing between.
// The cut's step bound counts that observation.
type BeforeObserver interface {
	ObserveBefore(o Op) bool
}

// AttemptParam is the step param that carries the attempt number to the
// handler of an action with a declared rerun; the handler writes it into
// its record's args. Only the driver sets it.
const AttemptParam = "attempt"

// Rerunner is an optional part of a Driver: the declared rerun of an
// action, where an operator page tells the operator to run the same command
// again for an answer. The driver, not the action, re-issues it: each
// attempt is its own handler call and its own operation (Attempts).
type Rerunner interface {
	// RequestArg names the record arg that carries the request id every
	// attempt of action repeats; "" when action declares no rerun.
	RequestArg(action string) string
	// Rerun says whether the driver issues attempt n+1 after attempt n of
	// action (with params) answered out (the handler's output: value, detail,
	// transport), since the first attempt began, and after what pause. When
	// it does not, why says what ended the attempts ("" for an answer that is
	// not rerun).
	Rerun(action string, params map[string]string, n int, since time.Duration, out map[string]string) (again bool, pause time.Duration, why string)
	// Placeable says whether an unknown of action can be placed by an
	// observation (the product's placement row for its verb): the driver
	// then observes the subject before the first attempt.
	Placeable(action string) bool
	// Place places an unknown attempt of action from the results of the
	// observation before it and the one after it: one of PlacedTookEffect,
	// PlacedDidNot, PlacedThird, PlacedNotPlaced, and why; ok false when it
	// cannot be placed (the names not recorded by both).
	Place(action string, params map[string]string, before, after map[string]any) (outcome, why string, ok bool)
}

// ReplayRerunner is the optional timed replay of a typed answer for an
// admitted request. The whole replay uses one budget from the first such answer.
type ReplayRerunner interface {
	Replay(action string, params, out map[string]string) (budget, spacing time.Duration)
}

// Model is the product's side of proposing: its state, preconditions and
// effects, and its coverage cells.
type Model interface {
	Driver
	// Operations is the product's operations table: default weights, costs.
	Operations() Operations
	// Begin starts the state of a run over the name pool (already checked:
	// non-empty, each name a distinct token); faults says a fault schedule is
	// active. It refuses the model's own bad configuration.
	Begin(pool []string, faults bool) error
	// Header adds the model's own configuration to the run's header.
	Header(h map[string]any)
	// State is a subject's state now: a coverage cell is action|state, taken
	// before the operation.
	State(subject string) string
	// Ordinary lists every operation whose precondition holds now and that the
	// product does not refuse, in a stable order. r is the run's random stream
	// (for choices inside an operation, such as which blocks); next is the
	// number the chosen operation will get.
	Ordinary(r *rand.Rand, next int) []Op
	// Negatives lists operations the product must refuse now, each with its
	// Negative limit set and its expectation in its params, in a stable order.
	Negatives() []Op
	// Before lists the operations to run before a drawn operation o (for
	// example, reading back what a stop would make unreadable), each with
	// Forced set; none: o runs at once.
	Before(o Op) []Op
	// Due lists operations the state makes due now, before the next draw
	// (each with Forced set). A due operation, once learnt, whatever its
	// outcome, is no longer due.
	Due() []Op
	// Learn applies an operation's outcome (ok, refused, unknown) to the state.
	Learn(o Op, outcome string)
	// Resolved says the unknown operations of a subject resolved by a check
	// were resolved at a healthy point.
	Resolved(subject string)
	// Cells lists, per action, the states in which it can be proposed: the
	// cells a run reports as never reached.
	Cells() map[string][]string
	// Observed hands the model each observe record the run's handlers wrote
	// (healthy records, the faults' settled records, observations), in
	// order, after the operation or fault event that wrote it: a model learns
	// what was observed from the record, not from the invoke.
	Observed(r tr.HistoryRecord)
	// FaultRan tells the model a kill or restart of process ran and what it
	// answered (ok, refused, unknown): a subject whose holder the run killed
	// is offered nothing but observation until it serves again.
	FaultRan(action, process, outcome string)
	// KillTarget resolves a scheduled kill at kill time: the process that
	// holds for the scheduled name now, deterministically from the state;
	// ok false when none holds (the kill is skipped).
	KillTarget(scheduled string) (process string, ok bool)
	// OutageWrites lists the writes of a short master outage after operation
	// after: one on every serving subject. Learnt like any outcome.
	OutageWrites(after int) []Op
	// Notes are the model's coverage notes (for example, why a planned
	// window was never exercised), reported in coverage as "notes".
	Notes() []string
	// Tail is the next operation of the coverage tail, run after the last
	// operation (and a fault run's final healthy point) and before the sweep:
	// deterministic from the state, each learnt before the next is asked
	// for; false when the tail is done.
	Tail() (Op, bool)
	// Sweep lists the operations of the end-of-run sweep, in order: reads of
	// every block with acknowledged content of each live subject, and one
	// observation of each subject the checkers need to see last (deleted ones
	// included). They are recorded as ordinary operations, not proposals.
	Sweep() []Op
}

// Clocked is an optional part of a Model: the run's clock, given when the
// run has a planned duration (Config.PlanSeconds): elapsed is the time since
// the run's start (the planned duration's own clock), plan the duration. A
// model may shape what it proposes by them (a product's checkers may judge
// the run's last hours by the load they carried).
type Clocked interface {
	Clock(elapsed func() time.Duration, plan time.Duration)
}

// Pacer is an optional part of a Model: with no operation to offer now
// (nothing queued, due or drawable), the time the model waits before it can
// offer one; ok false: none will come (the pool is exhausted). The run then
// waits on its clock (Runner.Now and Sleep) and asks again; its planned
// duration still ends it. A model paces only on a run's clock (Clocked):
// without one it answers ok false, or the run would wait for ever.
type Pacer interface {
	Pace() (wait time.Duration, ok bool)
}

// FaultCeller is an optional part of a Model: fault cells of its own, each
// with its count; in a run with holder kills each is possible in
// principle, and one counted zero is never reached (cells_never_reached).
type FaultCeller interface {
	FaultCells() map[string]int
}
