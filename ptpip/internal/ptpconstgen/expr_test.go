package main

import "testing"

func TestExpressionPrecedence(t *testing.T) {
	cases := map[string]uint64{
		"1 | 2 & 4":   1,
		"1 + 2 << 3":  24,
		"1 << 3 | 1":  9,
		"(1 | 2) & 3": 3,
		"~0 & 0xFF":   255,
		"0x1002U":     0x1002,
		"010":         8,
	}
	for expr, want := range cases {
		got, err := evalExpression(expr, func(name string) (uint64, error) { return 0, nil })
		if err != nil || got != want {
			t.Errorf("%s: got %d, %v; want %d", expr, got, err, want)
		}
	}
	if _, err := evalExpression("1 << 99", func(string) (uint64, error) { return 0, nil }); err == nil {
		t.Fatal("large shift was accepted")
	}
}

func TestResolveForwardAndCycle(t *testing.T) {
	values, err := resolveDefines(map[string]string{"A": "B", "B": "1 | 2"})
	if err != nil || values["A"] != 3 {
		t.Fatalf("forward reference: values=%v err=%v", values, err)
	}
	if _, err := resolveDefines(map[string]string{"A": "B", "B": "A"}); err == nil {
		t.Fatal("circular reference was accepted")
	}
}
