import json,os,re,shlex,subprocess,sys
# B6 accounting, one JSON object on stdout, always exit 0. A value not read is
# null with its why (never zero).
#
#   net-setup TABLE PORTS [ADDR]
#                           create nftables table inet TABLE with two counters:
#                           tx = tcp to any of PORTS (comma list) leaving this
#                           host, rx = tcp from them arriving; with ADDR (an
#                           IPv4 address: the store's) only traffic to and from
#                           ADDR counts. Bytes are IP-layer (headers included).
#                           Refused if the table exists (another run's), a port
#                           is not a number or ADDR is not an IPv4 address.
#                           Needs root.
#   net-read TABLE          the two counters' bytes and packets.
#   net-teardown TABLE      delete the table (only this name).
#   store ROOT [WEED MASTER PATH]
#                           local: apparent and allocated bytes and the file
#                           count under ROOT; seaweedfs (when WEED is given):
#                           the bytes and blocks `fs.du PATH` reports through
#                           `WEED shell -master MASTER` (WEED is split as a
#                           shell word list: a path, or a command and its args),
#                           and the volume servers' stored bytes: the sum of the
#                           sizes `volume.list` reports (what the store holds,
#                           overwritten and deleted needles included until a
#                           vacuum), beside fs.du's logical size.
#   cgroup DIR              the run's cgroup v2 subtree (v3_cgroup_start's value):
#                           cpu.stat usage/user/system usec, memory.current and
#                           memory.peak of DIR and of each cgroup below it (two
#                           levels): cumulative over every process that ran in it,
#                           so a row's delta is the step's CPU even across holder
#                           restarts. memory.peak is since the cgroup's creation.
#
# Test seams: B6_NFT (the nft command), B6_WEED_TIMEOUT.
NFT=os.environ.get("B6_NFT","nft").split()
NAME=re.compile(r"^[a-z][a-z0-9_]{0,30}$")

def run(argv,inp=None,timeout=30):
    try:
        p=subprocess.run(argv,input=inp,capture_output=True,text=True,timeout=timeout)
    except Exception as e:
        return None,"",str(e)
    return p.returncode,p.stdout,p.stderr

def ports_of(spec):
    ps=[]
    for x in spec.split(","):
        x=x.strip()
        if not x.isdigit() or not 0<int(x)<65536:
            raise ValueError("not a port: %r"%x)
        ps.append(int(x))
    if not ps:
        raise ValueError("no ports")
    return sorted(set(ps))

IPV4=re.compile(r"^(25[0-5]|2[0-4]\d|1?\d?\d)(\.(25[0-5]|2[0-4]\d|1?\d?\d)){3}$")

def ruleset(table,ports,addr=None):
    s="{ "+", ".join(str(p) for p in ports)+" }"
    d=("ip daddr %s "%addr) if addr else ""
    o=("ip saddr %s "%addr) if addr else ""
    return ("table inet %s {\n"
            " chain out { type filter hook output priority 0; policy accept; %stcp dport %s counter comment \"tx\"; }\n"
            " chain in { type filter hook input priority 0; policy accept; %stcp sport %s counter comment \"rx\"; }\n"
            "}\n")%(table,d,s,o,s)

def counters(doc):
    """tx/rx bytes and packets from `nft -j list table` output."""
    out={"tx_bytes":None,"tx_packets":None,"rx_bytes":None,"rx_packets":None}
    for item in json.loads(doc).get("nftables",[]):
        r=item.get("rule")
        if not r:
            continue
        kind=r.get("comment")
        if kind not in ("tx","rx"):
            continue
        for e in r.get("expr",[]):
            c=e.get("counter") if isinstance(e,dict) else None
            if isinstance(c,dict):
                out[kind+"_bytes"]=c.get("bytes")
                out[kind+"_packets"]=c.get("packets")
    return out

