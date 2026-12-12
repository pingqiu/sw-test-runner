package declared

// Declared observations. An observation (kind "observe") is a sequence of
// read-only steps, each a command whose answer a declared reader turns into
// result fields; the action writes ONE observe record with them and has no
// outcome. Which fields a product's observation has, and how each is read
// from an answer, is data:
//
//   - "json_object": stdout is a JSON object decoded against a typed schema
//     exactly as encoding/json decodes a struct of those fields (keys match
//     case-insensitively; a value of the wrong type makes the answer
//     unreadable). Fields maps it to result fields; Require names a path
//     that must hold a value; OnUnreadable, OnFailure (exit not 0) and
//     OnNotRun (the command could not run) give the fields otherwise.
//   - "lines": when the command ran, Into is {"exit": code, "text": the
//     first Lines lines of stdout}, and with StderrLines also "stderr": the
//     first StderrLines lines of stderr. Fields, templates only (the step's
//     params: what was asked, such as a depth), are written beside it
//     whatever the answer.
//   - "json_strings": stdout is a JSON list of strings, into Into; when the
//     command fails or the answer is not such a list, ErrorInto is Error.
//
// A step's When skips it, as does any condition of WhenAll that does not
// hold (every one must); a derived value, or a computed configuration
// key, a step names that cannot be had puts its error in the step's ErrorInto and the command does not
// run.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// StableRead is an observation's bracketed read taken with no counted write
// across it. The steps Before, Read (in order) and After are consecutive
// steps of the observation; they run together, and run again (the same
// reads, repeated: still an observation, no write) while the result fields
// BeforeField and AfterField, the two counter reads around Read, differ on
// any of the keys Compare, at most MaxAttempts times in all (1 to 3). The
// record keeps the fields of the first agreeing attempt, or of the last; Into
// holds {"attempts": n}, with "unstable": true when no attempt agreed. When
// either counter field is not an object (a read failed or was skipped) there
// is nothing to compare: the bracket runs once and Into is not written. The
// AfterField is a check, not a fact of the observation: it is not recorded.
// Each bracketed step counts MaxAttempts runs in the action's bound
// (StepRuns).
type StableRead struct {
	Before      string   `json:"before"`
	Read        []string `json:"read"`
	After       string   `json:"after"`
	BeforeField string   `json:"before_field"`
	AfterField  string   `json:"after_field"`
	Compare     []string `json:"compare"`
	MaxAttempts int      `json:"max_attempts"`
	Into        string   `json:"into"`
	Cite        string   `json:"cite"`
	Why         string   `json:"why"`
}

// stableMaxAttempts bounds a stable read's attempts.
const stableMaxAttempts = 3

// bracket is the stable read's first and last step indexes, or -1, -1.
func (a *Action) bracket() (int, int) {
	s := a.StableRead
	if s == nil {
		return -1, -1
	}
	idx := map[string]int{}
	for i, st := range a.Steps {
		idx[st.Name] = i
	}
	b, okB := idx[s.Before]
	e, okE := idx[s.After]
	if !okB || !okE {
		return -1, -1
	}
	return b, e
}

// StepRuns is how many times the observation may run its step name: the
// stable read's MaxAttempts for a bracketed step, else 1.
func (a *Action) StepRuns(name string) int {
	b, e := a.bracket()
	for i := b; b >= 0 && i <= e; i++ {
		if a.Steps[i].Name == name {
			return a.StableRead.MaxAttempts
		}
	}
	return 1
}

// checkStable checks a stable read: its steps exist and are consecutive
// (Before, then Read in order, then After), its fields and compared keys are
// named, its attempts 1 to stableMaxAttempts, its cite and why given.
func (a *Action) checkStable() error {
	s := a.StableRead
	if s == nil {
		return nil
	}
	if len(s.Read) == 0 || len(s.Compare) == 0 || s.BeforeField == "" || s.AfterField == "" || s.BeforeField == s.AfterField || s.Into == "" ||
		strings.TrimSpace(s.Cite) == "" || strings.TrimSpace(s.Why) == "" || s.MaxAttempts < 1 || s.MaxAttempts > stableMaxAttempts {
		return fmt.Errorf("stable_read: read and compare non-empty, two distinct fields, into, cite, why, and 1 to %d attempts are required", stableMaxAttempts)
	}
	b, e := a.bracket()
	if b < 0 || e != b+len(s.Read)+1 {
		return errors.New("stable_read: before, read and after must be consecutive steps of the observation, in that order")
	}
	for k, name := range s.Read {
		if a.Steps[b+1+k].Name != name {
			return fmt.Errorf("stable_read: step %d is %s, not %s", b+1+k, a.Steps[b+1+k].Name, name)
		}
	}
	return nil
}

