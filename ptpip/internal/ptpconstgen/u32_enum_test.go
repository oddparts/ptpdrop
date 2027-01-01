package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseEnumValuesWithDefinesAndComments(t *testing.T) {
	header := `#define STANDARD 0x1001
/* enum Hidden { WRONG = 9 }; */
enum Foo {
  FOO = 0x10UL, /* ignored, still increment */ BAR,
  BAZ = 32ULL, QUX,
  LITERAL = 08,
  INVALID = (1 << 4), SKIPPED,
  RECOVER = 0X3fLL, NEXT,
};
typedef enum { ZERO, ONE, LARGE = 18446744073709551615ULL, NO_WRAP, RESET = 9U, TEN } Type;
const char *text = "enum Fake { STRING = 7 };";
`
	path := filepath.Join(t.TempDir(), "sample.h")
	if err := os.WriteFile(path, []byte(header), 0o644); err != nil {
		t.Fatal(err)
	}
	values, err := readAndResolveHeader(path)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]uint64{
		"STANDARD": 0x1001, "FOO": 0x10, "BAR": 0x11, "BAZ": 0x20, "QUX": 0x21,
		"LITERAL": 8, "RECOVER": 63, "NEXT": 64, "ZERO": 0, "ONE": 1,
		"LARGE": ^uint64(0), "RESET": 9, "TEN": 10,
	} {
		if got, ok := values[name]; !ok || got != want {
			t.Errorf("%s = %d (present %t), want %d", name, got, ok, want)
		}
	}
	for _, name := range []string{"WRONG", "INVALID", "SKIPPED", "NO_WRAP", "STRING"} {
		if _, ok := values[name]; ok {
			t.Errorf("unexpected value for %s", name)
		}
	}
}

func TestParseDefinesDuplicateValues(t *testing.T) {
	if _, err := parseDefines("#define FOO 0x10\n#define FOO 16\n"); err != nil {
		t.Fatalf("equivalent duplicate: %v", err)
	}
	if _, err := parseDefines("#define FOO 0x10\n#define FOO 0x11\n"); err == nil {
		t.Fatal("conflicting duplicate accepted")
	}
}

func TestParseEnumValuesRejectsConflictingConstants(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sample.h")
	if err := os.WriteFile(path, []byte("#define FOO 1\nenum { FOO = 2 };\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readAndResolveHeader(path); err == nil || !strings.Contains(err.Error(), "conflicting") {
		t.Fatalf("expected conflicting value: %v", err)
	}
}
