package ptpip

import (
	"testing"
)

func TestGUIDAirnefWireOrder(t *testing.T) {
	g := GUIDFromPairs(0x7766554433221100, 0x0000000000009988)
	want := []byte{0x00, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99, 0, 0, 0, 0, 0, 0}
	for i, b := range want {
		if g[i] != b {
			t.Fatalf("byte %d = 0x%02x, want 0x%02x", i, g[i], b)
		}
	}
	parsed, err := ParseGUID("0x7766554433221100-0x0000000000009988")
	if err != nil || parsed != g {
		t.Fatalf("ParseGUID airnef pair = %v, %v", parsed, err)
	}
	u, err := ParseGUID("00112233-4455-6677-8899-000000000000")
	if err != nil || u != g {
		t.Fatalf("ParseGUID uuid = %v, %v", u, err)
	}
	var fromTOML GUID
	if err := fromTOML.UnmarshalText([]byte(g.String())); err != nil || fromTOML != g {
		t.Fatalf("UnmarshalText failed: %v", err)
	}
}

func TestParseGUIDBadInputs(t *testing.T) {
	for _, s := range []string{"", "zz", "1234", "00112233-4455-6677-8899-00000000000g"} {
		if _, err := ParseGUID(s); err == nil {
			t.Fatalf("expected error for %q", s)
		}
	}
}

func FuzzParseGUID(f *testing.F) {
	f.Add("00112233-4455-6677-8899-000000000000")
	f.Fuzz(func(t *testing.T, s string) {
		g, err := ParseGUID(s)
		if err != nil {
			return
		}
		g2, err := ParseGUID(g.String())
		if err != nil || g2 != g {
			t.Fatalf("round trip mismatch for %x", g)
		}
	})
}
