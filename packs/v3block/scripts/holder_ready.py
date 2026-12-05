import json,re,subprocess,sys,urllib.error,urllib.request,urllib.parse
# ADDR VOLUME: the holder's readiness for VOLUME from its own GET /status at
# its status address ADDR, one request, no master call:
# {"status": {answered, ready, volume_id, not_ready_reason, master_wait,
# authority_role, epoch, error, owner_pid, owner_start, owner_look}}.
# answered is true only for an answer naming VOLUME; then ready is its
# FrontendPrimaryReady (the holder may serve guest I/O), not_ready_reason
# its NotReadyReason (lease_not_held: a workspace primary without a granted
# lease), master_wait its MasterWait. No answer, or an answer naming
# another volume (volume_id says which), is answered false and ready false
# with error naming why; nothing of a foreign answer is taken as VOLUME's.
# owner_pid and owner_start name the process on the status port, the same
# pid and start time (field 22 of /proc/PID/stat) read before AND after the
# request (owner_look named); otherwise both null with owner_look
# nothing_listening (no process on the port, both reads) or could_not_look.
# Always exits 0 with one JSON object, so every try of an await reads the
# field.
addr,vol=sys.argv[1],sys.argv[2]
port=addr.rsplit(":",1)[1]
def owner():
    # ("one", (pid, start)) | ("none" | "other", None)
    try:
        p=subprocess.run(["ss","-Hltnp","sport = :"+port],capture_output=True,text=True)
    except OSError:
        return "other",None
    if p.returncode!=0:
        return "other",None
    lines=[l for l in p.stdout.splitlines() if l.strip()]
    if not lines:
        return "none",None
    pids=set()
    for l in lines:
        found=re.findall(r"pid=([0-9]+)",l)
        if not found:
            return "other",None
        pids.update(found)
    if len(pids)!=1:
        return "other",None
    pid=pids.pop()
    try:
        st=open("/proc/%s/stat"%pid).read()
        return "one",(pid,st[st.rindex(")")+2:].split()[19])
    except (OSError,ValueError,IndexError):
        return "other",None
out={"answered":False,"ready":False,"volume_id":None,"not_ready_reason":None,"master_wait":None,"authority_role":None,"epoch":None,"error":"",
     "owner_pid":None,"owner_start":None,"owner_look":"could_not_look"}
before=owner()
try:
    b=json.load(urllib.request.urlopen("http://"+addr+"/status?"+urllib.parse.urlencode({"volume":vol}),timeout=2))
except urllib.error.HTTPError as e:
    out["error"]="HTTP %d"%e.code
except Exception as e:
    out["error"]=(type(e).__name__+": "+str(e))[:200]
else:
    if not isinstance(b,dict):
        out["error"]="not a JSON object"
    elif b.get("VolumeID")!=vol:
        out["volume_id"]=b.get("VolumeID")
        out["error"]="the status names volume %r, not %r"%(b.get("VolumeID"),vol)
    else:
        out.update(answered=True,volume_id=vol,ready=b.get("FrontendPrimaryReady") is True,
                   not_ready_reason=b.get("NotReadyReason",""),master_wait=b.get("MasterWait"),
                   authority_role=b.get("AuthorityRole"),epoch=b.get("Epoch",b.get("epoch")))
after=owner()
if before[0]=="one" and after[0]=="one" and before[1]==after[1]:
    out.update(owner_pid=after[1][0],owner_start=after[1][1],owner_look="named")
elif before[0]=="none" and after[0]=="none":
    out["owner_look"]="nothing_listening"
print(json.dumps({"status":out}))