// Step is one read of an observation.
type Step struct {
	// Netns, when it expands to a name, runs the step's commands inside that
	// network namespace (netns.go).
	Netns                 string `json:"netns,omitempty"`
	Name                  string `json:"name"`
	When                  *Cond  `json:"when,omitempty"`
	WhenAll               []Cond `json:"when_all,omitempty"`
	Command               []Word `json:"command"`
	RunnerDeadlineSeconds int    `json:"runner_deadline_seconds"`
	// PlusParam, when set, grows the step's runner deadline by an int step
	// param in units of UnitSeconds (its default when absent): a command
	// whose own bound is that param (a --timeout in minutes) keeps the
	// runner's deadline above it.
	PlusParam *StepPlus `json:"plus_param,omitempty"`
	Cite      string    `json:"cite"`
	Read      Read      `json:"read"`
}

// StepPlus is an int step param added to an observation step's runner
// deadline, UnitSeconds seconds per unit (Default when absent).
type StepPlus struct {
	Name        string `json:"name"`
	Default     int    `json:"default"`
	UnitSeconds int    `json:"unit_seconds"`
}

// Deadline is the step's runner deadline for a step whose params have the
// values vals: its declared seconds plus PlusParam's. A value whose deadline
// would not fit in a time.Duration gives the longest one (DeadlineChecked
// refuses it; the observation checks every step before any runs).
func (st *Step) Deadline(vals map[string]string) time.Duration {
	d, err := st.DeadlineChecked(vals)
	if err != nil {
		return time.Duration(math.MaxInt64)
	}
	return d
}

// DeadlineChecked is Deadline with checked arithmetic: an error when the
// base plus the param times unit_seconds overflows a time.Duration.
func (st *Step) DeadlineChecked(vals map[string]string) (time.Duration, error) {
	n := 0
	if p := st.PlusParam; p != nil {
		v, err := strconv.Atoi(vals[p.Name])
		if err != nil {
			v = p.Default
		}
		n = max(v, 0)
	}
	return stepDeadline(st.RunnerDeadlineSeconds, n, st.PlusParam)
}

// stepDeadline is base seconds plus n units of p, checked: an error when
// it overflows a time.Duration.
func stepDeadline(base, n int, p *StepPlus) (time.Duration, error) {
	limit := int64(math.MaxInt64 / int64(time.Second))
	b, total := int64(base), int64(base)
	if p != nil && n > 0 {
		u := int64(p.UnitSeconds)
		if u > 0 && int64(n) > (limit-b)/u {
			return 0, fmt.Errorf("runner deadline of %d s plus %d x %d s overflows", base, n, u)
		}
		total = b + int64(n)*u
	}
	if total > limit {
		return 0, fmt.Errorf("runner deadline of %d s overflows", total)
	}
	return time.Duration(total) * time.Second, nil
}

// Read turns one step's answer into result fields.
type Read struct {
	Kind string `json:"kind"`
	// json_object
	Schema       map[string]json.RawMessage `json:"schema,omitempty"`
	Require      string                     `json:"require,omitempty"`
	Fields       map[string]Out             `json:"fields,omitempty"`
	OnUnreadable map[string]Out             `json:"on_unreadable,omitempty"`
	OnFailure    map[string]Out             `json:"on_failure,omitempty"`
	OnNotRun     map[string]Out             `json:"on_not_run,omitempty"`
	// FailureBody is the schema of stdout on a failure ({{body.<field>}}),
	// decoded leniently.
	FailureBody map[string]json.RawMessage `json:"failure_body,omitempty"`
	// lines, json_strings
	Into        string `json:"into,omitempty"`
	Lines       int    `json:"lines,omitempty"`
	StderrLines int    `json:"stderr_lines,omitempty"`
	// StderrWhy says why stderr is kept (documentation).
	StderrWhy string `json:"stderr_why,omitempty"`
	ErrorInto string `json:"error_into,omitempty"`
	Error     string `json:"error,omitempty"`
}

