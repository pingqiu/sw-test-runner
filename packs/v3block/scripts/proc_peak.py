import json,os,re,shlex,subprocess,sys
# LEDGER NAME ADDR MODE: the peak resident memory of this run's OWNED process
# NAME, the last "pid start name" line for NAME in the run's ownership ledger
# LEDGER (m0-own.sh), from /proc/PID/status VmHWM (the peak resident set
# since the process started, or since its last reset) and VmRSS. The owned
# identity must be the one listening on ADDR's port (seen where the step runs:
# its network namespace) and must match /proc/PID/stat's start time (field
# 22): a foreign listener, a replaced or reused pid, or an identity that
# cannot be read is refused before ANY write, and then nothing is credited
# (pid null, why). MODE read: read only; reset: read, then write 5 to the
# process's clear_refs. 5 only: it resets the peak (VmHWM) to the current RSS
# and nothing else; 1 to 4 would clear referenced or soft-dirty bits and
# change the reclaim behaviour of the process under test (proc(5)). The
# process's /proc directory is held open (a pid reused afterwards cannot be
# written through it), and its start time is checked right before and right
# after the write. now_ticks is the host's uptime in clock ticks when the
# reading began, the unit of start: a process whose start is later than an
# earlier reading's now_ticks was launched after that reading. A value not
# read is null with why (never zero). FDCount (the entries of the owned
# process's /proc/PID/fd, through the same held directory) and Threads (its
# status Threads line) are read with the identity; each one not read is null
# with its why in Unread. Always exit 0 with one JSON object
# {"proc": {...}}. V0_PROC_ROOT and V0_SS (the listener command, given the
# port) are test seams.
PROC=os.environ.get("V0_PROC_ROOT","/proc")
ledger,name,addr,mode=sys.argv[1],sys.argv[2],sys.argv[3],sys.argv[4]
out={"name":name,"pid":None,"start":None,"VmHWMBytes":None,"VmRSSBytes":None,"FDCount":None,"Threads":None,"Unread":{},"reset":False,"now_ticks":None,"why":"","state":None}
# state: owned (the identity holds), absent (the owned process is positively
# not there: not in the ledger, not the listener of its port, its pid reused
# or gone), unread (the identity could not be read).
def done(why="",state=None):
    out["why"]=why; out["state"]=state or ("owned" if why=="" else "unread")
    print(json.dumps({"proc":out})); sys.exit(0)
try:
    with open(os.path.join(PROC,"uptime")) as f: up=float(f.read().split()[0])
    out["now_ticks"]=int(up*os.sysconf("SC_CLK_TCK")) if hasattr(os,"sysconf") else int(up*100)
except (OSError,ValueError,IndexError):
    pass
if mode not in ("read","reset"): done("mode %r is not read or reset"%mode)
# The owned identity: the ledger's last record of NAME.
try:
    with open(ledger) as f: rows=[l.split() for l in f if l.strip()]
except OSError as e:
    done("ledger: %s"%e)
own=[r for r in rows if len(r)==3 and r[2]==name]
if not own: done("%s is not in the ownership ledger"%name,"absent")
pid,start=own[-1][0],own[-1][1]
if not pid.isdigit(): done("ledger pid %r"%pid)
# It must be the process listening on ADDR's port.
port=addr.rsplit(":",1)[-1]
cmd=shlex.split(os.environ["V0_SS"])+[port] if os.environ.get("V0_SS") else ["ss","-Hltnp","sport = :"+port]
try: p=subprocess.run(cmd,capture_output=True,text=True)
except OSError as e: done("listener read: %s"%e)
if p.returncode!=0: done("listener read exit %d"%p.returncode)
pids=set(re.findall(r"pid=([0-9]+)",p.stdout))
if pids!={pid}: done("port %s is held by %s, not the owned %s pid %s"%(port,sorted(pids) or "no process",name,pid),"absent")
def start_of(read):
    st=read("stat"); return st[st.rindex(")")+2:].split()[19]
dfd=None
try:
    if os.open in os.supports_dir_fd:
        dfd=os.open(os.path.join(PROC,pid),os.O_RDONLY|getattr(os,"O_DIRECTORY",0))
        def read(f):
            fd=os.open(f,os.O_RDONLY,dir_fd=dfd)
            with os.fdopen(fd) as h: return h.read()
        def write5():
            fd=os.open("clear_refs",os.O_WRONLY,dir_fd=dfd)
            with os.fdopen(fd,"w") as h: h.write("5")
    else:
        def read(f):
            with open(os.path.join(PROC,pid,f)) as h: return h.read()
        def write5():
            with open(os.path.join(PROC,pid,"clear_refs"),"r+") as h: h.write("5")
    if start_of(read)!=start: done("pid %s is not the owned %s (start %s): replaced"%(pid,name,start),"absent")
    status=read("status")
except (OSError,ValueError,IndexError) as e:
    done("/proc/%s: %s"%(pid,e),"absent" if isinstance(e,(FileNotFoundError,ProcessLookupError)) else "unread")
# The owned process's open file descriptors and OS threads.
try:
    if dfd is not None:
        fdd=os.open("fd",os.O_RDONLY|getattr(os,"O_DIRECTORY",0),dir_fd=dfd)
        try: out["FDCount"]=len(os.listdir(fdd))
        finally: os.close(fdd)
    else:
        out["FDCount"]=len(os.listdir(os.path.join(PROC,pid,"fd")))
except OSError as e:
    out["Unread"]["FDCount"]="fd: %s"%e
for line in status.splitlines():
    f=line.split()
    if len(f)==2 and f[0]=="Threads:" and f[1].isdigit():
        out["Threads"]=int(f[1])
if out["Threads"] is None: out["Unread"]["Threads"]="no Threads in /proc/%s/status"%pid
vals={}
for line in status.splitlines():
    f=line.split()
    if len(f)>=3 and f[0] in ("VmHWM:","VmRSS:") and f[1].isdigit() and f[2]=="kB":
        vals[f[0]]=int(f[1])*1024
if "VmHWM:" not in vals: done("no VmHWM in /proc/%s/status"%pid)
out.update(pid=int(pid),start=start,VmHWMBytes=vals["VmHWM:"],VmRSSBytes=vals.get("VmRSS:"))
if mode=="reset":
    try:
        if start_of(read)!=start: done("pid %s changed before the reset: not written"%pid)
        write5()
        if start_of(read)!=start: done("pid %s changed during the reset"%pid)
    except (OSError,ValueError,IndexError) as e:
        done("reset: %s"%e)
    out["reset"]=True
done()
