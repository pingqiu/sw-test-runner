import json,re,sys,urllib.request
# URL: the SeaweedFS filer's Prometheus metrics (weed filer -metricsPort), its
# request counters only: every sample of a SeaweedFS_filer* metric whose name
# ends _total (SeaweedFS_filerStore_request_total{store,type}: the store's
# find, insert, update, delete and list operations; SeaweedFS_filer_request_total
# {code,type}: HTTP requests by method), keyed by the sample's name and labels as
# printed. A counter the filer did not print is absent, never zero. Exit 1 when
# the endpoint does not answer.
url=sys.argv[1]
try:
    text=urllib.request.urlopen(url,timeout=10).read().decode("utf-8","replace")
except Exception as e:
    sys.exit("metrics: %s"%e)
out={}
for line in text.splitlines():
    m=re.match(r"^(SeaweedFS_filer[A-Za-z0-9_]*_total)(\{[^}]*\})?\s+(\S+)$",line.strip())
    if not m: continue
    try: v=float(m.group(3))
    except ValueError: continue
    out[m.group(1)+(m.group(2) or "")]=int(v) if v==int(v) else v
print(json.dumps({"counters":out}))
