package gdbrsp

import "testing"

func TestRSPHelpers(t *testing.T) {
	if got := expandRLE([]byte("0* ")); got != "0000" {
		t.Fatalf("expandRLE = %q", got)
	}
	if v := decodeLE("78563412"); v != 0x12345678 {
		t.Fatalf("decodeLE = %x", v)
	}
	if s := encodeLE(0x12345678, 4); s != "78563412" {
		t.Fatalf("encodeLE = %s", s)
	}
}
