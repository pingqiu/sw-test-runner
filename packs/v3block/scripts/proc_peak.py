import json,os,re,subprocess,sys
# ADDR MODE: the peak resident memory of the process listening on ADDR's port
# (seen where the step runs: its network namespace), from /proc/PID/status
# VmHWM (the peak resident set since the process started, or since its last
# reset) and VmRSS, with its pid and start time (field 22 of /proc/PID/stat).
# MODE read: read only; reset: read, then write 5 to /proc/PID/clear_refs,
# which resets VmHWM to the current RSS (proc(5)), so the next read is the
# peak since this one; reset says whether it was done. ADDR pid:N names the
# process directly. A value not read is null with why (never zero). Always
# exit 0 with one JSON object {"proc": {...}}.
PROC=os.environ.get("V0_PROC_ROOT","/proc")
target,mode=sys.argv[1],sys.argv[2]
out={"pid":None,"start":None,"VmHWMBytes":None,"VmRSSBytes":None,"reset":False,"why":""}
def done(why=""):
    out["why"]=why; print(json.dumps({"proc":out})); sys.exit(0)
if mode not in ("read","reset"): done("mode %r is not read or reset"%mode)
if target.startswith("pid:"):
    pid=target[4:]
else:
    port=target.rsplit(":",1)[-1]
    try: p=subprocess.run(["ss","-Hltnp","sport = :"+port],capture_output=True,text=True)
    except OSError as e: done("ss: %s"%e)
    if p.returncode!=0: done("ss exit %d"%p.returncode)
    lines=[l for l in p.stdout.splitlines() if l.strip()]
    if not lines: done("nothing listening on port %s"%port)
    pids=set(re.findall(r"pid=([0-9]+)",p.stdout))
    if len(pids)!=1: done("%d named processes on port %s"%(len(pids),port))
    pid=pids.pop()
if not pid.isdigit(): done("pid %r"%pid)
def start_of():
    with open(os.path.join(PROC,pid,"stat")) as f: st=f.read()
    return st[st.rindex(")")+2:].split()[19]
try:
    start=start_of()
    with open(os.path.join(PROC,pid,"status")) as f: status=f.read()
except (OSError,ValueError,IndexError) as e:
    done("/proc/%s: %s"%(pid,e))
out["pid"],out["start"]=int(pid),start
for line in status.splitlines():
    f=line.split()
    if len(f)>=3 and f[0] in ("VmHWM:","VmRSS:") and f[1].isdigit() and f[2]=="kB":
        out["VmHWMBytes" if f[0]=="VmHWM:" else "VmRSSBytes"]=int(f[1])*1024
if out["VmHWMBytes"] is None: done("no VmHWM in /proc/%s/status"%pid)
if mode=="reset":
    try:
        with open(os.path.join(PROC,pid,"clear_refs"),"w") as f: f.write("5")
        if start_of()!=start: done("the process changed during the reset")
    except (OSError,ValueError,IndexError) as e:
        done("reset: %s"%e)
    out["reset"]=True
done()
