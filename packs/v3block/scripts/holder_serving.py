import json,re,subprocess,sys,urllib.request,urllib.parse
# ADDR VOLUME HOST: whether the holder at its status address ADDR serves VOLUME,
# identity-checked: its GET /status names VOLUME with FrontendPrimaryReady, AND
# the status port's listener is one process, whose pid and start time (field 22
# of /proc/PID/stat) are printed. Runs where the holder's listener is seen (its
# network namespace). Not answering, another volume, no single listener: serving
# false; pid and start null when no listener is named. HOST is echoed (the label).
addr,vol,host=sys.argv[1],sys.argv[2],sys.argv[3]
port=addr.rsplit(":",1)[1]
pid=start=None
out=subprocess.run(["ss","-Hltnp","sport = :"+port],capture_output=True,text=True).stdout
pids=sorted(set(re.findall(r"pid=([0-9]+)",out)))
if len(pids)==1:
    try:
        st=open("/proc/%s/stat"%pids[0]).read()
        pid,start=int(pids[0]),st[st.rindex(")")+2:].split()[19]
    except OSError:
        pid=start=None
ready=False
try:
    b=json.load(urllib.request.urlopen("http://"+addr+"/status?"+urllib.parse.urlencode({"volume":vol}),timeout=3))
    ready=b.get("VolumeID")==vol and b.get("FrontendPrimaryReady") is True
except Exception:
    ready=False
print(json.dumps({"host":host,"serving":bool(ready and pid is not None),"pid":pid,"start":start}))
