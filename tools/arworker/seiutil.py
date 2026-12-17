"""MVC-SYNC-TS-001 SEI (internal/sei/sei.go'nun Python karşılığı): kayıt videosundan kare damgasını okur; testler için damga üretir/ekler."""
import struct

UUID = b"MVC-SYNC-TS-001\x00"
PAYLOAD_LEN = 29


def _start_code_len(b, i):
    if i + 2 >= len(b) or b[i] != 0 or b[i + 1] != 0:
        return 0
    if b[i + 2] == 1:
        return 3
    if i + 3 < len(b) and b[i + 2] == 0 and b[i + 3] == 1:
        return 4
    return 0


def _next_start(b, frm):
    end = len(b)
    for i in range(frm, len(b) - 2):
        if b[i] == 0 and b[i + 1] == 0 and b[i + 2] == 1:
            end = i
            break
    while end > frm and b[end - 1] == 0:
        end -= 1
    return end


def _unescape(b):
    out = bytearray()
    i = 0
    while i < len(b):
        if i + 2 < len(b) and b[i] == 0 and b[i + 1] == 0 and b[i + 2] == 3:
            out += b"\x00\x00"
            i += 3
            continue
        out.append(b[i])
        i += 1
    return bytes(out)


def _escape(b):
    out = bytearray()
    zeros = 0
    for c in b:
        if zeros == 2 and c <= 3:
            out.append(3)
            zeros = 0
        out.append(c)
        zeros = zeros + 1 if c == 0 else 0
    return bytes(out)


def _find_in_rbsp(r):
    i, n = 0, len(r)
    while i < n:
        typ = 0
        while i < n and r[i] == 0xFF:
            typ += 255
            i += 1
        if i >= n:
            break
        typ += r[i]
        i += 1
        size = 0
        while i < n and r[i] == 0xFF:
            size += 255
            i += 1
        if i >= n:
            break
        size += r[i]
        i += 1
        if i + size > n:
            break
        if typ == 5 and size >= PAYLOAD_LEN and r[i:i + 16] == UUID:
            b = i + 16
            seq, = struct.unpack(">I", r[b:b + 4])
            ts, = struct.unpack(">q", r[b + 4:b + 12])
            return seq, ts, r[b + 12]
        i += size
    return None


def parse_sei(au):
    """Annex-B access unit -> (seq, ts_mono_ns, kind) ya da None."""
    i = 0
    while i + 2 < len(au):
        cl = _start_code_len(au, i)
        if cl == 0:
            i += 1
            continue
        start = i + cl
        end = _next_start(au, start)
        if start < end and au[start] & 0x1F == 6:
            r = _find_in_rbsp(_unescape(au[start + 1:end]))
            if r:
                return r
        i = end
    return None


def build_sei(seq, ts_mono_ns, kind=0):
    rbsp = bytes([5, PAYLOAD_LEN]) + UUID + struct.pack(">Iq", seq, ts_mono_ns) + bytes([kind, 0x80])
    return b"\x00\x00\x00\x01\x06" + _escape(rbsp)


def inject_sei(au, seq, ts_mono_ns, kind=0):
    """Damgayı ilk dilim NAL'ından (tür 1/5) önce ekler (AUD/SPS/PPS/SEI sonrası)."""
    i = 0
    while i + 2 < len(au):
        cl = _start_code_len(au, i)
        if cl == 0:
            i += 1
            continue
        start = i + cl
        if start < len(au) and au[start] & 0x1F in (1, 5):
            return au[:i] + build_sei(seq, ts_mono_ns, kind) + au[i:]
        i = _next_start(au, start)
    return build_sei(seq, ts_mono_ns, kind) + au
