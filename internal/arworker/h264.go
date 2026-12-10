package arworker

// Annex-B / RTP üzerinde anahtar kare tespiti (SPS/PPS/IDR). Yalnızca NAL türü baytlarına bakar.

// AUHasIDR: Annex-B access unit'te IDR dilimi (NAL 5) var mı.
func AUHasIDR(au []byte) bool {
	for i := 0; i+3 < len(au); i++ {
		if au[i] == 0 && au[i+1] == 0 && au[i+2] == 1 {
			if au[i+3]&0x1f == 5 {
				return true
			}
			i += 3
		}
	}
	return false
}

// RTPStartsKeyframe: RTP payload'ı bir anahtar karenin (SPS/IDR) BAŞLANGICI olabilir mi.
// Tek NAL (5 ya da 7), STAP-A (içinde 5 veya 7), FU-A başlangıç parçası (tür 5).
func RTPStartsKeyframe(p []byte) bool {
	if len(p) < 2 {
		return false
	}
	switch t := p[0] & 0x1f; {
	case t == 5 || t == 7:
		return true
	case t == 24: // STAP-A
		for i := 1; i+2 < len(p); {
			sz := int(p[i])<<8 | int(p[i+1])
			i += 2
			if i >= len(p) {
				break
			}
			if nt := p[i] & 0x1f; nt == 5 || nt == 7 {
				return true
			}
			i += sz
		}
	case t == 28: // FU-A: başlangıç biti + gerçek tür
		return p[1]&0x80 != 0 && p[1]&0x1f == 5
	}
	return false
}
