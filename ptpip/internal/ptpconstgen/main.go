package main

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"go/ast"
	"go/format"
	goparser "go/parser"
	"go/token"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

type sourceConfig struct {
	Name     string `json:"name"`
	URL      string `json:"url"`
	Commit   string `json:"commit"`
	SHA256   string `json:"sha256"`
	License  string `json:"license"`
	Mode     string `json:"mode"`
	Encoding string `json:"encoding,omitempty"`
	SPDXFile string `json:"spdx_file"`
}

type mappingEntry struct {
	Macro          string `json:"macro"`
	GoName         string `json:"go_name"`
	Group          string `json:"group"`
	Type           string `json:"type"`
	Source         string `json:"source"`
	OverrideValue  string `json:"override_value"`
	OverrideReason string `json:"override_reason"`
	SkipGoCheck    bool   `json:"skip_go_check"`
}

type mappingFile struct {
	Entries []mappingEntry `json:"entries"`
}

type pair struct {
	Primary           string `json:"primary"`
	Secondary         string `json:"secondary"`
	Expected          string `json:"expected"`
	OptionalSecondary bool   `json:"optional_secondary"`
}

type compareFile struct {
	Pairs     []pair `json:"pairs"`
	AOSPPairs []pair `json:"aosp_pairs,omitempty"`
}

func main() {
	if len(os.Args) < 2 {
		fatalf("usage: ptpconstgen generate|verify-go|curated-verify|fetch|verify-online (fetch: --source NAME --sources FILE or --url URL --sha256 HEX, optional --out FILE)")
	}
	var err error
	switch os.Args[1] {
	case "generate":
		err = runGenerate(os.Args[2:])
	case "verify-go":
		err = runVerifyGo(os.Args[2:])
	case "curated-verify":
		err = runCuratedVerify(os.Args[2:])
	case "fetch", "verify-online":
		err = runFetch(os.Args[2:])
	default:
		err = fmt.Errorf("unknown subcommand %q", os.Args[1])
	}
	if err != nil {
		fatalf("%v", err)
	}
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}

func loadMapping(path string) ([]mappingEntry, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read mapping: %w", err)
	}
	var wrapped mappingFile
	if err := json.Unmarshal(b, &wrapped); err == nil && wrapped.Entries != nil {
		return wrapped.Entries, nil
	}
	var entries []mappingEntry
	if err := json.Unmarshal(b, &entries); err != nil {
		return nil, fmt.Errorf("parse mapping: %w", err)
	}
	return entries, nil
}

func loadSources(path string) ([]sourceConfig, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read sources: %w", err)
	}
	var entries []sourceConfig
	if err := json.Unmarshal(b, &entries); err == nil {
		return validateSources(entries)
	}
	var wrapped struct {
		Sources []sourceConfig `json:"sources"`
	}
	if err := json.Unmarshal(b, &wrapped); err != nil {
		return nil, fmt.Errorf("parse sources: %w", err)
	}
	return validateSources(wrapped.Sources)
}

func validateSources(entries []sourceConfig) ([]sourceConfig, error) {
	for _, entry := range entries {
		if entry.Encoding != "" && entry.Encoding != "base64" {
			return nil, fmt.Errorf("source %q has unsupported encoding %q", entry.Name, entry.Encoding)
		}
	}
	return entries, nil
}

