package ptp

import (
	"testing"
)

func TestObjectInfoKeywordsOptionalRoundTrip(t *testing.T) {
	o := &ObjectInfo{
		StorageID: 0x10001, Format: 0x3801, Size: 12345, Filename: "IMG_1.JPG",
		CaptureDateRaw: "20261229T120000", ModificationDateRaw: "20261229T120000", Keywords: "travel,raw",
	}
	b := MarshalObjectInfo(o)
	parsed, err := ParseObjectInfo(b)
	if err != nil {
		t.Fatalf("ParseObjectInfo with Keywords: %v", err)
	}
	if parsed.Keywords != "travel,raw" || parsed.Filename != o.Filename {
		t.Fatalf("unexpected parsed Keywords: %+v", parsed)
	}

	// Without Keywords field (older 12-field datasets) still parses cleanly.
	o.Keywords = ""
	noKw := MarshalObjectInfo(o)
	// Trim trailing empty Keywords counted string (3 bytes: count=1 + UTF16 NUL).
	legacy := noKw[:len(noKw)-3]
	p2, err := ParseObjectInfo(legacy)
	if err != nil {
		t.Fatalf("legacy ObjectInfo without Keywords rejected: %v", err)
	}
	if p2.Keywords != "" || p2.Filename != o.Filename {
		t.Fatalf("unexpected legacy parse: %+v", p2)
	}
	// Trailing garbage after Keywords is still rejected.
	bad := append(append([]byte(nil), b...), 0x99)
	if _, err := ParseObjectInfo(bad); err == nil {
		t.Fatal("trailing garbage after Keywords must be rejected")
	}
}
