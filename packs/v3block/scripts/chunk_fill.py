import hashlib,json,os,sys
# DEV CHUNKS CHUNK_BLOCKS VOLUME ROUND: V0 pattern 2, one distinct 4096-byte
# block in each chunk of the device, written by this ONE process. Chunk k
# (0 <= k < CHUNKS) gets its first block, lba = k*CHUNK_BLOCKS, holding the
# tag VOLUME|ROUND|<lba>| repeated to 4096 bytes (v3_op_write's content for
# that lba and round); no other byte is written. The device must be exactly
# CHUNKS*CHUNK_BLOCKS*4096 bytes, else nothing is written (exit 2). One
# fsync(2) after the last write; exit 0 only after it returns. Stdout: the
# sha256 of the per-block sha256 hex digests, one per line in lba order.
# The writes are buffered and the one fsync flushes them all: the fill's wall
# time is the device's writeback, not a per-write guest latency, and must
# never be read as one.
BS=4096
dev,chunks,cb,vol,rnd=sys.argv[1],int(sys.argv[2]),int(sys.argv[3]),sys.argv[4],sys.argv[5]
if chunks<1 or cb<1: sys.stderr.write("chunks and chunk blocks must be positive: nothing written\n"); sys.exit(2)
fd=os.open(dev,os.O_WRONLY|getattr(os,"O_BINARY",0))
size=os.lseek(fd,0,os.SEEK_END)
if size!=chunks*cb*BS:
    sys.stderr.write("device is %d bytes, not %d chunks of %d blocks (%d): nothing written\n"%(size,chunks,cb,chunks*cb*BS)); sys.exit(2)
digest=hashlib.sha256()
for k in range(chunks):
    lba=k*cb; t=("%s|%s|%d|"%(vol,rnd,lba)).encode()
    b=(t*(BS//len(t)+1))[:BS]
    os.lseek(fd,lba*BS,os.SEEK_SET)
    if os.write(fd,b)!=BS: sys.stderr.write("short write at lba %d\n"%lba); sys.exit(1)
    digest.update((hashlib.sha256(b).hexdigest()+"\n").encode())
os.fsync(fd); os.close(fd)
print(digest.hexdigest())
