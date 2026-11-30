import json,re,subprocess,sys,urllib.request,urllib.parse
# ADDR VOLUME HOST: whether the holder at its status address ADDR serves VOLUME,
# identity-checked: its GET /status names VOLUME with FrontendPrimaryReady, AND
# the status port's listener is one process, the same pid and start time (field
# 22 of /proc/PID/stat) read BEFORE and AFTER the status read, which are
# printed. Runs where the holder's listener is seen (its network namespace).
# look is typed (product/actions.json, the serving part): named (that bracketed
# identity, the status read answered); nothing_listening (both listener reads
# succeeded and found no process on the port); could_not_look (a listener read
# failed, more than one or an unnamed owner, the owner changed across the read,
# or the status read failed under an owner). Not answering, another volume, no
# single listener: serving false; pid and start null unless named. HOST is
# echoed (the label).
addr,vol,host=sys.argv[1],sys.argv[2],sys.argv[3]
port=addr.rsplit(":",1)[1]
def owner():
    # ("one", (pid, start)) | ("none", None) | ("unknown", None)
    try:
        p=subprocess.run(["ss","-Hltnp","sport = :"+port],capture_output=True,text=True)
    except OSError:
        return "unknown",None
    if p.returncode!=0:
        return "unknown",None
    lines=[l for l in p.stdout.splitlines() if l.strip()]
    if not lines:
        return "none",None
    pids=set()
    for l in lines:
        found=re.findall(r"pid=([0-9]+)",l)
        if not found:
            return "unknown",None   # a listener ss cannot name
        pids.update(found)
    if len(pids)!=1:
        return "unknown",None
    pid=pids.pop()
    try:
        st=open("/proc/%s/stat"%pid).read()
        return "one",(int(pid),st[st.rindex(")")+2:].split()[19])
    except (OSError,ValueError,IndexError):
        return "unknown",None
before=owner()
answered,ready=False,False
try:
    b=json.load(urllib.request.urlopen("http://"+addr+"/status?"+urllib.parse.urlencode({"volume":vol}),timeout=3))
    answered=True
    ready=b.get("VolumeID")==vol and b.get("FrontendPrimaryReady") is True
except Exception:
    pass
after=owner()
out={"host":host,"serving":False,"pid":None,"start":None,"look":"could_not_look"}
if before[0]=="none" and after[0]=="none":
    out["look"]="nothing_listening"
elif before[0]=="one" and after[0]=="one" and before[1]==after[1] and answered:
    out.update(serving=bool(ready),pid=after[1][0],start=after[1][1],look="named")
print(json.dumps(out))
