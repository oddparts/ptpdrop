package main

import (
	"strings"
	"testing"
)

func TestParseDefinesCommentsAndContinuations(t *testing.T) {
	defs, err := parseDefines(`/* hidden
#define NOPE 9 */
#define A 1 /* trailing */
#define B (A | \
 0x10) // visible
#define CALL(x) ((x)+1)
#define TEXT "// not a comment"`)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(strings.Fields(defs["B"]), " ") != "(A | 0x10)" {
		t.Fatalf("B = %q", defs["B"])
	}
	if _, ok := defs["CALL"]; ok {
		t.Fatal("function-like macro was parsed")
	}
	values, err := resolveDefines(defs)
	if err != nil {
		t.Fatal(err)
	}
	if values["B"] != 0x11 {
		t.Fatalf("B = %#x", values["B"])
	}
}
