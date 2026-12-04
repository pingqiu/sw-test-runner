import json,os,re,shlex,subprocess,sys,time,urllib.request
# HOLDERS OUT DURATION INTERVAL [METRICS_URL]: the storm's sampler. Every
# INTERVAL seconds for DURATION seconds it appends one JSON line to OUT:
#   host:    CPU busy share since the previous sweep, MemTotal, MemAvailable;
#   holders: per holder of HOLDERS (a JSON list of {volume, pid, start,
#            status}) the process's RSS, CPU seconds, threads and open fds,
#            and from GET /status/durable?volume= its frontier, the WAL's
#            retained span and the cut counters;
#   filer:   when METRICS_URL is given, every SeaweedFS_filer* family of the
#            filer's Prometheus metrics: counters (_total) and histograms
#            (_bucket by le, _sum, _count), each summed over its labels.
# Identity (proc_peak.py's rule): a holder's values are its own only while
# its pid still has the recorded start time (/proc/PID/stat field 22) and is
# the process listening on its status port; both are checked before the reads
# and the start time again after them. Otherwise every value of that holder is
# null with why. A value not read, not sent, or not valid is null with its why
# under "absent"; never a zero.
# Each sweep (host, holders in order, filer) has the interval as its budget:
# a read gets at most the budget left (2 s at most), holders not reached are
# listed as skipped, and a sweep that overruns makes the next start at the
# next interval boundary, the ones passed counted as missed (no catch-up).
# The last line is {"end": true, "samples": N, "missed": M}. Exit 0 once the
# duration passed; 1 when OUT cannot be written. V0_PROC_ROOT and V0_SS (the
# listener command, given the port) are test seams.
PROC=os.environ.get("V0_PROC_ROOT","/proc")
holders=json.load(open(sys.argv[1])); out_path=sys.argv[2]; dur=float(sys.argv[3]); every=float(sys.argv[4])
metrics=sys.argv[5] if len(sys.argv)>5 else ""
try: tck=os.sysconf("SC_CLK_TCK")
except (AttributeError,ValueError,OSError): tck=100

def read(*parts):
    with open(os.path.join(PROC,*parts)) as f: return f.read()

def start_of(pid):
    st=read(pid,"stat"); return st[st.rindex(")")+2:].split()[19]

def listener_pids(port,left):
    cmd=shlex.split(os.environ["V0_SS"])+[port] if os.environ.get("V0_SS") else ["ss","-Hltnp","sport = :"+port]
    p=subprocess.run(cmd,capture_output=True,text=True,timeout=max(0.1,min(2.0,left)))
    if p.returncode!=0: raise OSError("listener read exit %d"%p.returncode)
    return set(re.findall(r"pid=([0-9]+)",p.stdout))

def cpu():
    f=[int(x) for x in read("stat").splitlines()[0].split()[1:]]
    return sum(f),f[3]+f[4]

def host(prev,absent):
    h={"cpu_busy_pct":None,"mem_total":None,"mem_available":None}
    try:
        c1,i1=cpu()
        if prev and c1>prev[0]: h["cpu_busy_pct"]=100.0*(1-(i1-prev[1])/(c1-prev[0]))
        elif not prev: absent["cpu_busy_pct"]="the first sweep has no interval"
        prev=(c1,i1)
    except (OSError,ValueError,IndexError) as e:
        absent["cpu"]=str(e)
    try:
        m={}
        for l in read("meminfo").splitlines():
            k,v=l.split(":",1); m[k]=int(v.split()[0])*1024
        h["mem_total"],h["mem_available"]=m.get("MemTotal"),m.get("MemAvailable")
        for k in ("mem_total","mem_available"):
            if h[k] is None: absent[k]="not in meminfo"
    except (OSError,ValueError,IndexError) as e:
        absent["mem"]=str(e)
    return h,prev

FIELDS=("rss_bytes","cpu_s","threads","fds","frontier_known","wal_span","cuts_ok","cuts_failed","cuts_refused","cuts_aborted","cas_unknown","dirty_chunks","last_cut_ns","last_cut")
STATS={"cuts_ok":("CutsOK",int),"cuts_failed":("CutsFailed",int),"cuts_refused":("CutsRefused",dict),"cuts_aborted":("CutsAborted",dict),
       "cas_unknown":("CASUnknown",int),"dirty_chunks":("DirtyChunks",int),"last_cut_ns":("LastCutNs",int),"last_cut":("LastCut",dict)}

def typed(v,t):
    return isinstance(v,t) and not (t is int and isinstance(v,bool))

