package board

import "testing"

func TestSlotConvertRoundTrip(t *testing.T) {
	raw := [][]byte{[]byte("abc"), {0x00, 0xff, 0x7f}}
	ss := StringSlots(raw)
	if ss[0] != "abc" || len(ss[1]) != 3 || ss[1][1] != '\xff' {
		t.Fatalf("StringSlots: %+q", ss)
	}
	back := BytesSlots(ss)
	if string(back[0]) != "abc" || string(back[1]) != string(raw[1]) {
		t.Fatalf("BytesSlots: %x", back[1])
	}
}
