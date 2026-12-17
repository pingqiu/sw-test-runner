package testrunner

import (
	"context"
	"fmt"
	"time"
)

// ActionContext provides action handlers with access to the scenario's
// infrastructure (nodes, targets) and variable store.
type ActionContext struct {
	approved    *ApprovedRun // populated only by ApprovedRun.Execute
	Scenario    *Scenario
	Nodes       map[string]NodeRunner
	Targets     map[string]TargetRunner
	Vars        map[string]string
	Log         func(format string, args ...interface{})
	Coordinator *Coordinator // non-nil when running in coordinator mode
	TempRoot    string       // per-run temp directory on remote nodes (T6)

	// Bundle is the active run bundle, when one was created. Optional;
	// actions must tolerate a nil Bundle (e.g. unit tests, --no-bundle).
	// Build/render actions use Bundle.RecordImage / Bundle.RecordBinary
	// to populate provenance.json.
	Bundle *RunBundle

	// History is the run's history file (S2), opened in the bundle by the
	// CLI. Typed operations record into it; nil without a bundle, and an
	// action that records refuses to run without one.
	History *History

	// Safety is shared typed custody, not serialized in the variable map.
	// The approved worker adapter supplies the verified SSH scope; legacy paths
	// must not infer authority from YAML, Vars or the tier name.
	Safety *RunScope
	// FaultPlans are immutable, manifest-bound providers supplied by the pack.
	FaultPlans map[string]WitnessedFault
	// Actor is the running step's declared actor (its "actor" param), set
	// by the engine for the step's duration: the provenance its invocations
	// record. Empty: the step declared none.
	Actor string
}

// NodeRunner abstracts remote command execution (implemented by infra.Node).
type NodeRunner interface {
	Run(ctx context.Context, cmd string) (stdout, stderr string, exitCode int, err error)
	RunRoot(ctx context.Context, cmd string) (stdout, stderr string, exitCode int, err error)
	Upload(local, remote string) error
	Close()
}

// TargetRunner abstracts iSCSI target lifecycle (implemented by infra.HATarget).
type TargetRunner interface {
	Start(ctx context.Context, create bool) error
	Stop(ctx context.Context) error
	Kill9() error
	CollectLog() (string, error)
	Cleanup(ctx context.Context)
	PID() int
	VolFilePath() string
}

// HATargetRunner extends TargetRunner with HA admin operations.
type HATargetRunner interface {
	TargetRunner
	Assign(ctx context.Context, epoch uint64, role uint32, leaseTTLMs uint32) error
	Status(ctx context.Context) (*StatusResult, error)
	SetReplica(ctx context.Context, dataAddr, ctrlAddr string) error
	WaitForRole(ctx context.Context, expectedRole string) error
	WaitForLSN(ctx context.Context, minLSN uint64) error
	StartRebuildEndpoint(ctx context.Context, listenAddr string) error
	StartRebuildClient(ctx context.Context, rebuildAddr string, epoch uint64) error
	StopRebuildEndpoint(ctx context.Context) error
}

// StatusResult mirrors the JSON from GET /status.
type StatusResult struct {
	Epoch      uint64 `json:"epoch"`
	Role       string `json:"role"`
	WALHeadLSN uint64 `json:"wal_head_lsn"`
	HasLease   bool   `json:"has_lease"`
	Healthy    bool   `json:"healthy"`
}

// ActionHandler executes a single action type.
type ActionHandler interface {
	Execute(ctx context.Context, actx *ActionContext, act Action) (map[string]string, error)
}

// ActionHandlerFunc adapts a function to the ActionHandler interface.
type ActionHandlerFunc func(ctx context.Context, actx *ActionContext, act Action) (map[string]string, error)

func (f ActionHandlerFunc) Execute(ctx context.Context, actx *ActionContext, act Action) (map[string]string, error) {
	return f(ctx, actx, act)
}

