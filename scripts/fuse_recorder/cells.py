"""The bytes a recorded write puts in a file, and how a read is decoded back
into segments (FUSE-JUDGE r0 section 1).

A write of tag T at offset OFF is LEN bytes, LEN a multiple of 64, made of
cells of 64 bytes. Cell i reads

    F|<T>|<OFF>|<i>|<pad '.'>........<crc32 of the first 56 bytes, 8 hex>

so a cell names its tag and where its write put it. A read decodes each
64-byte cell at its file position into one of:

- (T, OFF, i) when the cell checks and lies where its write put it
  (position == OFF + 64*i),
- zeros, when all 64 bytes are zero (a hole, or a size grown past the
  data),
- undecodable, for anything else: a cell that does not check, a cell of
  T found somewhere T's write did not put it, a partial cell at the end.

Consecutive cells of one tag with consecutive indexes make one segment
[offset, length, T]; consecutive zero cells one [offset, length, "zeros"];
consecutive undecodable bytes one [offset, length, "undecodable"].
"whole of T" is then exactly [[0, LEN, T]] for T written at 0.

A write placed by the kernel (an O_APPEND handle, FUSE-JUDGE r6 FC-12) does
not know its offset: its cells read F|<T>|A|<i>|... and decode at any
position as (T, 'A', i); consecutive cells of T with consecutive indexes
still make one segment, so a record written twice, cut short or split by
another write shows as more than one segment or a short one.
"""
import zlib

CELL = 64
BODY = 56
MAX_TAG = 20


def _body(tag, off, i):
    head = ('F|%s|%s|%d|' % (tag, off, i)).encode('ascii')
    if len(head) > BODY:
        raise ValueError('cell head too long for tag %r at offset %d' % (tag, off))
    return head + b'.' * (BODY - len(head))


def check_tag(tag):
    if not isinstance(tag, str) or not 0 < len(tag) <= MAX_TAG or '|' in tag or ':' not in tag \
            or not tag.isascii() or not tag.isprintable():
        raise ValueError('tag %r: want writer:seq, printable ascii, at most %d chars, no |' % (tag, MAX_TAG))


def encode(tag, off, length, placed=False):
    """The bytes of a write of tag at off, length bytes; placed: the kernel
    places it (O_APPEND), and its cells name no offset."""
    check_tag(tag)
    if off < 0 or off % CELL or length <= 0 or length % CELL:
        raise ValueError('offset %d and length %d must be non-negative multiples of %d (length > 0)' % (off, length, CELL))
    out = bytearray()
    for i in range(length // CELL):
        b = _body(tag, 'A' if placed else off, i)
        out += b + ('%08x' % (zlib.crc32(b) & 0xffffffff)).encode('ascii')
    return bytes(out)


def _cell(raw, pos):
    """What one full cell at file position pos is."""
    if raw == bytes(CELL):
        return 'zeros'
    body, crc = raw[:BODY], raw[BODY:]
    try:
        if crc.decode('ascii') != '%08x' % (zlib.crc32(body) & 0xffffffff):
            return 'undecodable'
        parts = body.decode('ascii').split('|')
        if len(parts) != 5 or parts[0] != 'F' or parts[4].strip('.') != '':
            return 'undecodable'
        tag, i = parts[1], int(parts[3])
        if parts[2] == 'A':
            return (tag, 'A', i)
        off = int(parts[2])
    except (UnicodeDecodeError, ValueError):
        return 'undecodable'
    if pos != off + CELL * i:
        return 'undecodable'
    return (tag, off, i)


def decode(data, base=0):
    """Segments of data read from file offset base (a multiple of 64)."""
    if base % CELL:
        raise ValueError('a read is decoded from a cell boundary, not %d' % base)
    segs = []
    prev = None
    for k in range(0, len(data), CELL):
        raw = data[k:k + CELL]
        pos = base + k
        what = _cell(raw, pos) if len(raw) == CELL else 'undecodable'
        if isinstance(what, tuple):
            tag, off, i = what
            if segs and isinstance(prev, tuple) and prev[0] == tag and prev[1] == off and prev[2] == i - 1:
                segs[-1][1] += len(raw)
            else:
                segs.append([pos, len(raw), tag])
        else:
            if segs and prev == what:
                segs[-1][1] += len(raw)
            else:
                segs.append([pos, len(raw), what])
        prev = what
    return segs
