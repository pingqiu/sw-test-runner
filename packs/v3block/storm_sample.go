package v3block

// The storm's sampler: one process on the host for the whole step, a JSON
// line every interval with the host's CPU and memory, each holder of the set
// (its process by recorded pid, and its durable status's frontier and cut
// counters) and, when given, the filer's request counters from its metrics
// endpoint. A value not read is null with its why under "absent"; never a zero.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/actions"
)

// stormSampleHolder is one holder the sampler reads.
type stormSampleHolder struct {
	Volume string `json:"volume"`
	PID    string `json:"pid"`
	Status string `json:"status"` // host:port of its status server
}

// stormSampleHolders are the set's holders with a recorded pid, in order.
func stormSampleHolders(s *vsSet) []stormSampleHolder {
	var out []stormSampleHolder
	for _, v := range s.Volumes {
		if v.PID != "" {
			out = append(out, stormSampleHolder{Volume: v.Name, PID: v.PID, Status: v.host().Status})
		}
	}
	return out
}

// stormSampler is the host-side sampler (python3, standard library only).
// Args: holders.json out duration_s interval_s [filer_metrics_url].
const stormSampler = `import json,os,sys,time,urllib.request
holders=json.load(open(sys.argv[1])); out=sys.argv[2]; dur=float(sys.argv[3]); every=float(sys.argv[4])
filer=sys.argv[5] if len(sys.argv)>5 else ""
tck=os.sysconf("SC_CLK_TCK")
def cpu():
    f=[int(x) for x in open("/proc/stat").readline().split()[1:]]
    return sum(f),f[3]+f[4]
def mem():
    m={}
    for l in open("/proc/meminfo"):
        k,v=l.split(":",1); m[k]=int(v.split()[0])*1024
    return m.get("MemTotal"),m.get("MemAvailable")
def proc(pid,absent):
    r={"alive":False,"rss_bytes":None,"cpu_s":None,"threads":None,"fds":None}
    try:
        st=open("/proc/%s/stat"%pid).read().rsplit(")",1)[1].split()
        r["cpu_s"]=(int(st[11])+int(st[12]))/tck
        for l in open("/proc/%s/status"%pid):
            if l.startswith("VmRSS:"): r["rss_bytes"]=int(l.split()[1])*1024
            if l.startswith("Threads:"): r["threads"]=int(l.split()[1])
        r["fds"]=len(os.listdir("/proc/%s/fd"%pid)); r["alive"]=True
    except (OSError,ValueError,IndexError) as e:
        absent["proc"]=type(e).__name__
    return r
def durable(h,absent):
    keys=("frontier_known","wal_span","cuts_ok","cuts_failed","cuts_refused","cuts_aborted","cas_unknown","dirty_chunks","last_cut_ns","last_cut")
    r=dict.fromkeys(keys)
    try:
        b=json.load(urllib.request.urlopen("http://%s/status/durable?volume=%s"%(h["status"],h["volume"]),timeout=2))
        v=b["Volumes"][0]; s=((v.get("Chunk") or {}).get("Stats")) or {}
        r["frontier_known"]=v.get("FrontierKnown")
        if v.get("FrontierKnown"): r["wal_span"]=v["HeadLSN"]-v["RetainedLSN"]
        else: absent["wal_span"]="frontier not known"
        r.update(cuts_ok=s.get("CutsOK"),cuts_failed=s.get("CutsFailed"),cuts_refused=s.get("CutsRefused"),cuts_aborted=s.get("CutsAborted"),
                 cas_unknown=s.get("CASUnknown"),dirty_chunks=s.get("DirtyChunks"),last_cut_ns=s.get("LastCutNs"),last_cut=s.get("LastCut"))
    except Exception as e:
        absent["durable"]=type(e).__name__+": "+str(e)[:120]
    return r
def filer_metrics(absent):
    r={"requests":None,"seconds_sum":None,"seconds_count":None,"buckets":None}
    if not filer:
        absent["filer"]="no metrics url"; return r
    try:
        txt=urllib.request.urlopen(filer,timeout=2).read().decode()
        req=ssum=scnt=0.0; bk={}
        for l in txt.splitlines():
            if l.startswith("#") or " " not in l: continue
            name,val=l.rsplit(" ",1); base=name.split("{",1)[0]
            if not base.startswith("SeaweedFS_filer_request"): continue
            v=float(val)
            if base.endswith("_total"): req+=v
            elif base.endswith("_seconds_sum"): ssum+=v
            elif base.endswith("_seconds_count"): scnt+=v
            elif base.endswith("_seconds_bucket"):
                le=name.split('le="',1)[1].split('"',1)[0]; bk[le]=bk.get(le,0)+v
        r.update(requests=req,seconds_sum=ssum,seconds_count=scnt,buckets=bk)
    except Exception as e:
        absent["filer"]=type(e).__name__+": "+str(e)[:120]
    return r
start=time.monotonic(); n=0; c0,i0=cpu()
with open(out,"a") as f:
    while True:
        t=time.monotonic()
        if t-start>dur: break
        c1,i1=cpu(); total,avail=mem()
        rec={"t":time.time_ns(),"tick":n,"host":{"cpu_busy_pct":(100.0*(1-(i1-i0)/(c1-c0))) if c1>c0 else None,"mem_total":total,"mem_available":avail},"holders":{},"absent":{}}
        c0,i0=c1,i1
        for h in holders:
            a={}; p=proc(h["pid"],a); p.update(durable(h,a)); rec["holders"][h["volume"]]=p
            if a: rec["absent"][h["volume"]]=a
        fa={}; rec["filer"]=filer_metrics(fa)
        if fa: rec["absent"]["filer"]=fa
        f.write(json.dumps(rec,separators=(",",":"))+"\n"); f.flush(); n+=1
        time.sleep(max(0.0,start+n*every-time.monotonic()))
    f.write(json.dumps({"end":True,"samples":n,"t":time.time_ns()})+"\n")
print(n)
`

