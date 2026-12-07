import json,os,subprocess,sys,time,urllib.error,urllib.parse,urllib.request
# The filer fault proxy (packs/v3block/filerproxy/main.go) of a chaos cell,
# its control and its record as typed answers: one JSON object
# {"proxy": {...}} on stdout and exit 0, always.
#
#   start OWN WORK TOKEN BIN LOG RECORD UPSTREAM LISTEN CONTROL [LABEL=ADDR...]
#       the proxy as a process of the run: OWN spawn (the run's ownership
#       script: it refuses a port that already listens, records the child's
#       pid and start time in the run's ledger before it answers, and waits
#       until every port listens and is held by that child) of BIN serve
#       --listen LISTEN [--caller LABEL=ADDR ...] --upstream UPSTREAM
#       --control CONTROL --record RECORD, its output in LOG; then the
#       proxy's own first line in LOG (listen, callers, control, upstream)
#       and one GET /state. outcome ok only when spawn answered 0 with a
#       pid, the ledger names that pid with its start time, the first line
#       names every front asked for and /state answered with no arm;
#       unknown otherwise (spawn_exit, error say why).
#   arm CONTROL MODE N METHODS DIR NAME PEER
#       one POST /arm (an empty METHODS, DIR, NAME or PEER is not sent: the
#       proxy matches any). ok: 200, outcome ok, and the answer echoes mode,
#       n, dir, name and peer as asked; refused: a 4xx with the proxy's
#       error (nothing armed); unknown: anything else.
#   disarm CONTROL     one POST /disarm: ok on 200 with outcome ok, else unknown.
#   state CONTROL      one GET /state: answered, arms, touched.
#   record FILE [MAX]  the record's JSON lines as written (at most MAX,
#       default 20000; count is every readable line, truncated whether some
#       were left out, bad_lines the lines that are not a JSON object); a
#       file that cannot be read is read false with lines null, never an
#       empty record.
# The control is loopback HTTP; every request is bounded (10 s).
LIMIT=10.0
def emit(o):
    print(json.dumps({"proxy":o}))
    sys.exit(0)
def http(method,url):
    # (status|None, decoded JSON|None, error)
    try:
        r=urllib.request.urlopen(urllib.request.Request(url,method=method,data=b"" if method=="POST" else None),timeout=LIMIT)
        st,raw=r.status,r.read()
    except urllib.error.HTTPError as e:
        st,raw=e.code,e.read()
    except Exception as e:
        return None,None,(type(e).__name__+": "+str(e))[:200]
    try:
        return st,json.loads(raw),""
    except Exception:
        return st,None,("HTTP %d, not JSON"%st)
args=sys.argv[1:]
cmd=args[0] if args else ""
if cmd=="arm" and len(args)==8:
    ctl,mode,n,methods,d,name,peer=args[1:]
    out={"outcome":"unknown","http_status":None,"mode":mode,"n":None,"methods":methods,"dir":d,"name":name,"peer":peer,"answer":None,"error":"","wall_ns":time.time_ns()}
    try:
        out["n"]=int(n)
    except ValueError:
        out["error"]="n %r is not an integer: nothing sent"%n
        emit(out)
    q=[("mode",mode),("n",n)]+[(k,v) for k,v in (("methods",methods),("dir",d),("name",name),("peer",peer)) if v!=""]
    st,b,err=http("POST","http://%s/arm?%s"%(ctl,urllib.parse.urlencode(q)))
    out.update(http_status=st,answer=b)
    if st is None:
        out["error"]=err
    elif st==200 and isinstance(b,dict) and b.get("outcome")=="ok":
        want={"mode":mode,"n":out["n"],"dir":d,"name":name,"peer":peer}
        got={k:b.get(k) for k in want}
        if got==want:
            out["outcome"]="ok"
        else:
            out["error"]="the answer does not echo the arm: %s, asked %s"%(json.dumps(got),json.dumps(want))
    elif 400<=st<500 and isinstance(b,dict) and isinstance(b.get("error"),str):
        out.update(outcome="refused",error=("HTTP %d: %s"%(st,b["error"]))[:200])
    else:
        out["error"]=err or ("HTTP %d"%st)
    emit(out)
if cmd=="disarm" and len(args)==2:
    st,b,err=http("POST","http://%s/disarm"%args[1])
    ok=st==200 and isinstance(b,dict) and b.get("outcome")=="ok"
    emit({"outcome":"ok" if ok else "unknown","http_status":st,"error":"" if ok else (err or "HTTP %s"%st),"wall_ns":time.time_ns()})