def net_setup(table,spec,addr=None):
    out={"table":table,"ports":None,"addr":addr,"ok":False,"why":""}
    if not NAME.match(table):
        out["why"]="table name refused: %r"%table; return out
    if addr is not None and not IPV4.match(addr):
        out["why"]="not an IPv4 address: %r"%addr; return out
    try:
        out["ports"]=ports_of(spec)
    except ValueError as e:
        out["why"]=str(e); return out
    code,_,_=run(NFT+["list","table","inet",table])
    if code==0:
        out["why"]="table inet %s exists: not this run's"%table; return out
    code,_,err=run(NFT+["-f","-"],inp=ruleset(table,out["ports"],addr))
    if code!=0:
        out["why"]="nft -f: exit %s: %s"%(code,err.strip()[:300]); return out
    out["ok"]=True
    return out

def net_read(table):
    out={"table":table,"tx_bytes":None,"tx_packets":None,"rx_bytes":None,"rx_packets":None,"why":""}
    if not NAME.match(table):
        out["why"]="table name refused: %r"%table; return out
    code,doc,err=run(NFT+["-j","list","table","inet",table])
    if code!=0:
        out["why"]="nft list: exit %s: %s"%(code,err.strip()[:300]); return out
    try:
        out.update(counters(doc))
    except Exception as e:
        out["why"]="unreadable nft json: %s"%e; return out
    missing=[k for k in ("tx_bytes","rx_bytes") if out[k] is None]
    if missing:
        out["why"]="no counter for "+",".join(missing)
    return out

def net_teardown(table):
    out={"table":table,"ok":False,"why":""}
    if not NAME.match(table):
        out["why"]="table name refused: %r"%table; return out
    code,_,err=run(NFT+["delete","table","inet",table])
    if code!=0:
        out["why"]="nft delete: exit %s: %s"%(code,err.strip()[:300]); return out
    out["ok"]=True
    return out

# weed 4.53 prints "block:   0\tlogical size:  20136\t/path"; older builds "byte:" in its place
FSDU=re.compile(r"block:\s*(\d+)\s+(?:logical size|byte):\s*(\d+)\s+(\S+)")

def fsdu_total(text,path):
    """The block and byte counts fs.du prints for PATH (its total line)."""
    want=path.rstrip("/") or "/"
    hit=None
    for line in text.splitlines():
        m=FSDU.search(line)
        if m and (m.group(3).rstrip("/") or "/")==want:
            hit=(int(m.group(1)),int(m.group(2)))
    return hit

# weed 4.53: "volume Id:1, Size:1052807000, ..., DeletedByteCount:1052790945, ..." (older: "id:1 size:...")
VOL=re.compile(r"\bid:(\d+)\b.*?\bsize:(\d+)\b",re.I)
VOLDEL=re.compile(r"\bDeletedByteCount:(\d+)\b")

def volume_sizes(text):
    """volume id -> (size, deleted bytes) from `volume.list` (each volume's
    line once; a replicated volume is listed per server, so the largest
    replica counts). Deleted bytes are 0 when the line has none."""
    out={}
    for line in text.splitlines():
        m=VOL.search(line)
        if m:
            i,n=int(m.group(1)),int(m.group(2))
            dm=VOLDEL.search(line); dl=int(dm.group(1)) if dm else 0
            if i not in out or n>out[i][0]:
                out[i]=(n,dl)
    return out