func runGenerate(args []string) error {
	fs := flag.NewFlagSet("generate", flag.ContinueOnError)
	header, mapping, sources, out, pkg := "", "", "sources.json", "", "ptp"
	allowUnpinned := false
	fs.StringVar(&header, "header", "", "Apache C header")
	fs.StringVar(&mapping, "mapping", "mapping.json", "mapping JSON")
	fs.StringVar(&sources, "sources", "sources.json", "source registry JSON")
	fs.StringVar(&out, "out", "", "output Go file or directory")
	fs.StringVar(&pkg, "pkg", "ptp", "Go package name")
	fs.BoolVar(&allowUnpinned, "allow-unpinned", false, "allow a source without a pinned hash")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if header == "" || out == "" {
		return fmt.Errorf("--header and --out are required")
	}
	entries, err := loadMapping(mapping)
	if err != nil {
		return err
	}
	sourcesList, err := loadSources(sources)
	if err != nil {
		return err
	}
	sourceByName := make(map[string]sourceConfig, len(sourcesList))
	for _, source := range sourcesList {
		sourceByName[source.Name] = source
	}
	selected := "libpict"
	for _, entry := range entries {
		if entry.Source != "" {
			selected = entry.Source
		}
	}
	source, ok := sourceByName[selected]
	if !ok {
		return fmt.Errorf("mapping source %q is not registered", selected)
	}
	if source.License != "Apache-2.0" || source.Mode != "generate" {
		return fmt.Errorf("refusing to generate code from non-Apache source %q", selected)
	}
	for _, entry := range entries {
		if entry.OverrideValue != "" && strings.TrimSpace(entry.OverrideReason) == "" {
			return fmt.Errorf("mapping %q has override_value without override_reason", entry.Macro)
		}
		if entry.Source != "" {
			other, exists := sourceByName[entry.Source]
			if !exists || other.License != "Apache-2.0" || other.Mode != "generate" {
				return fmt.Errorf("refusing to generate code from non-Apache source %q", entry.Source)
			}
		}
	}
	contents, err := os.ReadFile(header)
	if err != nil {
		return fmt.Errorf("read header: %w", err)
	}
	gotHash := sha256.Sum256(contents)
	got := hex.EncodeToString(gotHash[:])
	if source.SHA256 == "" && !allowUnpinned {
		return fmt.Errorf("source %q has no pinned sha256", selected)
	}
	if source.SHA256 != "" && !strings.EqualFold(source.SHA256, got) && !allowUnpinned {
		return fmt.Errorf("header sha256 mismatch: got %s, want %s", got, source.SHA256)
	}
	defs, err := parseDefines(string(contents))
	if err != nil {
		return err
	}
	values, err := resolveDefines(defs)
	if err != nil {
		return err
	}
	type item struct {
		Entry mappingEntry
		Value uint64
	}
	items := make([]item, 0, len(entries))
	for _, entry := range entries {
		v, exists := values[entry.Macro]
		if entry.OverrideValue != "" {
			v, err = parseInteger(entry.OverrideValue)
			exists = err == nil
		}
		if !exists || err != nil {
			if err == nil {
				err = fmt.Errorf("macro %q not found or not an integer", entry.Macro)
			}
			return err
		}
		if err := checkWidth(entry, v); err != nil {
			return err
		}
		items = append(items, item{Entry: entry, Value: v})
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].Entry.Group != items[j].Entry.Group {
			return items[i].Entry.Group < items[j].Entry.Group
		}
		return items[i].Entry.GoName < items[j].Entry.GoName
	})
	var b strings.Builder
	b.WriteString("// Code generated by ptpconstgen. DO NOT EDIT.\n\npackage ")
	b.WriteString(pkg)
	b.WriteString("\n\nconst (\n")
	for _, item := range items {
		if item.Entry.OverrideValue != "" {
			b.WriteString("\t// ")
			b.WriteString(item.Entry.GoName)
			b.WriteString(" is overridden: ")
			b.WriteString(strings.TrimSpace(item.Entry.OverrideReason))
			b.WriteString(".\n")
		}
		fmt.Fprintf(&b, "\t%s %s = 0x%X\n", item.Entry.GoName, item.Entry.Type, item.Value)
	}
	b.WriteString(")\n")
	data := []byte(b.String())
	if output, err := formatGo(data); err == nil {
		data = output
	}
	if info, err := os.Stat(out); err == nil && info.IsDir() {
		out = filepath.Join(out, "ptpconst_generated.go")
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return err
	}
	return os.WriteFile(out, data, 0o644)
}

func formatGo(data []byte) ([]byte, error) {
	return format.Source(data)
}

func checkWidth(entry mappingEntry, value uint64) error {
	switch entry.Type {
	case "uint16":
		if value > 0xffff {
			return fmt.Errorf("macro %q value 0x%x does not fit uint16", entry.Macro, value)
		}
	case "uint32":
		if value > 0xffffffff {
			return fmt.Errorf("macro %q value 0x%x does not fit uint32", entry.Macro, value)
		}
	}
	return nil
}

