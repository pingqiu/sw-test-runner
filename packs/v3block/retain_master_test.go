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
// filer, after the catalog opened) stays unknown. Red controls: the filer's
// remote_unavailable, and the same text on another verb.
func TestRetainMasterUnreachableIsRefused(t *testing.T) {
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
		{opPath{"retain", "ops chunk retain"}, master, "refused"},
		{opPath{"retain", "ops chunk retain"}, filer, "unknown"},
		{opPath{"snapshot_delete", "ops chunk snapshot-delete"}, master, "unknown"},
	} {
		if got, _ := tab.decide(c.p, "remote_unavailable", c.message); got != c.want {
			t.Errorf("%s %q remote_unavailable %.60q: %s, want %s", c.p.action, c.p.path, c.message, got, c.want)
		}
	}
}
