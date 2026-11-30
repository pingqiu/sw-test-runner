import json,sys,urllib.request,urllib.parse
# ADDR VOLUME: the holder's typed memory and chunk-layer counters, from two
# routes: GET /status?volume=VOLUME (Memory: the process's memory at the time
# of the request) and GET /status/durable?volume=VOLUME (Volumes[].Chunk.Stats:
# LastCut, DirtyChunks, KnownZeroChunks, ReconcileDone/Total, CutSeq, ...).
# A source the holder did not answer or did not send is null, with why in
# Unread: absent, never zero. Always exit 0 with one JSON object.
addr,vol=sys.argv[1],sys.argv[2]
q=urllib.parse.urlencode({"volume":vol})
out={"Memory":None,"ChunkStats":None,"Unread":{}}
def get(route):
    return json.load(urllib.request.urlopen("http://"+addr+route+"?"+q,timeout=10))
try:
    m=get("/status").get("Memory")
    if isinstance(m,dict): out["Memory"]=m
    else: out["Unread"]["Memory"]="/status has no Memory object"
except Exception as e:
    out["Unread"]["Memory"]="/status: %s"%e
try:
    vs=[v for v in (get("/status/durable").get("Volumes") or []) if v.get("VolumeID")==vol]
    st=((vs[0].get("Chunk") or {}).get("Stats")) if len(vs)==1 else None
    if isinstance(st,dict): out["ChunkStats"]=st
    elif len(vs)!=1: out["Unread"]["ChunkStats"]="/status/durable: %d entries for %s"%(len(vs),vol)
    else: out["Unread"]["ChunkStats"]="/status/durable: no Chunk.Stats for %s"%vol
except Exception as e:
    out["Unread"]["ChunkStats"]="/status/durable: %s"%e
print(json.dumps(out))
