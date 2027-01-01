package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
)

func TestAOSPHeaderDefines(t *testing.T) {
	dir := t.TempDir()
	path := writeJSON(
		t,
		dir,
		"aosp.h",
		"// comment\n#define MTP_TYPE_UINT16 0x0004 // comment\n#define MTP_FORMAT_ASSOCIATION 0x3001\n#define MTP_EVENT_OBJECT_ADDED 16386\n#define MTP_RESPONSE_OK 0x2001\nnot a macro\n",
	)
	values, err := readAndResolveHeader(path)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]uint64{"MTP_TYPE_UINT16": 4, "MTP_FORMAT_ASSOCIATION": 0x3001, "MTP_EVENT_OBJECT_ADDED": 0x4002, "MTP_RESPONSE_OK": 0x2001} {
		if values[name] != want {
			t.Errorf("%s: got 0x%x, want 0x%x", name, values[name], want)
		}
	}
	if _, ok := values["not"]; ok {
		t.Fatal("non-macro parsed")
	}
}

func TestCuratedVerifyAOSPPairs(t *testing.T) {
	dir := t.TempDir()
	primary := writeJSON(t, dir, "pict.h", "#define PTP_TC_UINT16 0x0004\n#define PTP_OC_GetDeviceInfo 0x1001\n")
	secondary := writeJSON(t, dir, "wireshark.h", "enum { PTP_OC_GetDeviceInfo = 0x1001 };\n")
	aosp := writeJSON(t, dir, "aosp.h", "#define MTP_TYPE_UINT16 0x0004 // comment\n")
	pairs := writeJSON(
		t,
		dir,
		"compare.json",
		`{"pairs":[{"primary":"PTP_OC_GetDeviceInfo","secondary":"PTP_OC_GetDeviceInfo","expected":"0x1001"}],"aosp_pairs":[{"primary":"PTP_TC_UINT16","secondary":"MTP_TYPE_UINT16","expected":"0x0004"}]}`,
	)
	args := []string{"--pict-header", primary, "--wireshark-header", secondary, "--aosp-header", aosp, "--pairs", pairs}
	if err := runCuratedVerify(args); err != nil {
		t.Fatal(err)
	}
	withoutAOSP := []string{"--pict-header", primary, "--wireshark-header", secondary, "--pairs", pairs}
	if err := runCuratedVerify(withoutAOSP); err == nil || !strings.Contains(err.Error(), "--aosp-header") {
		t.Fatalf("missing AOSP header: %v", err)
	}
	withoutWireshark := []string{"--pict-header", primary, "--aosp-header", aosp, "--pairs", pairs}
	if err := runCuratedVerify(withoutWireshark); err == nil || !strings.Contains(err.Error(), "--wireshark-header") {
		t.Fatalf("missing Wireshark header: %v", err)
	}
	for _, test := range []struct {
		name, aosp, anchor string
	}{
		{"secondary mismatch", "0x0005", "0x0004"},
		{"expected mismatch", "0x0004", "0x0005"},
	} {
		t.Run(test.name, func(t *testing.T) {
			other := writeJSON(t, dir, "other.h", "#define MTP_TYPE_UINT16 "+test.aosp+"\n")
			cfg := writeJSON(t, dir, "other.json", `{"aosp_pairs":[{"primary":"PTP_TC_UINT16","secondary":"MTP_TYPE_UINT16","expected":"`+test.anchor+`"}]}`)
			if err := runCuratedVerify([]string{"--pict-header", primary, "--aosp-header", other, "--pairs", cfg}); err == nil {
				t.Fatal("mismatched AOSP pair accepted")
			}
		})
	}
	legacy := writeJSON(t, dir, "legacy.json", `{"pairs":[{"primary":"PTP_OC_GetDeviceInfo","secondary":"PTP_OC_GetDeviceInfo","expected":"0x1001"}]}`)
	if err := runCuratedVerify([]string{"--pict-header", primary, "--wireshark-header", secondary, "--pairs", legacy}); err != nil {
		t.Fatalf("legacy pairs: %v", err)
	}
}

