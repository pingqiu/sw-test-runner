package main

import "context"

// product is the driver's port to the product. The runner side of the driver
// (this package as the runner builds it) never imports the product: the
// implementation is product.go (//go:build ignore), compiled only inside the
// run's PRODUCT_SRC checkout by scenarios/m1/build-m1filer.sh, the way the
// v3block pack builds v3ctl. Every method is one product call (or one
// product operation with its Filer / Blobs sub-calls), typed ok / refused /
// unknown by the product side from the product's own sentinels.
type product interface {
	// VolumeDir is the k-th volume's directory under the base, and ChunkKey
	// the chunk's path under it, both by the product's layout functions.
	VolumeDir(k int) string
	ChunkKey(k int, idx uint64) string
	// CreateVolume: BCatalog.CreateVolume (layout.CreateVolume), no master.
	CreateVolume(ctx context.Context, k int) answer
	// CreateChunk: LayoutStore.Create of the chunk's tiny payload.
	CreateChunk(ctx context.Context, k int, idx uint64) answer
	// StatChunk: LayoutStore.Stat; a missing chunk is unknown, not_found.
	StatChunk(ctx context.Context, k int, idx uint64) answer
	// ReadHead: LayoutStore.ReadHead.
	ReadHead(ctx context.Context, k int) (headView, answer)
	// UpdateHead: LayoutStore.UpdateHead(expectedGen, h, the cut's cause).
	UpdateHead(ctx context.Context, k int, h headView, expectedGen uint64) answer
	// ListShards lists the pool's shard directories (Filer.ListEntries, one page).
	ListShards(ctx context.Context, k int, after string, limit int) ([]string, answer)
	// ListShard: LayoutStore.ListChunkCandidates, one page.
	ListShard(ctx context.Context, k int, shard uint64, after string, limit int) ([]listed, answer)
	// DeleteVolume: one sweep of BCatalog.DeleteVolume with a stand-in
	// authority (no master). progress sees the listing (objects) and each
	// object done; sub sees every Filer / Blobs sub-call. transient is the
	// product CLI's retry rule (a deadline or an unavailable filer).
	DeleteVolume(ctx context.Context, k int, progress func(objects int, done bool), sub func(method string, ns int64, outcome string)) (a answer, transient bool)
	// Authority names the delete's authority, recorded per delete.
	Authority() string
}

// answer is one product call's typed outcome, with its product sub-calls.
type answer struct {
	Outcome string
	Reason  string
	Err     string
	Sub     []subRec
}

// headView is a HEAD as read: its generation and state (live, deleting,
// deleted); v is the product's own value, passed back unchanged.
type headView struct {
	Gen   uint64
	State string
	v     any
}

// listed is one chunk a shard listing named: its index, its name, and
// whether it is this run's chunk (its name is the product's name of this
// run's payload for that index).
type listed struct {
	Index uint64
	Name  string
	Ours  bool
}

// Outcomes of one operation, typed from the product's own answer.
const (
	outOK      = "ok"
	outRefused = "refused"
	outUnknown = "unknown"
)

// Head states as the product names them (layout.State*); live is "".
const (
	stateDeleting = "deleting"
	stateDeleted  = "deleted"
)

// openProduct opens the product side; product.go sets it. The runner's own
// build of this package has none: only env and evict run there.
var openProduct func(cfg config) (product, func() error, error)

// productSHA is the PRODUCT_SRC commit the binary was built from, set at
// build time (-ldflags -X main.productSHA=...).
var productSHA = "not reported"
