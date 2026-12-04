import json,sys,urllib.error,urllib.request,urllib.parse
# ADDR VOLUME: the holder's readiness for VOLUME from its own GET /status at
# its status address ADDR, one request, no master call:
# {"status": {answered, ready, volume_id, not_ready_reason, master_wait,
# authority_role, epoch, error}}. ready is FrontendPrimaryReady of an answer
# naming VOLUME (the holder may serve guest I/O); not_ready_reason is its
# NotReadyReason (lease_not_held: a workspace primary without a granted
# lease), master_wait its MasterWait. A request that gets no answer, or an
# answer that does not name VOLUME (the holder answers 404 for another
# volume), is answered false and ready false, with error naming why: a
# holder that no longer answers is not ready. Always exits 0 with one JSON
# object, so every try of an await reads the field.
addr,vol=sys.argv[1],sys.argv[2]
out={"answered":False,"ready":False,"volume_id":None,"not_ready_reason":None,"master_wait":None,"authority_role":None,"epoch":None,"error":""}
try:
    b=json.load(urllib.request.urlopen("http://"+addr+"/status?"+urllib.parse.urlencode({"volume":vol}),timeout=2))
except urllib.error.HTTPError as e:
    out["error"]="HTTP %d"%e.code
except Exception as e:
    out["error"]=(type(e).__name__+": "+str(e))[:200]
else:
    if not isinstance(b,dict):
        out["error"]="not a JSON object"
    else:
        out.update(answered=True,volume_id=b.get("VolumeID"),
                   ready=b.get("VolumeID")==vol and b.get("FrontendPrimaryReady") is True,
                   not_ready_reason=b.get("NotReadyReason",""),master_wait=b.get("MasterWait"),
                   authority_role=b.get("AuthorityRole"),epoch=b.get("Epoch",b.get("epoch")))
print(json.dumps({"status":out}))