// Tier constants for action classification.
const (
	TierCore   = "core"   // exec, sleep, assert_*, print
	TierBlock  = "block"  // start_target, iscsi_*, dd_*, fio_*, assign, metrics...
	TierDevOps = "devops" // start_weed_master, start_weed_volume, cluster_status...
	TierChaos  = "chaos"  // inject_netem, inject_partition, fill_disk, corrupt_wal
)

type actionEntry struct {
	handler  ActionHandler
	tier     string
	mutating bool
	required []string // required Action.Params keys; checked by ValidateAgainstRegistry
	// vars: the run vars the action reads, as alternatives (one set of
	// them all set is enough); checked by ValidateVars at load.
	vars [][]string
}

// Registry maps action names to handlers with tier-based gating.
type Registry struct {
	handlers     map[string]actionEntry
	EnabledTiers map[string]bool // nil or empty = all tiers allowed

	// AllowMutating gates actions registered via RegisterMutating /
	// RegisterMutatingFunc. When false (default), Get refuses to
	// return a mutating handler. The CLI sets this to true when the
	// operator passes --allow-mutating; CI defaults to refusing.
	AllowMutating bool

	leaseEnvelope LeaseEnvelopeFunc

	// scenarioChecks: a pack's whole-scenario rules (AddScenarioCheck),
	// run by ValidateVars at load, so every load path refuses a scenario
	// that breaks one.
	scenarioChecks []func(*Scenario) []error
}

// AddScenarioCheck adds a whole-scenario rule a pack states (a step one
// action needs elsewhere in the scenario, say): ValidateVars runs it at load
// and refuses the scenario on any problem it returns.
func (r *Registry) AddScenarioCheck(check func(*Scenario) []error) {
	r.scenarioChecks = append(r.scenarioChecks, check)
}

// NewRegistry creates an empty registry.
func NewRegistry() *Registry {
	return &Registry{handlers: make(map[string]actionEntry)}
}

// Register adds a handler for an action name with a tier.
func (r *Registry) Register(name, tier string, h ActionHandler) {
	r.handlers[name] = actionEntry{handler: h, tier: tier}
}

// RegisterFunc adds a function handler for an action name with a tier.
func (r *Registry) RegisterFunc(name, tier string, f ActionHandlerFunc) {
	r.handlers[name] = actionEntry{handler: f, tier: tier}
}

// RegisterMutating adds a handler that produces effects beyond the
// run sandbox: pushing images to a registry, deleting shared
// resources, modifying production infrastructure, etc. The runner
// refuses to execute these unless invoked with --allow-mutating.
func (r *Registry) RegisterMutating(name, tier string, h ActionHandler) {
	r.handlers[name] = actionEntry{handler: h, tier: tier, mutating: true}
}

// RegisterMutatingFunc is the function variant of RegisterMutating.
func (r *Registry) RegisterMutatingFunc(name, tier string, f ActionHandlerFunc) {
	r.handlers[name] = actionEntry{handler: f, tier: tier, mutating: true}
}

// LeaseEnvelopeFunc is a pack's trusted judgement, made before any worker
// lease is written, of how long the pinned run may hold the lab. It sees the
// captured pinned inputs with the DECLARED deployment files and boots (which
// readback must later equal). An error, or anything up to WorkerEnvelope,
// keeps the ten-minute envelope; core caps any longer answer at SoakHorizon.
type LeaseEnvelopeFunc func(PackInputs) (time.Duration, error)

// RegisterLeaseEnvelope installs the pack's envelope judgement (one per registry).
func (r *Registry) RegisterLeaseEnvelope(f LeaseEnvelopeFunc) { r.leaseEnvelope = f }

// IsMutating reports whether the named action is registered as
// mutating. Used by validate to surface mutating actions in a
// scenario before run time.
func (r *Registry) IsMutating(name string) bool {
	if entry, ok := r.handlers[name]; ok {
		return entry.mutating
	}
	return false
}

