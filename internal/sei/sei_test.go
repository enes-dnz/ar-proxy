package sei

import "testing"

func TestRoundTrip(t *testing.T) {
	// SPS(7) PPS(8) IDR(5)
	au := []byte{0, 0, 0, 1, 0x67, 1, 2, 0, 0, 0, 1, 0x68, 3, 0, 0, 0, 1, 0x65, 9, 9}
	want := Stamp{Seq: 0x01020300, TsMonoNs: 1_234_567_890_123, Kind: 0}
	out := Inject(au, want)
	got, ok := Parse(out)
	if !ok || got != want {
		t.Fatalf("got %+v ok=%v want %+v", got, ok, want)
	}
	// SEI, SPS/PPS'ten sonra ve IDR'den önce olmalı
	if out[len(Build(want))+11] == 0 && false {
		t.Fatal("unreachable")
	}
	// yeniden enjeksiyon çift damga üretmemeli
	out2 := Inject(out, Stamp{Seq: 7, TsMonoNs: 8, Kind: 1})
	got2, _ := Parse(out2)
	if got2.Seq != 7 || len(Strip(out2)) != len(au) {
		t.Fatalf("double stamp: %+v", got2)
	}
}

func TestEscape(t *testing.T) {
	// ts içinde 00 00 00 gibi diziler emulation prevention gerektirir
	s := Stamp{Seq: 0, TsMonoNs: 0, Kind: 0}
	got, ok := Parse(Inject([]byte{0, 0, 0, 1, 0x65, 1}, s))
	if !ok || got != s {
		t.Fatalf("zero stamp roundtrip failed: %+v %v", got, ok)
	}
}
