package declared

import (
	"bytes"
	"testing"
)

func TestPlaceByListMember(t *testing.T) {
	rows, err := ParsePlacements([]byte(`{"placement": [{"verb": "v", "by": "list_member", "field": "names", "arg": "name",
		"outcomes": {"present_before": "not_placed", "others_lost": "third", "present": "took_effect", "absent": "did_not"}, "cite": "docs/x.md:1"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	p := rows["v"]
	for name, c := range map[string]struct {
		before, after any
		want          string
		ok            bool
	}{
		"present":             {[]any{}, []any{"n"}, PlacedTookEffect, true},
		"absent":              {[]any{"a"}, []any{"a"}, PlacedDidNot, true},
		"others lost":         {[]any{"a"}, []any{"n"}, PlacedThird, true},
		"present before":      {[]any{"n"}, []any{"n"}, PlacedNotPlaced, true},
		"no list before":      {nil, []any{"n"}, PlacedNotPlaced, false},
		"no list after":       {[]any{}, "unreadable", PlacedNotPlaced, false},
		"not a list of names": {[]any{1}, []any{"n"}, PlacedNotPlaced, false},
	} {
		got, why, ok := p.Place("n", map[string]any{"names": c.before}, map[string]any{"names": c.after})
		if got != c.want || ok != c.ok || why == "" {
			t.Errorf("%s: %q %v (%s)", name, got, ok, why)
		}
	}
}

// A head_commit row loads with its own eight cases and no arg, and the
// driver does not place by it (the checker does); outside its vocabulary
// it does not load.
func TestPlaceByHeadCommitRow(t *testing.T) {
	row := func(arg, extra string) []byte {
		return []byte(`{"placement": [{"verb": "cut", "by": "head_commit", "field": "head_diag"` + arg + `,
			"superseded_by": ["cut"], "allowed_between": ["read"],
			"outcomes": {"holder_moved": "not_placed", "holder_changed_unasked": "third", "moved_back": "third", "current_lost": "third", "state_changed": "third",
			"superseded": "superseded", "self_commit": "not_placed", "committed": "took_effect", "session_open": "not_placed"` + extra + `}, "cite": "docs/x.md:1"}]}`)
	}
	rows, err := ParsePlacements(row("", `, "unchanged_idle": "did_not"`))
	if err != nil {
		t.Fatal(err)
	}
	if got, why, ok := rows["cut"].Place("n", map[string]any{}, map[string]any{}); got != PlacedNotPlaced || ok || why == "" {
		t.Errorf("the driver placed a head_commit row: %q %v (%s)", got, ok, why)
	}
	for name, b := range map[string][]byte{
		"an arg":            row(`, "arg": "name"`, `, "unchanged_idle": "did_not"`),
		"a case missing":    row("", ""),
		"a generation case": row("", `, "unchanged_idle": "did_not", "gen_moved": "took_effect"`),
		"another outcome":   row("", `, "unchanged_idle": "maybe"`),
		"no superseded_by":  bytes.Replace(row("", `, "unchanged_idle": "did_not"`), []byte(`"superseded_by": ["cut"], `), nil, 1),
	} {
		if _, err := ParsePlacements(b); err == nil {
			t.Errorf("%s: the row loaded", name)
		}
	}
}
