package main

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFetchVerifiedHeaderAndMismatchDoesNotOverwrite(t *testing.T) {
	data := []byte("#define PTP_OC_GetDeviceInfo 0x1001\n")
	sum := sha256.Sum256(data)
	hash := hex.EncodeToString(sum[:])
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(data)
	}))
	defer server.Close()

	dir := t.TempDir()
	out := filepath.Join(dir, "header.h")
	sources := writeJSON(t, dir, "sources.json", `{"sources":[{"name":"wireshark","url":"`+server.URL+`","sha256":"`+hash+`","license":"GPL-2.0-or-later","mode":"ephemeral-crosscheck"}]}`)
	if err := runFetch([]string{"--source", "wireshark", "--sources", sources, "--out", out}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(out)
	if err != nil || string(got) != string(data) {
		t.Fatalf("verified bytes = %q, %v", got, err)
	}

	badHash := strings.Repeat("0", 64)
	if err := runFetch([]string{"--url", server.URL, "--sha256", badHash, "--out", out}); err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Fatalf("expected hash mismatch: %v", err)
	}
	got, err = os.ReadFile(out)
	if err != nil || string(got) != string(data) {
		t.Fatalf("mismatch overwrote existing file: %q, %v", got, err)
	}
	missing := filepath.Join(dir, "missing.h")
	if err := runFetch([]string{"--url", server.URL, "--sha256", badHash, "--out", missing}); err == nil {
		t.Fatal("mismatch accepted")
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("mismatch created output: %v", err)
	}
	if err := runFetch([]string{"--source", "wireshark", "--sources", sources, "--url", server.URL, "--sha256", hash, "--out", out}); err != nil {
		t.Fatalf("offline source override: %v", err)
	}
}

func TestGenerateRejectsRegisteredWireshark(t *testing.T) {
	dir := t.TempDir()
	header := writeJSON(t, dir, "input.h", "#define PTP_OC_GetDeviceInfo 0x1001\n")
	mapping := writeJSON(t, dir, "mapping.json", `{"entries":[{"macro":"PTP_OC_GetDeviceInfo","go_name":"OpGetDeviceInfo","type":"uint16","source":"wireshark"}]}`)
	out := filepath.Join(dir, "out.go")
	if err := runGenerate([]string{"--header", header, "--mapping", mapping, "--sources", "sources.json", "--out", out}); err == nil {
		t.Fatal("Wireshark generation accepted")
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("output after refusal: %v", err)
	}
}
