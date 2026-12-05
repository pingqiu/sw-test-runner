import json,sys,urllib.request,urllib.parse
addr,vol=sys.argv[1],sys.argv[2]
u="http://"+addr+"/status/durable?"+urllib.parse.urlencode({"volume":vol})
b=json.load(urllib.request.urlopen(u,timeout=5))
vs=[v for v in (b.get("Volumes") or []) if v.get("VolumeID")==vol]
m=((vs[0].get("Chunk") or {}).get("Maintenance")) if len(vs)==1 else None
out=dict(m) if isinstance(m,dict) else {}
out["present"]=isinstance(m,dict)
print(json.dumps({"maintenance":out}))
