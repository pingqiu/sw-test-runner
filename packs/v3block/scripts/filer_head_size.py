import json,sys,urllib.request,urllib.parse,urllib.error
# DIR: the SeaweedFS filer's JSON listing of a volume's store directory, its
# entry HEAD only, and that entry's FileSize: the encoded HEAD's bytes (the
# product writes HEAD with FileSize = len(raw)). {"entry": null}: no directory
# or no HEAD; an entry without an integer FileSize has no "bytes" (absent,
# never zero). Exit 1 when the listing fails or names HEAD twice.
d=sys.argv[1]
q=urllib.parse.urlencode({"limit":10,"namePattern":"HEAD"})
try:
    r=json.load(urllib.request.urlopen(urllib.request.Request(d+"/?"+q,headers={"Accept":"application/json"}),timeout=10))
except urllib.error.HTTPError as e:
    if e.code==404: print(json.dumps({"entry":None})); sys.exit(0)
    sys.exit("listing: %s"%e)
except Exception as e:
    sys.exit("listing: %s"%e)
es=[e for e in (r.get("Entries") or []) if str(e.get("FullPath","")).rsplit("/",1)[-1]=="HEAD"]
if len(es)>1: sys.exit("listing: %d entries named HEAD"%len(es))
if not es: print(json.dumps({"entry":None})); sys.exit(0)
n=es[0].get("FileSize"); out={}
if isinstance(n,int) and not isinstance(n,bool) and n>=0: out["bytes"]=n
print(json.dumps({"entry":out}))