// SetRequiredParams records the set of params an action requires.
// Validation reports a missing required param as an error, fail-fast,
// before the run starts. Call after Register / RegisterFunc /
// RegisterMutating; safe to call multiple times (last wins).
func (r *Registry) SetRequiredParams(name string, required []string) {
	if entry, ok := r.handlers[name]; ok {
		entry.required = append([]string(nil), required...)
		r.handlers[name] = entry
	}
}

// SetRequiredVars records the run vars an action reads that no step
// param carries: anyOf lists alternatives, and one alternative whose vars
// are all set is enough. ValidateVars refuses a scenario at load, before
// any step runs, when none is. Call after Register; last wins.
func (r *Registry) SetRequiredVars(name string, anyOf [][]string) {
	if entry, ok := r.handlers[name]; ok {
		entry.vars = nil
		for _, set := range anyOf {
			entry.vars = append(entry.vars, append([]string(nil), set...))
		}
		r.handlers[name] = entry
	}
}

// RequiredVars returns the registered var alternatives of an action, or nil.
func (r *Registry) RequiredVars(name string) [][]string {
	entry, ok := r.handlers[name]
	if !ok {
		return nil
	}
	var out [][]string
	for _, set := range entry.vars {
		out = append(out, append([]string(nil), set...))
	}
	return out
}

// RequiredParams returns the registered required-param list for an
// action, or nil. Used by ValidateAgainstRegistry. Returns a defensive
// copy so callers can't mutate the registry's internal slice.
func (r *Registry) RequiredParams(name string) []string {
	if entry, ok := r.handlers[name]; ok {
		if entry.required == nil {
			return nil
		}
		out := make([]string, len(entry.required))
		copy(out, entry.required)
		return out
	}
	return nil
}

// Has reports whether name is registered (regardless of tier gating
// or mutating state).
func (r *Registry) Has(name string) bool {
	_, ok := r.handlers[name]
	return ok
}

// EnableTiers sets which tiers are allowed. Pass nil or empty to allow all.
func (r *Registry) EnableTiers(tiers []string) {
	if len(tiers) == 0 {
		r.EnabledTiers = nil
		return
	}
	r.EnabledTiers = make(map[string]bool, len(tiers))
	for _, t := range tiers {
		r.EnabledTiers[t] = true
	}
}

// Get returns the handler for an action name, or an error.
// Returns an error if the action's tier is not enabled, or if the
// action is mutating and AllowMutating is false.
func (r *Registry) Get(name string) (ActionHandler, error) {
	entry, ok := r.handlers[name]
	if !ok {
		return nil, fmt.Errorf("unknown action: %q", name)
	}
	if len(r.EnabledTiers) > 0 && !r.EnabledTiers[entry.tier] {
		return nil, fmt.Errorf("action %q requires tier %q (enabled: %v)", name, entry.tier, r.tierList())
	}
	if entry.mutating && !r.AllowMutating {
		return nil, fmt.Errorf("action %q is mutating; rerun with --allow-mutating to execute", name)
	}
	return entry.handler, nil
}

// List returns all registered action names (respecting tier gating).
func (r *Registry) List() []string {
	names := make([]string, 0, len(r.handlers))
	for name, entry := range r.handlers {
		if len(r.EnabledTiers) > 0 && !r.EnabledTiers[entry.tier] {
			continue
		}
		names = append(names, name)
	}
	return names
}

// ListByTier returns action names grouped by tier.
func (r *Registry) ListByTier() map[string][]string {
	result := make(map[string][]string)
	for name, entry := range r.handlers {
		result[entry.tier] = append(result[entry.tier], name)
	}
	return result
}

// ActionTier returns the tier for a registered action, or "" if not found.
func (r *Registry) ActionTier(name string) string {
	if entry, ok := r.handlers[name]; ok {
		return entry.tier
	}
	return ""
}

func (r *Registry) tierList() []string {
	list := make([]string, 0, len(r.EnabledTiers))
	for t := range r.EnabledTiers {
		list = append(list, t)
	}
	return list
}