if cmd=="state" and len(args)==2:
    st,b,err=http("GET","http://%s/state"%args[1])
    ok=st==200 and isinstance(b,dict) and isinstance(b.get("arms"),list)
    emit({"answered":ok,"http_status":st,"arms":b.get("arms") if ok else None,"touched":b.get("touched") if ok else None,"error":"" if ok else (err or "HTTP %s"%st)})
if cmd=="record" and len(args) in (2,3):
    cap=20000
    if len(args)==3:
        try:
            cap=max(1,int(args[2]))
        except ValueError:
            pass
    out={"read":False,"lines":None,"count":0,"truncated":False,"bad_lines":0,"file":args[1],"error":""}
    try:
        f=open(args[1],encoding="utf-8",errors="replace")
    except OSError as e:
        out["error"]=(type(e).__name__+": "+str(e))[:200]
        emit(out)
    lines=[]
    with f:
        for l in f:
            if not l.strip():
                continue
            try:
                o=json.loads(l)
            except ValueError:
                o=None
            if not isinstance(o,dict):
                out["bad_lines"]+=1
                continue
            out["count"]+=1
            if len(lines)<cap:
                lines.append(o)
    out.update(read=True,lines=lines,truncated=out["count"]>len(lines))
    emit(out)
if cmd=="start" and len(args)>=10:
    own,work,tok,binp,log,rec,up,listen,ctl=args[1:10]
    callers={}
    for c in args[10:]:
        k,_,v=c.partition("=")
        callers[k]=v
    out={"outcome":"unknown","pid":None,"pid_start":None,"listen":None,"callers":None,"control":None,"upstream":None,"record":rec,"spawn_exit":None,"error":""}
    ports=[a.rsplit(":",1)[1] for a in [listen,ctl]+list(callers.values())]
    argv=[binp,"serve","--listen",listen]
    for k,v in callers.items():
        argv+=["--caller",k+"="+v]
    argv+=["--upstream",up,"--control",ctl,"--record",rec]
    try:
        p=subprocess.run(["bash",own,"spawn",work,tok,"filerproxy","--log",log]+ports+["--"]+argv,capture_output=True,text=True,timeout=90)
    except Exception as e:
        out["error"]=("spawn: "+type(e).__name__+": "+str(e))[:200]
        emit(out)
    out["spawn_exit"]=p.returncode
    last=(p.stdout.strip().splitlines() or [""])[-1]
    if p.returncode!=0 or not last.isdigit():
        out["error"]=("spawn exit %d: %s"%(p.returncode,(p.stderr.strip().splitlines() or [""])[-1]))[:200]
        emit(out)
    out["pid"]=last
    try:
        for l in open(os.path.join(work,"owned"),encoding="utf-8"):
            w=l.split()
            if len(w)==3 and w[0]==last and w[2]=="filerproxy":
                out["pid_start"]=w[1]
    except OSError as e:
        out["error"]=("ledger: "+str(e))[:200]
        emit(out)
    if out["pid_start"] is None:
        out["error"]="the ledger names no filerproxy with pid %s"%last
        emit(out)
    hello=None
    try:
        with open(log,encoding="utf-8",errors="replace") as f:
            for l in f:
                try:
                    o=json.loads(l)
                except ValueError:
                    continue
                if isinstance(o,dict) and "listen" in o and "control" in o:
                    hello=o
                    break
    except OSError as e:
        out["error"]=("log: "+str(e))[:200]
        emit(out)
    if hello is None:
        out["error"]="the proxy's first line (its fronts) is not in its log"
        emit(out)
    out.update(listen=hello.get("listen"),callers=hello.get("callers"),control=hello.get("control"),upstream=hello.get("upstream"))
    if out["listen"]!=listen or out["control"]!=ctl or out["upstream"]!=up or (out["callers"] or {})!=callers:
        out["error"]="the proxy's fronts are not the ones asked for"
        emit(out)
    st,b,err=http("GET","http://%s/state"%ctl)
    if st!=200 or not isinstance(b,dict) or b.get("arms")!=[]:
        out["error"]="state: "+(err or "HTTP %s, arms %s"%(st,json.dumps((b or {}).get("arms") if isinstance(b,dict) else None)))
        emit(out)
    out["outcome"]="ok"
    emit(out)
emit({"outcome":"unknown","error":"usage: start|arm|disarm|state|record (got %d arguments)"%len(args)})
