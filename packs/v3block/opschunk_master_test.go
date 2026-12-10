package v3block

import "testing"

// A retain whose volume the master cannot resolve is refused: ops chunk
// retain resolves --volume at the master (cmd/sw-block/chunk_b.go:103-117,
// its error "resolve --volume %q at the master: ...", :114) in
// bCommand.run's refs step (:154), before the catalog is opened (:163): no
// catalog, no start probe, no retain pass, and the process ends, so nothing
// finishes it later (product faf420c1). A 24 h soak met it at every master
// kill that fell on a session retirement, and C6 has no rule to place an
// unknown retain. A remote_unavailable from the retain pass itself (the
// filer, after the catalog opened) stays unknown. The same holds for every
// runner verb whose ops chunk command resolves in that refs step
// (retain_policy, release, snapshot-delete, volume-delete). Red controls:
// the filer's remote_unavailable on each; the same text on the verbs that
// do not resolve through vol.ref (cut, snapshot, restore) stays unknown.
func TestOpsChunkMasterUnreachableIsRefused(t *testing.T) {
	tab, err := loadOutcomes(outcomesJSON)
	if err != nil {
		t.Fatal(err)
	}
	master := `remote_unavailable: resolve --volume "sv" at the master: rpc error: code = Unavailable desc = connection error: desc = "transport: Error while dialing: dial tcp 127.0.0.1:21003: connect: connection refused"`
	filer := `remote_unavailable: read HEAD of sv-0a5a8431: filer 127.0.0.1:21002: connection refused`
	for _, c := range []struct {
		p       opPath
		message string
		want    string
	}{
		// Every runner verb whose ops chunk command resolves its volume in
		// bCommand.run's refs step: refused at the master, unknown after.
		{opPath{"retain", "ops chunk retain"}, master, "refused"},
		{opPath{"retain", "ops chunk retain"}, filer, "unknown"},
		{opPath{"retain_policy", "ops chunk retain"}, master, "refused"},
		{opPath{"retain_policy", "ops chunk retain"}, filer, "unknown"},
		{opPath{"release", "ops chunk release"}, master, "refused"},
		{opPath{"release", "ops chunk release"}, filer, "unknown"},
		{opPath{"snapshot_delete", "ops chunk snapshot-delete"}, master, "refused"},
		{opPath{"snapshot_delete", "ops chunk snapshot-delete"}, filer, "unknown"},
		{opPath{"delete", "ops chunk volume-delete"}, master, "refused"},
		{opPath{"delete", "ops chunk volume-delete"}, filer, "unknown"},
		// Not through vol.ref (cut and snapshot: chunk.go's own commands;
		// restore: the master's create runs first, cmd/sw-block/chunk_b.go:374-410):
		// no row, unknown.
		{opPath{"cut", "ops chunk cut"}, master, "unknown"},
		{opPath{"snapshot", "ops chunk snapshot"}, master, "unknown"},
		{opPath{"restore", "ops chunk restore"}, master, "unknown"},
	} {
		if got, _ := tab.decide(c.p, "remote_unavailable", c.message); got != c.want {
			t.Errorf("%s %q remote_unavailable %.60q: %s, want %s", c.p.action, c.p.path, c.message, got, c.want)
		}
	}
}
