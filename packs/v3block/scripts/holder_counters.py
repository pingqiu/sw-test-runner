import json,sys,urllib.request,urllib.parse
# ADDR VOLUME: the holder's GET /status/durable?volume=VOLUME, reduced to what C5
# reads: the process identity, the HEAD-write counters by cause (acknowledged and
# unknown) and the maintenance loop's last pass, and whether a pass is running now
# (Running: its inProgress and currentStartNs, null when the holder sent neither). A
# key the holder did not send is null (absent counters, never zero); exit 1 when the
# answer is not one volume's.
addr,vol=sys.argv[1],sys.argv[2]
b=json.load(urllib.request.urlopen("http://"+addr+"/status/durable?"+urllib.parse.urlencode({"volume":vol}),timeout=10))
vs=[v for v in (b.get("Volumes") or []) if v.get("VolumeID")==vol]
if len(vs)!=1: sys.exit("status/durable: %d entries for %s"%(len(vs),vol))
v=vs[0]; m=(v.get("Chunk") or {}).get("Maintenance") or {}
run={k:m[k] for k in ("inProgress","currentStartNs") if k in m} or None
print(json.dumps({"ProcessID":b.get("ProcessID"),"HeadWrites":v.get("HeadWrites"),"UnknownOutcome":v.get("UnknownOutcome"),"LastPass":m.get("lastPass"),"PassesOk":m.get("passesOk"),"Running":run}))