func runVerifyGo(args []string) error {
	fs := flag.NewFlagSet("verify-go", flag.ContinueOnError)
	goDir, header, mapping := "", "", "mapping.json"
	fs.StringVar(&goDir, "go-dir", "", "Go package directory")
	fs.StringVar(&header, "header", "", "C header")
	fs.StringVar(&mapping, "map", "mapping.json", "mapping JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if goDir == "" || header == "" {
		return fmt.Errorf("--go-dir and --header are required")
	}
	entries, err := loadMapping(mapping)
	if err != nil {
		return err
	}
	defs, err := readAndResolveHeader(header)
	if err != nil {
		return err
	}
	goValues, err := readGoConstants(goDir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.SkipGoCheck {
			continue
		}
		want, ok := defs[entry.Macro]
		if !ok {
			return fmt.Errorf("missing macro %q", entry.Macro)
		}
		got, ok := goValues[entry.GoName]
		if !ok {
			return fmt.Errorf("missing Go constant %q", entry.GoName)
		}
		if got != want {
			return fmt.Errorf("%s: go=0x%x macro=0x%x", entry.GoName, got, want)
		}
	}
	return nil
}

func readAndResolveHeader(path string) (map[string]uint64, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	defs, err := parseDefines(string(b))
	if err != nil {
		return nil, err
	}
	values, err := resolveDefines(defs)
	if err != nil {
		return nil, err
	}
	enums, err := parseEnumValues(string(b))
	if err != nil {
		return nil, err
	}
	for name, value := range enums {
		if prior, exists := values[name]; exists && prior != value {
			return nil, fmt.Errorf("conflicting constant %s: 0x%x vs 0x%x", name, prior, value)
		}
		values[name] = value
	}
	return values, nil
}

func readGoConstants(dir string) (map[string]uint64, error) {
	out := map[string]uint64{}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	fset := token.NewFileSet()
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		file, err := goparser.ParseFile(fset, filepath.Join(dir, entry.Name()), nil, 0)
		if err != nil {
			return nil, err
		}
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok.String() != "const" {
				continue
			}
			for _, spec := range gen.Specs {
				vs := spec.(*ast.ValueSpec)
				for i, name := range vs.Names {
					if i >= len(vs.Values) {
						continue
					}
					lit, ok := vs.Values[i].(*ast.BasicLit)
					if !ok || lit.Kind.String() != "INT" {
						continue
					}
					v, err := strconv.ParseUint(lit.Value, 0, 64)
					if err != nil {
						return nil, err
					}
					out[name.Name] = v
				}
			}
		}
	}
	return out, nil
}

func runCuratedVerify(args []string) error {
	fs := flag.NewFlagSet("curated-verify", flag.ContinueOnError)
	primary, secondary, aosp, pairsPath := "", "", "", ""
	fs.StringVar(&primary, "pict-header", "", "primary C header")
	fs.StringVar(&secondary, "wireshark-header", "", "Wireshark C header")
	fs.StringVar(&aosp, "aosp-header", "", "AOSP C header")
	fs.StringVar(&pairsPath, "pairs", "", "comparison JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if primary == "" || pairsPath == "" {
		return fmt.Errorf("--pict-header and --pairs are required")
	}
	var cfg compareFile
	b, err := os.ReadFile(pairsPath)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		return err
	}
	left, err := readAndResolveHeader(primary)
	if err != nil {
		return err
	}
	if len(cfg.Pairs) > 0 {
		if secondary == "" {
			return fmt.Errorf("--wireshark-header is required for pairs")
		}
		right, err := readAndResolveHeader(secondary)
		if err != nil {
			return err
		}
		if err := verifyPairs(left, right, cfg.Pairs); err != nil {
			return err
		}
	}
	if len(cfg.AOSPPairs) > 0 {
		if aosp == "" {
			return fmt.Errorf("--aosp-header is required for aosp_pairs")
		}
		right, err := readAndResolveHeader(aosp)
		if err != nil {
			return err
		}
		if err := verifyPairs(left, right, cfg.AOSPPairs); err != nil {
			return err
		}
	}
	fmt.Printf("curated verify: %d wireshark pairs, %d aosp pairs OK\n", len(cfg.Pairs), len(cfg.AOSPPairs))
	return nil
}