func TestAOSPSourceRegistryAndGenerationGate(t *testing.T) {
	sources, err := loadSources("sources.json")
	if err != nil {
		t.Fatal(err)
	}
	if len(sources) != 3 {
		t.Fatalf("sources: got %d, want 3", len(sources))
	}
	var aosp sourceConfig
	for _, source := range sources {
		if source.Name == "aosp-mtp" {
			aosp = source
		}
	}
	if aosp.Mode != "ephemeral-crosscheck" || aosp.License != "Apache-2.0" || aosp.Encoding != "base64" || !regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(aosp.Commit) ||
		!regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(aosp.SHA256) ||
		!strings.Contains(aosp.URL, aosp.Commit) {
		t.Fatalf("unverified source metadata: %+v", aosp)
	}
	dir := t.TempDir()
	header := writeJSON(t, dir, "header.h", "#define MTP_TYPE_UINT16 0x0004\n")
	mapping := writeJSON(t, dir, "mapping.json", `{"entries":[{"macro":"MTP_TYPE_UINT16","go_name":"TypeUint16","type":"uint16","source":"aosp-mtp"}]}`)
	out := filepath.Join(dir, "out.go")
	if err := runGenerate([]string{"--header", header, "--mapping", mapping, "--sources", "sources.json", "--out", out}); err == nil {
		t.Fatal("AOSP generation accepted")
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("output exists after generation refusal: %v", err)
	}
}

func TestFetchAOSPBase64DecodedBeforeHashAndWrite(t *testing.T) {
	data := []byte("#define MTP_TYPE_UINT16 0x0004\n")
	sum := sha256.Sum256(data)
	hash := hex.EncodeToString(sum[:])
	encoded := base64.StdEncoding.EncodeToString(data)
	body := encoded[:12] + "\n" + encoded[12:] + "\n"
	var mu sync.Mutex
	response := body
	setResponse := func(value string) {
		mu.Lock()
		defer mu.Unlock()
		response = value
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		_, _ = w.Write([]byte(response))
	}))
	defer server.Close()
	dir := t.TempDir()
	sources := writeJSON(t, dir, "sources.json", `{"sources":[{"name":"aosp-mtp","url":"`+server.URL+`","sha256":"`+hash+`","encoding":"base64"}]}`)
	out := filepath.Join(dir, "aosp.h")
	args := []string{"--sources", sources, "--source", "aosp-mtp", "--out", out}
	if err := runFetch(args); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(out)
	if err != nil || string(got) != string(data) {
		t.Fatalf("decoded bytes: %q, %v", got, err)
	}
	setResponse("invalid base64!")
	if err := runFetch(args); err == nil || !strings.Contains(err.Error(), "decode base64") {
		t.Fatalf("invalid base64 accepted: %v", err)
	}
	got, err = os.ReadFile(out)
	if err != nil || string(got) != string(data) {
		t.Fatalf("decode error overwrote output: %q, %v", got, err)
	}
	setResponse(base64.StdEncoding.EncodeToString([]byte("wrong header")))
	if err := runFetch(args); err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Fatalf("decoded hash mismatch accepted: %v", err)
	}
	missing := filepath.Join(dir, "missing.h")
	if err := runFetch([]string{"--sources", sources, "--source", "aosp-mtp", "--out", missing}); err == nil {
		t.Fatal("mismatched hash accepted")
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("mismatched hash wrote output: %v", err)
	}
	setResponse(body)
	if err := runFetch([]string{"--url", server.URL, "--sha256", hash, "--encoding", "base64", "--out", out}); err != nil {
		t.Fatalf("explicit encoding: %v", err)
	}
	unknown := writeJSON(t, dir, "unknown.json", `{"sources":[{"name":"bad","encoding":"hex"}]}`)
	if _, err := loadSources(unknown); err == nil || !strings.Contains(err.Error(), "unsupported encoding") {
		t.Fatalf("unknown encoding accepted: %v", err)
	}
}
