// Package sei: H.264 Annex-B "MVC-SYNC-TS-001" SEI okuyucu/yazıcı.
// RALPH SeiSyncStamp.java ile byte-byte uyumlu (eski frontend/seiSyncStamp.ts'in Go portu).
//
// NAL type 6, payload_type 5 (user_data_unregistered), payload_size 29:
//
//	uuid 16B "MVC-SYNC-TS-001\0" | seq u32 BE | ts_mono_ns i64 BE | kind u8 (0 capture, 1 receive)
package sei

import (
	"bytes"
	"encoding/binary"
)

var uuid = [16]byte{'M', 'V', 'C', '-', 'S', 'Y', 'N', 'C', '-', 'T', 'S', '-', '0', '0', '1', 0}

const payloadLen = 29

type Stamp struct {
	Seq      uint32
	TsMonoNs int64
	Kind     uint8
}

func startCodeLen(b []byte, i int) int {
	if i+2 >= len(b) || b[i] != 0 || b[i+1] != 0 {
		return 0
	}
	if b[i+2] == 1 {
		return 3
	}
	if i+3 < len(b) && b[i+2] == 0 && b[i+3] == 1 {
		return 4
	}
	return 0
}

// nextStartCode `from`'dan sonraki NAL'ın bittiği yeri döner. Bir sonraki start code 4 baytlıksa
// onun baştaki 0x00'ı bu NAL'a ait sayılmaz (trailing zero kırpılır), böylece [start,end) tam NAL'dır.
func nextStartCode(b []byte, from int) int {
	end := len(b)
	for i := from; i+2 < len(b); i++ {
		if b[i] == 0 && b[i+1] == 0 && b[i+2] == 1 {
			end = i
			break
		}
	}
	for end > from && b[end-1] == 0 {
		end--
	}
	return end
}

func unescape(b []byte) []byte {
	out := make([]byte, 0, len(b))
	for i := 0; i < len(b); {
		if i+2 < len(b) && b[i] == 0 && b[i+1] == 0 && b[i+2] == 3 {
			out = append(out, 0, 0)
			i += 3
			continue
		}
		out = append(out, b[i])
		i++
	}
	return out
}

func escape(b []byte) []byte {
	out := make([]byte, 0, len(b)+4)
	zeros := 0
	for _, c := range b {
		if zeros == 2 && c <= 3 {
			out = append(out, 3)
			zeros = 0
		}
		out = append(out, c)
		if c == 0 {
			zeros++
		} else {
			zeros = 0
		}
	}
	return out
}

// Parse bir Annex-B access unit içindeki ilk MVC sync damgasını döner.
func Parse(au []byte) (Stamp, bool) {
	for i := 0; i+2 < len(au); {
		cl := startCodeLen(au, i)
		if cl == 0 {
			i++
			continue
		}
		start := i + cl
		end := nextStartCode(au, start)
		if start < end && au[start]&0x1f == 6 {
			if s, ok := findInRbsp(unescape(au[start+1 : end])); ok {
				return s, true
			}
		}
		i = end
	}
	return Stamp{}, false
}

func findInRbsp(r []byte) (Stamp, bool) {
	i, n := 0, len(r)
	for i < n {
		typ := 0
		for i < n && r[i] == 0xff {
			typ += 255
			i++
		}
		if i >= n {
			break
		}
		typ += int(r[i])
		i++
		size := 0
		for i < n && r[i] == 0xff {
			size += 255
			i++
		}
		if i >= n {
			break
		}
		size += int(r[i])
		i++
		if i+size > n {
			break
		}
		if typ == 5 && size >= payloadLen && bytes.Equal(r[i:i+16], uuid[:]) {
			b := i + 16
			return Stamp{
				Seq:      binary.BigEndian.Uint32(r[b:]),
				TsMonoNs: int64(binary.BigEndian.Uint64(r[b+4:])),
				Kind:     r[b+12],
			}, true
		}
		i += size
	}
	return Stamp{}, false
}

// Build 00 00 00 01 06 ... biçiminde tam SEI NAL birimi üretir.
func Build(s Stamp) []byte {
	rbsp := make([]byte, 0, 2+payloadLen+1)
	rbsp = append(rbsp, 5, payloadLen)
	rbsp = append(rbsp, uuid[:]...)
	rbsp = binary.BigEndian.AppendUint32(rbsp, s.Seq)
	rbsp = binary.BigEndian.AppendUint64(rbsp, uint64(s.TsMonoNs))
	rbsp = append(rbsp, s.Kind, 0x80)
	return append([]byte{0, 0, 0, 1, 6}, escape(rbsp)...)
}

// Inject damgayı AU'ya ekler: AUD/SPS/PPS varsa onlardan sonra, yoksa en başa.
// AU içinde zaten bir MVC damgası varsa önce o NAL çıkarılır (çift damga olmaz).
func Inject(au []byte, s Stamp) []byte {
	au = Strip(au)
	at := 0
	for i := 0; i+2 < len(au); {
		cl := startCodeLen(au, i)
		if cl == 0 {
			i++
			continue
		}
		start := i + cl
		if start >= len(au) {
			break
		}
		t := au[start] & 0x1f
		end := nextStartCode(au, start)
		if t == 7 || t == 8 || t == 9 {
			at = end
			i = end
			continue
		}
		break
	}
	nal := Build(s)
	out := make([]byte, 0, len(au)+len(nal))
	out = append(out, au[:at]...)
	out = append(out, nal...)
	return append(out, au[at:]...)
}

// Strip AU içindeki MVC sync SEI NAL'larını çıkarır (başka SEI'lara dokunmaz).
func Strip(au []byte) []byte {
	var out []byte
	copied := 0
	for i := 0; i+2 < len(au); {
		cl := startCodeLen(au, i)
		if cl == 0 {
			i++
			continue
		}
		start := i + cl
		end := nextStartCode(au, start)
		if start < end && au[start]&0x1f == 6 {
			if _, ok := findInRbsp(unescape(au[start+1 : end])); ok {
				out = append(out, au[copied:i]...)
				copied = end
			}
		}
		i = end
	}
	if copied == 0 {
		return au
	}
	return append(out, au[copied:]...)
}