func verifyPairs(left, right map[string]uint64, pairs []pair) error {
	for _, p := range pairs {
		lv, ok := left[p.Primary]
		if !ok {
			return fmt.Errorf("missing primary macro %q", p.Primary)
		}
		rv, ok := right[p.Secondary]
		if !ok {
			if p.OptionalSecondary {
				continue
			}
			return fmt.Errorf("missing secondary macro %q", p.Secondary)
		}
		if lv != rv {
			return fmt.Errorf("%s/%s mismatch: 0x%x versus 0x%x", p.Primary, p.Secondary, lv, rv)
		}
		if p.Expected != "" {
			want, err := parseInteger(p.Expected)
			if err != nil || lv != want {
				return fmt.Errorf("%s expected %s, got 0x%x", p.Primary, p.Expected, lv)
			}
		}
	}
	return nil
}

func runFetch(args []string) error {
	fs := flag.NewFlagSet("fetch", flag.ContinueOnError)
	var url, source, sources, expected, out, encoding string
	fs.StringVar(&url, "url", "", "URL to fetch (overrides registered source URL)")
	fs.StringVar(&encoding, "encoding", "", "body encoding (empty for raw, or base64)")
	fs.StringVar(&source, "source", "", "registered source name")
	fs.StringVar(&sources, "sources", "sources.json", "source registry JSON")
	fs.StringVar(&expected, "sha256", "", "expected SHA256 hex (overrides registered source hash)")
	fs.StringVar(&out, "out", "", "write verified bytes to this file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if source != "" {
		entries, err := loadSources(sources)
		if err != nil {
			return err
		}
		found := false
		for _, entry := range entries {
			if entry.Name == source {
				found = true
				if url == "" {
					url = entry.URL
				}
				if expected == "" {
					expected = entry.SHA256
				}
				if encoding == "" {
					encoding = entry.Encoding
				}
				break
			}
		}
		if !found {
			return fmt.Errorf("unknown source %q", source)
		}
	}
	if url == "" || expected == "" {
		return fmt.Errorf("--source with a registered hash or --url and --sha256 are required")
	}
	want, err := hex.DecodeString(expected)
	if err != nil || len(want) != sha256.Size {
		return fmt.Errorf("invalid sha256 %q: expected 64 hex digits", expected)
	}
	data, err := fetchURL(url)
	if err != nil {
		return err
	}
	data, err = decodeSourceBody(encoding, data)
	if err != nil {
		return err
	}
	hash := sha256.Sum256(data)
	if subtle.ConstantTimeCompare(hash[:], want) != 1 {
		return fmt.Errorf("sha256 mismatch: expected %x, got %x", want, hash)
	}
	if out != "" {
		if err := os.WriteFile(out, data, 0o644); err != nil {
			return fmt.Errorf("write verified header: %w", err)
		}
	}
	fmt.Println(hex.EncodeToString(hash[:]))
	return nil
}

func decodeSourceBody(encoding string, body []byte) ([]byte, error) {
	switch encoding {
	case "":
		return body, nil
	case "base64":
		decoded, err := base64.StdEncoding.DecodeString(string(body))
		if err != nil {
			return nil, fmt.Errorf("decode base64 header: %w", err)
		}
		return decoded, nil
	default:
		return nil, fmt.Errorf("unsupported encoding %q", encoding)
	}
}

func fetchURL(url string) ([]byte, error) {
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		return nil, fmt.Errorf("fetch header: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP status %s", resp.Status)
	}
	const maxHeader = 64 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxHeader+1))
	if err != nil {
		return nil, fmt.Errorf("read header: %w", err)
	}
	if len(data) > maxHeader {
		return nil, fmt.Errorf("header exceeds 64 MiB limit")
	}
	return data, nil
}