// Out is one result field: a template (a string); {"value": path}, the
// decoded value at path; {"int": template}; {"sorted_keys": path}, the
// sorted keys of the object at path ([] when it is null); or {"object":
// {...}} of such fields.
type Out struct {
	Template   *string
	Value      string
	Int        string
	SortedKeys string
	Object     map[string]Out
}

func (o *Out) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		o.Template = &s
		return nil
	}
	var x struct {
		Value      string         `json:"value"`
		Int        string         `json:"int"`
		SortedKeys string         `json:"sorted_keys"`
		Object     map[string]Out `json:"object"`
	}
	if err := strict(b, &x); err != nil {
		return err
	}
	n := 0
	for _, set := range []bool{x.Value != "", x.Int != "", x.SortedKeys != "", x.Object != nil} {
		if set {
			n++
		}
	}
	if n != 1 {
		return errors.New("a result field is a template, or exactly one of value, int, sorted_keys, object")
	}
	o.Value, o.Int, o.SortedKeys, o.Object = x.Value, x.Int, x.SortedKeys, x.Object
	return nil
}

// Derived is a value looked up in a table, named {{derived.<name>}}: its
// one kind is "map", the row Map has for the expanded From; a value with
// no row is Error. A description computes nothing else: a value a function
// of others would give is the product's to compute (Executor.Compute, or
// a subject's field).
type Derived struct {
	Kind  string            `json:"kind"`
	From  string            `json:"from"`
	Error string            `json:"error,omitempty"`
	Map   map[string]string `json:"map,omitempty"`
}

// checkDerived checks derived values: a map over defined names.
func checkDerived(ds map[string]Derived, base func(string) error) error {
	for k, d := range ds {
		if d.Kind != "map" {
			return fmt.Errorf("derived %s: kind %q; a derived value is a map (a lookup table)", k, d.Kind)
		}
		if len(d.Map) == 0 || d.Error == "" {
			return fmt.Errorf("derived %s: a map needs its rows and its error", k)
		}
		if err := base(d.From); err != nil {
			return fmt.Errorf("derived %s: %w", k, err)
		}
	}
	return nil
}

func (d Derived) compute(s *scope) (string, error) {
	from, err := s.expand(d.From)
	if err != nil {
		return "", err
	}
	v, ok := d.Map[from]
	if !ok {
		return "", errors.New(d.Error)
	}
	return v, nil
}

// structType builds the Go struct type of a schema: "string", "int",
// "uint", "bool", "object" (any object: its keys), or a nested schema
// object (a pointer, so null and absent are nil).
func structType(schema map[string]json.RawMessage) (reflect.Type, error) {
	names := make([]string, 0, len(schema))
	for k := range schema {
		names = append(names, k)
	}
	sort.Strings(names)
	var fields []reflect.StructField
	for i, k := range names {
		var t reflect.Type
		var typ string
		if err := json.Unmarshal(schema[k], &typ); err == nil {
			switch typ {
			case "string":
				t = reflect.TypeOf("")
			case "int":
				t = reflect.TypeOf(int64(0))
			case "uint":
				t = reflect.TypeOf(uint64(0))
			case "bool":
				t = reflect.TypeOf(false)
			case "object":
				t = reflect.TypeOf(map[string]json.RawMessage{})
			default:
				return nil, fmt.Errorf("schema %s: type %q", k, typ)
			}
		} else {
			var sub map[string]json.RawMessage
			if err := json.Unmarshal(schema[k], &sub); err != nil {
				return nil, fmt.Errorf("schema %s: %v", k, err)
			}
			st, err := structType(sub)
			if err != nil {
				return nil, err
			}
			t = reflect.PointerTo(st)
		}
		fields = append(fields, reflect.StructField{Name: fmt.Sprintf("F%d", i), Type: t, Tag: reflect.StructTag(fmt.Sprintf(`json:%q`, k))})
	}
	return reflect.StructOf(fields), nil
}

// decodeSchema decodes b as encoding/json decodes the schema's struct and
// returns it as generic JSON (numbers kept exact); ok false when the
// decoding fails.
func decodeSchema(schema map[string]json.RawMessage, b string) (map[string]any, bool) {
	t, err := structType(schema)
	if err != nil {
		return nil, false
	}
	v := reflect.New(t)
	if json.Unmarshal([]byte(b), v.Interface()) != nil {
		return nil, false
	}
	out, _ := json.Marshal(v.Interface())
	d := json.NewDecoder(bytes.NewReader(out))
	d.UseNumber()
	var m map[string]any
	if d.Decode(&m) != nil {
		return nil, false
	}
	return m, true
}

