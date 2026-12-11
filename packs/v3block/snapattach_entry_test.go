package v3block

import (
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// entryHead fakes what P10's entry census reads: the snapshot listing (S0
// only), att/ (S0's object, plus a leftover until a cleaning reclaims it),
// the plain snapshot and delete a cleaning needs, and the holder's log.
type entryHead struct {
	mu       sync.Mutex
	leftover bool // att/ holds an object no listed snapshot names
	missing  bool // att/ lacks S0's object
	cleans   bool // a delete starts a cleaning that reclaims the leftover
	cleaned  bool
}

var (
	nameArg  = regexp.MustCompile(`--name '?([^' ]+)`)
	bodyName = regexp.MustCompile(`"name":"([^"]+)"`)
)

func (h *entryHead) node() *routeNode {
	return &routeNode{routes: []route{
		{"/chunk/snapshots?", listed("s0")},
		{" ops chunk snapshot ", func(cmd string) (string, int) {
			m := nameArg.FindStringSubmatch(cmd)
			return `{"volumeID":"v1","name":"` + m[1] + `"}`, 0
		}},
		{"/chunk/snapshot/delete", func(cmd string) (string, int) {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.cleaned = h.cleans
			m := bodyName.FindStringSubmatch(cmd)
			return `{"volumeID":"v1","name":"` + m[1] + `","state":"deleted"}` + "\n200 0.001", 0
		}},
		{"wc -l", func(string) (string, int) { return "10\n", 0 }},
		{"blockvolume: maintenance volume=", func(string) (string, int) {
			h.mu.Lock()
			defer h.mu.Unlock()
			if h.cleaned {
				return "blockvolume: maintenance volume=v1 clean=c-entry\n", 0
			}
			return "", 1
		}},
		{"python3 -I -c", func(string) (string, int) {
			h.mu.Lock()
			defer h.mu.Unlock()
			out := ""
			if !h.missing {
				out += "s0sha\n"
			}
			if h.leftover && !h.cleaned {
				out += "leftsha\n"
			}
			return out, 0
		}},
	}}
}

func entryRun(h *entryHead) (*sdRun, *routeNode) {
	n := h.node()
	r := headroomRun(n)
	r.v.LayoutID = "0a1b2c3d0a1b2c3d0a1b2c3d0a1b2c3d"
	r.v.Log = "/w/vol/a-v1.1.log"
	r.st.Att["s0"] = "s0sha"
	return r, n
}

func TestSnapattachP10EntryCleanTakesNoSnapshot(t *testing.T) {
	r, n := entryRun(&entryHead{})
	e, err := r.p10Entry()
	if err != nil || !e.OK || e.Before != 0 || e.Objects != 1 || e.Named != 1 {
		t.Fatalf("entry %+v err %v; want a clean census of S0's one object", e, err)
	}
	for _, c := range n.cmds {
		if strings.Contains(c, " ops chunk snapshot ") || strings.Contains(c, "/chunk/snapshot/delete") {
			t.Errorf("a clean entry took or deleted a snapshot: %s", c)
		}
	}
	if indexOf(n.cmds, "python3 -I -c") < 0 || indexOf(n.cmds, "/chunk/snapshots?") < 0 {
		t.Errorf("no census against the listing: %v", n.cmds)
	}
}

func TestSnapattachP10EntryWaitsForOneCleaning(t *testing.T) {
	shortClean(t, 5*time.Second)
	r, n := entryRun(&entryHead{leftover: true, cleans: true})
	e, err := r.p10Entry()
	if err != nil {
		t.Fatal(err)
	}
	if !e.OK || e.Before != 1 || e.After != 0 || !e.Cleaned || e.CleanSession != "c-entry" {
		t.Errorf("entry %+v; want the leftover recorded, one cleaning seen, then clean", e)
	}
	if indexOf(n.cmds, "/chunk/snapshot/delete") < 0 {
		t.Errorf("no cleaning started: %v", n.cmds)
	}
}

func TestSnapattachP10EntryNotCleanIsInherited(t *testing.T) {
	shortClean(t, 300*time.Millisecond)
	for name, h := range map[string]*entryHead{
		"leftover never cleaned": {leftover: true},
		"S0's object missing":    {missing: true, cleans: true},
	} {
		r, _ := entryRun(h)
		e, err := r.p10Entry()
		if err == nil || !strings.Contains(err.Error(), "inherited from P8") || e.OK {
			t.Errorf("%s: entry %+v err %v; want P10 stopped as inherited from P8", name, e, err)
		}
		if err != nil && strings.Contains(err.Error(), "p10 trial") { // a trial failure reads "p10 trial N ..."
			t.Errorf("%s: %v reads as a trial failure", name, err)
		}
	}
}
