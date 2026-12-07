import json,re,subprocess,sys,urllib.error,urllib.request,urllib.parse
# ADDR VOLUME: the holder's chunk store usage for VOLUME from its own GET
# /status/chunk?volume=VOLUME at its status address ADDR, one request:
# {"chunk": {answered, http_status, code, metadata_guard,
# metadata_guard_present, body, error, owner_pid, owner_start, owner_look}}.
# answered is true only for a 200 whose body is a JSON object (the holder
# answers 200 only for the volume it serves; another volume is a 404
# volume_not_served); body is that object as decoded (snapshots,
# dependents, own_chunks, foreign_chunks, metadata_guard as sent).
# metadata_guard is the body's field as sent and metadata_guard_present
# whether it was sent: the holder omits it when its catalog ran no probe,
# so absent is present false with metadata_guard null, never "", and a sent
# value (filer_chunk_condition, page_reread_only) is kept as it came. Any
# other answer is answered false, body null, present false: http_status
# the HTTP status if one came (null for no answer), code the JSON error
# body's code if it has one (volume_not_served, not_chunk_volume), error
# naming why. owner_pid and owner_start name the process on the status
# port, the same pid and start time (field 22 of /proc/PID/stat) read before
# AND after the request (owner_look named); otherwise both null with
# owner_look nothing_listening (no process on the port, both reads) or
# could_not_look. TIMEOUT (seconds, at most 300: the holder's own operation
# deadline is 5 min, and Usage walks the current root's refs through the
# filer) bounds the request; elapsed_ms is its wall time. Always exits 0 with
# one JSON object.
import time
addr,vol=sys.argv[1],sys.argv[2]
limit=min(300.0,max(1.0,float(sys.argv[3]) if len(sys.argv)>3 else 300.0))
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
out={"answered":False,"http_status":None,"code":None,"metadata_guard":None,"metadata_guard_present":False,"body":None,"error":"",
     "owner_pid":None,"owner_start":None,"owner_look":"could_not_look","elapsed_ms":None,"timeout_s":limit}
before=owner()
t0=time.monotonic()
try:
    r=urllib.request.urlopen("http://"+addr+"/status/chunk?"+urllib.parse.urlencode({"volume":vol}),timeout=limit)
    out["http_status"]=r.status
    raw=r.read()
except urllib.error.HTTPError as e:
    out["http_status"]=e.code
    msg="HTTP %d"%e.code
    try:
        eb=json.loads(e.read())
    except Exception:
        eb=None
    if isinstance(eb,dict) and isinstance(eb.get("code"),str):
        out["code"]=eb["code"]
        msg+=": %s: %s"%(eb["code"],eb.get("message",""))
    out["error"]=msg[:200]
except Exception as e:
    out["error"]=(type(e).__name__+": "+str(e))[:200]
else:
    try:
        b=json.loads(raw)
    except Exception as e:
        b=None
        out["error"]=("HTTP %d, not JSON: %s"%(out["http_status"],e))[:200]
    if not out["error"]:
        if not isinstance(b,dict):
            out["error"]="HTTP %d, not a JSON object"%out["http_status"]
        elif out["http_status"]!=200:
            out["error"]="HTTP %d"%out["http_status"]
        else:
            out.update(answered=True,body=b,metadata_guard=b.get("metadata_guard"),metadata_guard_present="metadata_guard" in b)
out["elapsed_ms"]=int((time.monotonic()-t0)*1000)
after=owner()
if before[0]=="one" and after[0]=="one" and before[1]==after[1]:
    out.update(owner_pid=after[1][0],owner_start=after[1][1],owner_look="named")
elif before[0]=="none" and after[0]=="none":
    out["owner_look"]="nothing_listening"
print(json.dumps({"chunk":out}))