func lookupPath(m map[string]any, path string) any {
	var cur any = m
	for _, p := range strings.Split(path, ".") {
		o, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = o[p]
	}
	return cur
}

func (s *scope) out(o Out, data map[string]any) (any, error) {
	switch {
	case o.Template != nil:
		return s.expand(*o.Template)
	case o.Value != "":
		return lookupPath(data, o.Value), nil
	case o.Int != "":
		v, err := s.expand(o.Int)
		if err != nil {
			return nil, err
		}
		return strconv.Atoi(v)
	case o.SortedKeys != "":
		obj, _ := lookupPath(data, o.SortedKeys).(map[string]any)
		keys := make([]string, 0, len(obj))
		for k := range obj {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		return keys, nil
	}
	m := map[string]any{}
	for k, sub := range o.Object {
		v, err := s.out(sub, data)
		if err != nil {
			return nil, err
		}
		m[k] = v
	}
	return m, nil
}

func (s *scope) fill(res map[string]any, outs map[string]Out, data map[string]any) error {
	for k, o := range outs {
		v, err := s.out(o, data)
		if err != nil {
			return err
		}
		res[k] = v
	}
	return nil
}

// observe runs an observation's steps and writes its observe record.
func (x *Executor) observe(s *scope, actx *tr.ActionContext, a *Action, vol string) (map[string]string, error) {
	res := map[string]any{}
	var abandoned []Proc
	from, fromWall := actx.History.Now(), time.Now().UnixNano()
	// Every step's runner deadline is computed before any step runs: one
	// that would overflow refuses the observation with no command run.
	for i := range a.Steps {
		if _, err := a.Steps[i].DeadlineChecked(s.vals); err != nil {
			return nil, fmt.Errorf("%s: step %s: %w", a.Action, a.Steps[i].Name, err)
		}
	}
	// run runs one step, its answer read into into.
	run := func(st *Step, into map[string]any) error {
		conds := st.WhenAll
		if st.When != nil {
			conds = append([]Cond{*st.When}, conds...)
		}
		for j := range conds {
			hold, err := s.holds(&conds[j])
			if err != nil {
				return fmt.Errorf("%s: %w", a.Action, err)
			}
			if !hold {
				return nil
			}
		}
		cmd, err := s.command(st.Command)
		if err != nil {
			var d derivedError
			if errors.As(err, &d) && st.Read.ErrorInto != "" {
				into[st.Read.ErrorInto] = d.msg
				return nil
			}
			return fmt.Errorf("%s: %w", a.Action, err)
		}
		deadline := st.Deadline(s.vals)
		if x.Deadline != nil {
			deadline = x.Deadline(deadline)
		}
		dir, err := s.expand(x.File.RunnerIODir)
		if err != nil {
			return fmt.Errorf("%s: %w", a.Action, err)
		}
		poll := x.Poll
		if poll <= 0 {
			poll = 200 * time.Millisecond
		}
		stepNode, err := s.nodeIn(st.Netns)
		if err != nil {
			return fmt.Errorf("%s: step %s: netns: %w", a.Action, st.Name, err)
		}
		stdout, stderr, code, runErr := RunDetached(s.ctx, stepNode, a.AsRoot, dir, cmd, deadline, poll)
		if t, ok := AsDetached(runErr); ok {
			if got, _ := Abandon(s.ctx, t)[AbandonedKey].([]Proc); got != nil {
				abandoned = append(abandoned, got...)
			}
		}
		if err := s.read(into, st.Read, stdout, stderr, code, runErr); err != nil {
			return fmt.Errorf("%s: step %s: %w", a.Action, st.Name, err)
		}
		return nil
	}
	sb, se := a.bracket()
	for i := 0; i < len(a.Steps); i++ {
		if i != sb {
			if err := run(&a.Steps[i], res); err != nil {
				return nil, err
			}
			continue
		}
		// The stable read: the bracket runs from the fields as they were
		// before it, again while its two counter reads disagree.
		sr := a.StableRead
		var cur map[string]any
		attempts, stable, comparable := 0, false, true
		for attempts < sr.MaxAttempts {
			attempts++
			cur = make(map[string]any, len(res)+4)
			for k, v := range res {
				cur[k] = v
			}
			for j := sb; j <= se; j++ {
				if err := run(&a.Steps[j], cur); err != nil {
					return nil, err
				}
			}
			bm, okB := cur[sr.BeforeField].(map[string]any)
			am, okA := cur[sr.AfterField].(map[string]any)
			if !okB || !okA {
				comparable = false
				break
			}
			same := true
			for _, k := range sr.Compare {
				if _, has := bm[k]; !has || !reflect.DeepEqual(bm[k], am[k]) {
					same = false
				}
			}
			if same {
				stable = true
				break
			}
		}
		delete(cur, sr.AfterField)
		if comparable {
			rec := map[string]any{"attempts": attempts}
			if !stable {
				rec["unstable"] = true
			}
			cur[sr.Into] = rec
		}
		res = cur
		i = se
	}
	if len(abandoned) > 0 {
		res[AbandonedKey] = abandoned
	}
	return map[string]string{"value": "observed"}, actx.History.Observe(tr.HistoryObserve,
		tr.HistoryRecord{Client: s.vals["config."+x.File.Config.Client], Volume: vol, Verb: a.Verb, FromNs: from, FromWallNs: fromWall, Result: res})
}

func (s *scope) read(res map[string]any, r Read, stdout, stderr string, code int, runErr error) error {
	s.vals["exit"] = strconv.Itoa(code)
	s.vals["stderr"] = stderr
	s.vals["stderr_first_line"] = FirstLine(stderr)
	s.vals["error"] = ""
	if runErr != nil {
		s.vals["error"] = runErr.Error()
	}
	switch r.Kind {
	case "json_object":
		if runErr != nil || code != 0 {
			body, _ := decodeSchemaLenient(r.FailureBody, stdout)
			for k, v := range body {
				s.vals["body."+k] = fmt.Sprint(v)
			}
			outs := r.OnFailure
			if runErr != nil {
				outs = r.OnNotRun
			}
			return s.fill(res, outs, body)
		}
		data, ok := decodeSchema(r.Schema, strings.TrimSpace(stdout))
		if !ok || (r.Require != "" && lookupPath(data, r.Require) == nil) {
			return s.fill(res, r.OnUnreadable, nil)
		}
		return s.fill(res, r.Fields, data)
	case "lines":
		if err := s.fill(res, r.Fields, nil); err != nil {
			return err
		}
		if runErr == nil {
			first := func(s string, n int) []string {
				lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
				return lines[:min(n, len(lines))]
			}
			v := map[string]any{"exit": code, "text": first(stdout, r.Lines)}
			if r.StderrLines > 0 {
				v["stderr"] = first(stderr, r.StderrLines)
			}
			res[r.Into] = v
		}
		return nil
	case "json_strings":
		var list []string
		if runErr != nil || code != 0 || json.Unmarshal([]byte(strings.TrimSpace(stdout)), &list) != nil {
			msg, err := s.expand(r.Error)
			if err != nil {
				return err
			}
			res[r.ErrorInto] = msg
			return nil
		}
		res[r.Into] = list
		return nil
	}
	return fmt.Errorf("read kind %q", r.Kind)
}

// decodeSchemaLenient decodes what it can: a failed decoding leaves the
// fields it did not reach at their zero values (as encoding/json does).
func decodeSchemaLenient(schema map[string]json.RawMessage, b string) (map[string]any, bool) {
	t, err := structType(schema)
	if err != nil {
		return map[string]any{}, false
	}
	v := reflect.New(t)
	err = json.Unmarshal([]byte(strings.TrimSpace(b)), v.Interface())
	out, _ := json.Marshal(v.Interface())
	var m map[string]any
	_ = json.Unmarshal(out, &m)
	return m, err == nil
}

// derivedError is a derived value that cannot be computed.
type derivedError struct{ msg string }

func (d derivedError) Error() string { return d.msg }

func (s *scope) holds(c *Cond) (bool, error) {
	got, err := s.get(c.Field)
	if err != nil {
		return false, err
	}
	if c.NotEquals != nil {
		return got != *c.NotEquals, nil
	}
	return got == c.Equals, nil
}

// checkObserve checks an observation's steps.
func (a *Action) checkObserve(defined func(map[string]bool) func(string) error) error {
	if len(a.Steps) == 0 || len(a.Variants) != 0 || a.Retry != nil || len(a.OnOKSet) != 0 || len(a.Record.Args) != 0 {
		return errors.New("an observation has steps only (no variants, retry, on_ok_set or args)")
	}
	if err := a.checkStable(); err != nil {
		return err
	}
	base := defined(nil)
	if err := checkDerived(a.Derived, base); err != nil {
		return err
	}
	readNames := map[string]bool{"exit": true, "stderr": true, "stderr_first_line": true, "error": true}
	for i, st := range a.Steps {
		at := fmt.Sprintf("step %d (%s)", i, st.Name)
		if len(st.Command) == 0 || strings.TrimSpace(st.Cite) == "" || st.RunnerDeadlineSeconds <= 0 {
			return fmt.Errorf("%s: command, cite and a positive runner_deadline_seconds are required", at)
		}
		if p := st.PlusParam; p != nil {
			var q *Param
			for j := range a.Params {
				if a.Params[j].Name == p.Name && a.Params[j].Kind == "int" {
					q = &a.Params[j]
				}
			}
			if q == nil || p.Default < 0 || p.UnitSeconds < 1 {
				return fmt.Errorf("%s: plus_param %q must name an int param, with a default of 0 or more and unit_seconds of 1 or more", at, p.Name)
			}
			// Bounded, and every value it allows (its max) fits with the
			// base; the declared default is the param's own.
			if q.Max == nil {
				return fmt.Errorf("%s: plus_param %q names an int param with no max: its deadline would be unbounded", at, p.Name)
			}
			if _, err := stepDeadline(st.RunnerDeadlineSeconds, *q.Max, p); err != nil {
				return fmt.Errorf("%s: plus_param %q at its max %d: %w", at, p.Name, *q.Max, err)
			}
			if d, err := strconv.Atoi(q.Default); q.Default != "" && (err != nil || d != p.Default) {
				return fmt.Errorf("%s: plus_param %q default %d is not the param's default %q", at, p.Name, p.Default, q.Default)
			}
		}
		if st.When != nil {
			if err := base("{{" + st.When.Field + "}}"); err != nil {
				return fmt.Errorf("%s: %w", at, err)
			}
		}
		for _, c := range st.WhenAll {
			if err := base("{{" + c.Field + "}}"); err != nil {
				return fmt.Errorf("%s: when_all: %w", at, err)
			}
		}
		if err := base(st.Netns); err != nil {
			return fmt.Errorf("%s: netns: %w", at, err)
		}
		for _, w := range st.Command {
			for _, t := range append([]string{w.Text}, mapValues(w.JSON)...) {
				if err := base(t); err != nil {
					return fmt.Errorf("%s: %w", at, err)
				}
			}
		}
		r := st.Read
		names := map[string]bool{}
		for k := range readNames {
			names[k] = true
		}
		for k := range r.FailureBody {
			names["body."+k] = true
		}
		check := defined(names)
		var outs func(map[string]Out) error
		outs = func(m map[string]Out) error {
			for _, o := range m {
				for _, t := range []string{deref(o.Template), o.Int} {
					if err := check(t); err != nil {
						return err
					}
				}
				if err := outs(o.Object); err != nil {
					return err
				}
			}
			return nil
		}
		switch r.Kind {
		case "json_object":
			if _, err := structType(r.Schema); err != nil || len(r.Fields) == 0 {
				return fmt.Errorf("%s: json_object needs a schema and fields: %v", at, err)
			}
			if _, err := structType(r.FailureBody); err != nil {
				return fmt.Errorf("%s: failure_body: %w", at, err)
			}
			for _, m := range []map[string]Out{r.Fields, r.OnUnreadable, r.OnFailure, r.OnNotRun} {
				if err := outs(m); err != nil {
					return fmt.Errorf("%s: %w", at, err)
				}
			}
		case "lines":
			if r.Into == "" || r.Lines <= 0 || r.StderrLines < 0 {
				return fmt.Errorf("%s: lines needs into and lines", at)
			}
			for k, o := range r.Fields {
				if o.Template == nil || k == r.Into {
					return fmt.Errorf("%s: a lines read's fields are templates beside %s, not %q", at, r.Into, k)
				}
			}
			if err := outs(r.Fields); err != nil {
				return fmt.Errorf("%s: %w", at, err)
			}
		case "json_strings":
			if r.Into == "" || r.ErrorInto == "" {
				return fmt.Errorf("%s: json_strings needs into and error_into", at)
			}
			if err := check(r.Error); err != nil {
				return fmt.Errorf("%s: %w", at, err)
			}
		default:
			return fmt.Errorf("%s: read kind %q", at, r.Kind)
		}
	}
	return nil
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

var _ = context.Background
