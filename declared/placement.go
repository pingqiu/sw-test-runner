package declared

// Placement: how an unknown answer of a verb is placed by the observation
// of its subject after it, against the one before it. One definition, as
// data: a row of the product's placement table (the "placement" rows of its
// checks description), read by the driver here and by the product's checker
// reader. The vocabulary is closed: two ways to place ("by"), each with
// its fixed cases, and five outcomes, each a fixed name.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// The placement outcomes, a fixed enumeration.
const (
	PlacedTookEffect = "took_effect" // the operation took effect
	PlacedDidNot     = "did_not"     // it did not take effect
	PlacedThird      = "third"       // neither: a third state
	PlacedNotPlaced  = "not_placed"  // the observations cannot place it
	// PlacedSuperseded: a later committing operation with a known outcome
	// lies between, and explains the state; resolved.
	PlacedSuperseded = "superseded"
)

// PlacementOutcomes is the enumeration, in order.
var PlacementOutcomes = []string{PlacedTookEffect, PlacedDidNot, PlacedThird, PlacedNotPlaced, PlacedSuperseded}

// PlaceByListMember: the observation's list
// Field holds the names a request of the verb creates, and the request's Arg
// is the name it creates (membership of that name in that list). The cases, each mapped to an outcome by the row:
// present_before (the name is already in the list before the request),
// others_lost (a name of the list before is gone after), present (the name
// is in the list after), absent (it is not).
const PlaceByListMember = "list_member"

// PlaceByHeadCommit: an unknown commit of HEAD (a cut) by the HEAD fields
// the observation records in Field (head_diag: Position, Current,
// Activity), against the observation right before it, read from the next
// observations after it; never by HEAD's generation. The product's
// checker reader places it (its cases: holder_moved, moved_back,
// holder_changed_unasked, current_lost, state_changed, superseded, self_commit, committed,
// session_open, unchanged_idle); the driver re-issues no such verb and does
// not place it. Its row names no Arg; it names the verbs that supersede it
// (SupersededBy) and the verbs that may lie between (AllowedBetween).
const PlaceByHeadCommit = "head_commit"

// placeCases are each way's cases, in the order they are decided.
var placeCases = map[string][]string{
	PlaceByListMember: {"present_before", "others_lost", "present", "absent"},
	PlaceByHeadCommit: {"holder_moved", "holder_changed_unasked", "moved_back", "current_lost", "state_changed", "superseded", "self_commit", "committed", "session_open", "unchanged_idle"},
}

// Placement is one row of the placement table.
type Placement struct {
	Verb     string            `json:"verb"`
	By       string            `json:"by"`
	Field    string            `json:"field"`
	Arg      string            `json:"arg"`
	Outcomes map[string]string `json:"outcomes"`
	Cite     string            `json:"cite"`
	What     string            `json:"what,omitempty"`
	// head_commit only: the committing verbs whose known outcome between
	// supersedes it, and the verbs that may lie between it and the
	// observation that places it.
	SupersededBy   []string `json:"superseded_by,omitempty"`
	AllowedBetween []string `json:"allowed_between,omitempty"`
}

// ParsePlacements reads the "placement" rows of a checks description (its
// other keys are not read here), by verb. A row outside the closed
// vocabulary does not load: another key, another "by", a case missing or
// added, an outcome outside the enumeration, two rows of one verb.
func ParsePlacements(b []byte) (map[string]*Placement, error) {
	var d struct {
		Placement []json.RawMessage `json:"placement"`
	}
	if err := json.Unmarshal(b, &d); err != nil {
		return nil, fmt.Errorf("placement: %w", err)
	}
	out := map[string]*Placement{}
	for i, raw := range d.Placement {
		var p Placement
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&p); err != nil {
			return nil, fmt.Errorf("placement row %d: %w", i, err)
		}
		if err := p.check(); err != nil {
			return nil, fmt.Errorf("placement row %d (%s): %w", i, p.Verb, err)
		}
		if out[p.Verb] != nil {
			return nil, fmt.Errorf("placement row %d: a second row of verb %q", i, p.Verb)
		}
		out[p.Verb] = &p
	}
	return out, nil
}

func (p *Placement) check() error {
	cases, ok := placeCases[p.By]
	if !ok {
		return fmt.Errorf("by %q; the ways to place are %q and %q", p.By, PlaceByListMember, PlaceByHeadCommit)
	}
	if p.Verb == "" || p.Field == "" || !pageCite.MatchString(p.Cite) {
		return fmt.Errorf("a row needs its verb, field and the page line it rests on (cite docs/<page>.md:<line>)")
	}
	if (p.By == PlaceByListMember) != (p.Arg != "") {
		return fmt.Errorf("by %q: arg %q (a list_member row names the request's arg, a head_commit row none)", p.By, p.Arg)
	}
	if (p.By == PlaceByHeadCommit) != (len(p.SupersededBy) > 0 && len(p.AllowedBetween) > 0) || (p.By == PlaceByListMember && (p.SupersededBy != nil || p.AllowedBetween != nil)) {
		return fmt.Errorf("by %q: superseded_by %v, allowed_between %v (a head_commit row names both, a list_member row neither)", p.By, p.SupersededBy, p.AllowedBetween)
	}
	if len(p.Outcomes) != len(cases) {
		return fmt.Errorf("outcomes %v; want exactly the cases %s", p.Outcomes, strings.Join(cases, ", "))
	}
	for _, c := range cases {
		o, ok := p.Outcomes[c]
		if !ok {
			return fmt.Errorf("outcomes: no case %q", c)
		}
		if !slices.Contains(PlacementOutcomes, o) {
			return fmt.Errorf("outcome %q of case %q is not one of %s", o, c, strings.Join(PlacementOutcomes, ", "))
		}
	}
	return nil
}

// Place places the request that created name from the two observations'
// results (before: the observation before it; after: the one after it):
// the outcome and why. Either observation without the list Part (or not a
// list of names) cannot place it: PlacedNotPlaced, and ok is false (the
// list was not recorded, so nothing is decided from it).
func (p *Placement) Place(name string, before, after map[string]any) (outcome, why string, ok bool) {
	if p.By != PlaceByListMember {
		return PlacedNotPlaced, fmt.Sprintf("by %s: placed by the checker, not the driver", p.By), false
	}
	bn, okb := nameList(before[p.Field])
	an, oka := nameList(after[p.Field])
	if !okb || !oka {
		return PlacedNotPlaced, fmt.Sprintf("%s not recorded as a list by both observations", p.Field), false
	}
	var lost []string
	for _, n := range bn {
		if !slices.Contains(an, n) {
			lost = append(lost, n)
		}
	}
	c := "absent"
	switch {
	case slices.Contains(bn, name):
		c = "present_before"
	case len(lost) > 0:
		c = "others_lost"
	case slices.Contains(an, name):
		c = "present"
	}
	why = fmt.Sprintf("by %s: %q %s", p.By, name, c)
	if c == "others_lost" {
		why = fmt.Sprintf("by %s: others lost: %s", p.By, strings.Join(lost, ", "))
	}
	return p.Outcomes[c], why, true
}

// nameList reads a list of names from a decoded observation part.
func nameList(v any) ([]string, bool) {
	switch l := v.(type) {
	case []string:
		return l, true
	case []any:
		out := make([]string, 0, len(l))
		for _, x := range l {
			s, ok := x.(string)
			if !ok {
				return nil, false
			}
			out = append(out, s)
		}
		return out, true
	}
	return nil, false
}