def store(root,weed=None,master=None,path=None):
    out={"root":root,"local_apparent_bytes":None,"local_allocated_bytes":None,"local_files":None,
         "seaweedfs_path":path,"seaweedfs_bytes":None,"seaweedfs_blocks":None,"seaweedfs_volume_bytes":None,
         "seaweedfs_volumes":None,"seaweedfs_deleted_bytes":None,"why":{}}
    try:
        if not os.path.isdir(root):
            raise OSError("not a directory")
        app=alloc=n=0
        blocks=True
        for d,_,files in os.walk(root):
            for f in files:
                try:
                    st=os.lstat(os.path.join(d,f))
                except OSError:
                    continue
                app+=st.st_size; n+=1
                if hasattr(st,"st_blocks"):
                    alloc+=st.st_blocks*512
                else:
                    blocks=False
        out.update(local_apparent_bytes=app,local_files=n)
        if blocks:
            out["local_allocated_bytes"]=alloc
        else:
            out["why"]["local_allocated"]="this platform reports no st_blocks"
    except OSError as e:
        out["why"]["local"]=str(e)
    if weed:
        argv=shlex.split(weed,posix=os.name!="nt")+["shell","-master",master]
        wt=int(os.environ.get("B6_WEED_TIMEOUT","120"))
        code,text,err=run(argv,inp="fs.du %s\nexit\n"%path,timeout=wt)
        hit=fsdu_total(text or "",path) if code==0 else None
        if hit is None:
            out["why"]["seaweedfs"]="fs.du gave no total for %s (exit %s): %s"%(path,code,(err or text or "").strip()[:300])
        else:
            out["seaweedfs_blocks"],out["seaweedfs_bytes"]=hit
        code,text,err=run(argv,inp="volume.list\nexit\n",timeout=wt)
        vols=volume_sizes(text or "") if code==0 else None
        if not vols:
            out["why"]["seaweedfs_volumes"]="volume.list gave no volume (exit %s): %s"%(code,(err or text or "").strip()[:300])
        else:
            out["seaweedfs_volumes"]=len(vols)
            out["seaweedfs_volume_bytes"]=sum(v[0] for v in vols.values())
            out["seaweedfs_deleted_bytes"]=sum(v[1] for v in vols.values())
    return out

def cg_read(d):
    one={"usage_usec":None,"user_usec":None,"system_usec":None,"memory_current":None,"memory_peak":None}
    why=[]
    try:
        for line in open(os.path.join(d,"cpu.stat")):
            k,_,v=line.partition(" ")
            if k in ("usage_usec","user_usec","system_usec"):
                one[k]=int(v)
    except (OSError,ValueError) as e:
        why.append("cpu.stat: %s"%e)
    for f,k in (("memory.current","memory_current"),("memory.peak","memory_peak")):
        try:
            one[k]=int(open(os.path.join(d,f)).read().strip())
        except (OSError,ValueError) as e:
            why.append("%s: %s"%(f,e))
    if why:
        one["why"]="; ".join(why)
    return one

def cgroup(d):
    out={"dir":d,"total":None,"children":{},"why":"",
         "memory_peak_scope":"since the cgroup's creation: the run's peak so far, not one scenario's"}
    if not os.path.isdir(d):
        out["why"]="not a directory: %s"%d; return out
    out["total"]=cg_read(d)
    for depth1 in sorted(os.listdir(d)):
        p1=os.path.join(d,depth1)
        if not os.path.isdir(p1):
            continue
        out["children"][depth1]=cg_read(p1)
        for depth2 in sorted(os.listdir(p1)):
            p2=os.path.join(p1,depth2)
            if os.path.isdir(p2):
                out["children"][depth1+"/"+depth2]=cg_read(p2)
    return out

def main(a):
    if not a:
        return {"why":"usage: net-setup|net-read|net-teardown|store"}
    cmd=a[0]
    if cmd=="net-setup" and len(a) in (3,4): return net_setup(*a[1:])
    if cmd=="net-read" and len(a)==2: return net_read(a[1])
    if cmd=="net-teardown" and len(a)==2: return net_teardown(a[1])
    if cmd=="store" and len(a) in (2,5): return store(*a[1:])
    if cmd=="cgroup" and len(a)==2: return cgroup(a[1])
    return {"why":"bad arguments: %r"%a}

if __name__=="__main__":
    print(json.dumps(main(sys.argv[1:]),sort_keys=True))