def holder(h,left,absent):
    r=dict.fromkeys(FIELDS)
    pid,start,vol=str(h.get("pid","")),str(h.get("start","")),h.get("volume","")
    def none(why):
        for k in FIELDS: r[k]=None
        absent["identity"]=why
        return r
    if not pid.isdigit() or not start.isdigit(): return none("no recorded pid and start time")
    try:
        if start_of(pid)!=start: return none("pid %s is not the holder started at %s: replaced"%(pid,start))
        port=str(h.get("status","")).rsplit(":",1)[-1]
        owners=listener_pids(port,left())
        if owners!={pid}: return none("status port %s is held by %s, not the holder pid %s"%(port,sorted(owners) or "no process",pid))
        st=read(pid,"stat")[read(pid,"stat").rindex(")")+2:].split()
        r["cpu_s"]=(int(st[11])+int(st[12]))/tck
        for l in read(pid,"status").splitlines():
            f=l.split()
            if len(f)>=2 and f[0]=="VmRSS:" and f[1].isdigit(): r["rss_bytes"]=int(f[1])*1024
            if len(f)>=2 and f[0]=="Threads:" and f[1].isdigit(): r["threads"]=int(f[1])
        r["fds"]=len(os.listdir(os.path.join(PROC,pid,"fd")))
    except (OSError,ValueError,IndexError,subprocess.SubprocessError) as e:
        return none("/proc/%s or its listener: %s"%(pid,e))
    for k in ("rss_bytes","threads"):
        if r[k] is None: absent[k]="not in /proc/%s/status"%pid
    try:
        if left()<=0: raise TimeoutError("sweep budget spent")
        b=json.load(urllib.request.urlopen("http://%s/status/durable?volume=%s"%(h["status"],vol),timeout=max(0.05,min(2.0,left()))))
        mine=[v for v in (b.get("Volumes") or []) if isinstance(v,dict) and v.get("VolumeID")==vol]
        if len(mine)!=1: raise ValueError("%d durable entries of %s"%(len(mine),vol))
        v=mine[0]
        fk=v.get("FrontierKnown")
        if not isinstance(fk,bool): raise ValueError("FrontierKnown %r is not a boolean"%(fk,))
        r["frontier_known"]=fk
        hl,rl=v.get("HeadLSN"),v.get("RetainedLSN")
        if not fk: absent["wal_span"]="frontier not known"
        elif not (typed(hl,int) and typed(rl,int)) or hl+1<rl: absent["wal_span"]="HeadLSN %r RetainedLSN %r are not an ordered pair"%(hl,rl)
        else: r["wal_span"]=hl+1-rl  # LSNs retained (an empty WAL retains Head+1: zero)
        s=(v.get("Chunk") or {}).get("Stats")
        if not isinstance(s,dict): raise ValueError("no Chunk.Stats")
        for k,(name,t) in STATS.items():
            if name not in s: absent[k]="not sent"
            elif not typed(s[name],t): absent[k]="%s is not %s"%(name,t.__name__)
            else: r[k]=s[name]
    except Exception as e:
        absent["durable"]=type(e).__name__+": "+str(e)[:160]
    try:
        if start_of(pid)!=start: return none("pid %s changed during the read"%pid)
    except (OSError,ValueError,IndexError) as e:
        return none("/proc/%s after the read: %s"%(pid,e))
    return r

LINE=re.compile(r"^(SeaweedFS_filer[A-Za-z0-9_]*?)(_total|_bucket|_sum|_count)?(\{[^}]*\})?\s+(\S+)$")

def filer(left,absent):
    if not metrics:
        absent["filer"]="no metrics url"; return None
    try:
        if left()<=0: raise TimeoutError("sweep budget spent")
        text=urllib.request.urlopen(metrics,timeout=max(0.05,min(2.0,left()))).read().decode("utf-8","replace")
    except Exception as e:
        absent["filer"]=type(e).__name__+": "+str(e)[:160]; return None
    fams={}
    for raw in text.splitlines():
        m=LINE.match(raw.strip())
        if not m: continue
        base,suf,labels,val=m.group(1),m.group(2) or "",m.group(3) or "",m.group(4)
        name=base+("_total" if suf=="_total" else "")
        f=fams.setdefault(name,{})
        try: x=float(val)
        except ValueError:
            f["invalid"]="%s%s%s %r is not a number"%(base,suf,labels,val); continue
        if suf=="_total" or suf=="": f["value"]=f.get("value",0.0)+x
        elif suf in ("_sum","_count"): f[suf[1:]]=f.get(suf[1:],0.0)+x
        else:
            le=re.search(r'le="([^"]*)"',labels)
            if not le: f["invalid"]="a bucket without le"; continue
            f.setdefault("buckets",{})[le.group(1)]=f.get("buckets",{}).get(le.group(1),0.0)+x
    for name,f in list(fams.items()):
        if "invalid" in f:
            absent.setdefault("filer_families",{})[name]=f.pop("invalid")
            fams[name]=None
    if not fams: absent["filer"]="no SeaweedFS_filer* family in the metrics"
    return fams

def main():
    t0=time.monotonic(); n=0; missed=0; prev=None
    try: f=open(out_path,"a")
    except OSError as e: sys.exit("out: %s"%e)
    with f:
        while time.monotonic()-t0<dur:
            sweep_start=time.monotonic()
            budget_end=min(sweep_start+every,t0+dur)
            left=lambda: budget_end-time.monotonic()
            rec={"t":time.time_ns(),"tick":n,"holders":{},"skipped":[],"absent":{}}
            ha={}; rec["host"],prev=host(prev,ha)
            if ha: rec["absent"]["host"]=ha
            for h in holders:
                if left()<=0: rec["skipped"].append(h.get("volume")); continue
                a={}; rec["holders"][h.get("volume")]=holder(h,left,a)
                if a: rec["absent"][h.get("volume")]=a
            fa={}; rec["filer"]=filer(left,fa)
            if fa: rec["absent"]["filer"]=fa
            rec["t_end"]=time.time_ns()
            f.write(json.dumps(rec,separators=(",",":"))+"\n"); f.flush(); n+=1
            # The next sweep at the next interval boundary; the ones passed are missed.
            k=int((time.monotonic()-t0)//every)+1
            missed+=max(0,k-n-missed)
            wait=t0+k*every-time.monotonic()
            if t0+k*every>=t0+dur: break
            if wait>0: time.sleep(wait)
        f.write(json.dumps({"end":True,"samples":n,"missed":missed,"t":time.time_ns()})+"\n")
    print(n)

main()
