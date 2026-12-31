package main

import (
	"os"
	"path/filepath"
	"testing"
)

func writeJSON(t *testing.T, dir, name, value string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(value), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestGenerateRejectsNonApacheSourceBeforeOutput(t *testing.T) {
	dir := t.TempDir()
	header := writeJSON(t, dir, "input.h", "#define PTP_OC_GetDeviceInfo 0x1001\n")
	mapping := writeJSON(t, dir, "mapping.json", `{"entries":[{"macro":"PTP_OC_GetDeviceInfo","go_name":"OpGetDeviceInfo","type":"uint16","source":"bad"}]}`)
	sources := writeJSON(t, dir, "sources.json", `{"sources":[{"name":"bad","license":"GPL-2.0-or-later","mode":"generate"}]}`)
	out := filepath.Join(dir, "out.go")
	if err := runGenerate([]string{"--header", header, "--mapping", mapping, "--sources", sources, "--out", out}); err == nil {
		t.Fatal("GPL source was accepted")
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("output exists after rejected generation: %v", err)
	}
}

func TestGenerateRejectsHashMismatch(t *testing.T) {
	dir := t.TempDir()
	header := writeJSON(t, dir, "input.h", "#define PTP_OC_GetDeviceInfo 0x1001\n")
	mapping := writeJSON(t, dir, "mapping.json", `{"entries":[{"macro":"PTP_OC_GetDeviceInfo","go_name":"OpGetDeviceInfo","type":"uint16","source":"libpict"}]}`)
	sources := writeJSON(t, dir, "sources.json", `{"sources":[{"name":"libpict","license":"Apache-2.0","mode":"generate","sha256":"0000"}]}`)
	if err := runGenerate([]string{"--header", header, "--mapping", mapping, "--sources", sources, "--out", filepath.Join(dir, "out.go")}); err == nil {
		t.Fatal("hash mismatch was accepted")
	}
}