// v3VsSample samples the host, the set's holders and the filer every
// interval_seconds (10) for duration_seconds into out (JSON lines, appended)
// on the host. Optional: filer_metrics (the filer's Prometheus metrics URL).
// It fails only when the sampler could not run; what it read is judged by
// the storm's checkers. The samples taken are its value.
func v3VsSample(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	node, s, err := vsBegin(actx, act, "v3_vs_sample")
	if err != nil {
		return nil, err
	}
	secs := actions.ParseInt(requireParam(act, actx, "duration_seconds"), 0)
	every := actions.ParseInt(optionalParam(act, "interval_seconds"), 10)
	out := requireParam(act, actx, "out")
	if secs <= 0 || every <= 0 || out == "" {
		return nil, errors.New("v3_vs_sample: duration_seconds, interval_seconds (> 0) and out are required")
	}
	holders, _ := json.Marshal(stormSampleHolders(s))
	list := out + ".holders.json"
	if _, stderr, code, err := node.Run(ctx, fmt.Sprintf("cat > %s <<'STORM_HOLDERS_EOF'\n%s\nSTORM_HOLDERS_EOF\n", shellQuote(list), holders)); err != nil || code != 0 {
		return nil, fmt.Errorf("v3_vs_sample: holders list %s: code %d %s %v", list, code, setFirstLine(stderr), err)
	}
	cmd := fmt.Sprintf("python3 -I -c %s %s %s %d %d", shellQuote(stormSampler), shellQuote(list), shellQuote(out), secs, every)
	if m := optionalParam(act, "filer_metrics"); m != "" {
		cmd += " " + shellQuote(m)
	}
	stdout, stderr, code, err := node.Run(ctx, cmd)
	if err != nil || code != 0 {
		return nil, fmt.Errorf("v3_vs_sample: code %d %s %v", code, setFirstLine(stderr), err)
	}
	n := strings.TrimSpace(stdout)
	if _, err := strconv.Atoi(n); err != nil {
		return nil, fmt.Errorf("v3_vs_sample: sampler answered %q", truncate(stdout, 120))
	}
	actx.Log("  v3_vs_sample: %s samples into %s", n, out)
	return map[string]string{"value": n}, nil
}
