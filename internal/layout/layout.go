// Package layout renders and validates destination paths from presets and templates.
package layout

import (
	"bytes"
	"fmt"
	"path"
	"path/filepath"
	"strings"
	"text/template"
	"time"
	"unicode"

	"oddparts.dev/ptpdrop/ptpip/ptp"
)

// Presets maps layout preset names to their relative dir template strings.
var Presets = map[string]string{
	"flat":        "",
	"year":        "{{ .Year }}",
	"month":       "{{ .Year }}/{{ .Month }}",
	"date":        "{{ .Year }}/{{ .Date }}",
	"folder":      "{{ .Folder }}",
	"camera_year": "{{ .Camera }}/{{ .Year }}",
}

const DefaultFilenameTemplate = "{{ .Filename }}"

// PresetNames returns supported layout preset names in display order (excluding custom).
func PresetNames() []string {
	return []string{"flat", "year", "month", "date", "folder", "camera_year"}
}

// IsPreset reports whether name is a known layout preset.
func IsPreset(name string) bool {
	_, ok := Presets[name]
	return ok
}

// Fields are the precomputed values exposed to layout templates.
type Fields struct {
	Filename    string
	Basename    string
	Ext         string
	ExtLower    string
	Year        string
	Month       string
	Day         string
	Date        string
	DateCompact string
	TimeCompact string
	Timestamp   string
	Folder      string
	Camera      string
	Model       string
	Serial      string
}

// FieldsFor builds template fields from an ObjectInfo and capture time in loc.
func FieldsFor(obj *ptp.ObjectInfo, capture time.Time, loc *time.Location, camName, folder string) Fields {
	if loc == nil {
		loc = time.Local
	}
	capture = capture.In(loc)
	ext := path.Ext(obj.Filename)
	base := strings.TrimSuffix(obj.Filename, ext)
	if folder == "" {
		folder = "root"
	}
	return Fields{
		Filename:    obj.Filename,
		Basename:    base,
		Ext:         ext,
		ExtLower:    strings.ToLower(ext),
		Year:        capture.Format("2006"),
		Month:       capture.Format("01"),
		Day:         capture.Format("02"),
		Date:        capture.Format("2006-01-02"),
		DateCompact: capture.Format("20060102"),
		TimeCompact: capture.Format("150405"),
		Timestamp:   capture.Format("20060102T150405"),
		Folder:      folder,
		Camera:      camName,
		Model:       "",
		Serial:      "",
	}
}

// SetModel fills model and serial values that ObjectInfo does not carry directly.
func (f *Fields) SetModel(model, serial string) {
	f.Model = model
	f.Serial = serial
}

// Templates holds compiled directory and filename templates.
type Templates struct {
	Layout   string
	DirRaw   string
	NameRaw  string
	dirTmpl  *template.Template
	nameTmpl *template.Template
}

// Compile builds a template set from layout preset or custom templates and validates on samples.
func Compile(preset, dirTmplRaw, nameTmplRaw string) (*Templates, error) {
	if preset == "" {
		preset = "flat"
	}
	if preset != "custom" && !IsPreset(preset) {
		return nil, fmt.Errorf("unknown layout preset %q (valid: %s, custom)", preset, strings.Join(PresetNames(), ", "))
	}
	dirStr := dirTmplRaw
	if dirStr == "" {
		dirStr = Presets[preset]
	}
	nameStr := nameTmplRaw
	if nameStr == "" {
		nameStr = DefaultFilenameTemplate
	}

	fm := template.FuncMap{
		"upper": strings.ToUpper,
		"lower": strings.ToLower,
	}
	dirT, err := template.New("dir_template").Funcs(fm).Option("missingkey=error").Parse(dirStr)
	if err != nil {
		return nil, fmt.Errorf("invalid dir_template: %w", err)
	}
	nameT, err := template.New("filename_template").Funcs(fm).Option("missingkey=error").Parse(nameStr)
	if err != nil {
		return nil, fmt.Errorf("invalid filename_template: %w", err)
	}
	t := &Templates{
		Layout:   preset,
		DirRaw:   dirStr,
		NameRaw:  nameStr,
		dirTmpl:  dirT,
		nameTmpl: nameT,
	}
	for _, s := range Samples() {
		if _, err := t.RenderPath(s); err != nil {
			return nil, fmt.Errorf("template failed sample validation on %s: %w", s.Filename, err)
		}
	}
	return t, nil
}

// RenderPath renders and validates a complete relative slash-separated path under dir.
func (t *Templates) RenderPath(f Fields) (string, error) {
	var dirBuf, nameBuf bytes.Buffer
	if err := t.dirTmpl.Execute(&dirBuf, f); err != nil {
		return "", fmt.Errorf("render dir_template: %w", err)
	}
	if err := t.nameTmpl.Execute(&nameBuf, f); err != nil {
		return "", fmt.Errorf("render filename_template: %w", err)
	}
	dirPart := strings.TrimSpace(dirBuf.String())
	namePart := nameBuf.String()
	if strings.ContainsAny(namePart, "/\\") {
		return "", fmt.Errorf("filename_template must not contain path separators, got %q", namePart)
	}

	if dirPart != "" && dirPart != "." {
		cleanDir := filepath.ToSlash(filepath.Clean(filepath.FromSlash(dirPart)))
		if !filepath.IsLocal(filepath.FromSlash(cleanDir)) || cleanDir == ".." || strings.HasPrefix(cleanDir, "../") || strings.HasPrefix(cleanDir, "/") {
			return "", fmt.Errorf("dir_template produced non-local directory %q", dirPart)
		}
		dirPart = strings.Trim(cleanDir, "/")
	} else {
		dirPart = ""
	}

	rel := namePart
	if dirPart != "" {
		rel = dirPart + "/" + namePart
	}
	if err := ValidateRelativePath(rel); err != nil {
		return "", err
	}
	return rel, nil
}

// ValidateRelativePath checks a slash-relative output path against containment and Windows/SMB rules.
func ValidateRelativePath(rel string) error {
	if rel == "" || strings.ContainsAny(rel, "\x00\r\n") {
		return fmt.Errorf("rendered path is empty or contains control characters")
	}
	p := filepath.FromSlash(rel)
	if !filepath.IsLocal(p) || strings.HasPrefix(rel, "/") {
		return fmt.Errorf("rendered path %q is not a safe local relative path", rel)
	}
	if filepath.Ext(p) == "" {
		return fmt.Errorf("rendered filename %q has no extension (keep file extensions for imports)", filepath.Base(p))
	}
	parts := strings.Split(rel, "/")
	for _, seg := range parts {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("rendered path %q contains empty or dot segment", rel)
		}
		if err := validateSegment(seg); err != nil {
			return err
		}
	}
	return nil
}

func validateSegment(seg string) error {
	for _, r := range seg {
		if r < 32 || strings.ContainsRune(`<>:"|?*`, r) || r == '/' || r == '\\' || unicode.IsControl(r) {
			return fmt.Errorf("path segment %q contains character %q not allowed on Windows/SMB", seg, r)
		}
	}
	if strings.HasSuffix(seg, " ") || strings.HasSuffix(seg, ".") {
		return fmt.Errorf("path segment %q ends with space or dot (rejected by Windows/SMB)", seg)
	}
	base := strings.TrimSuffix(seg, path.Ext(seg))
	switch strings.ToUpper(base) {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		return fmt.Errorf("path segment %q uses a Windows reserved device name", seg)
	}
	return nil
}

// Samples returns deterministic built-in example objects for offline previews.
func Samples() []Fields {
	type sampleRow struct {
		name   string
		date   string
		folder string
		cam    string
		model  string
	}
	loc := time.Local
	rows := []sampleRow{
		{"IMG_0001.JPG", "2026-12-29T14:30:22", "100CANON", "6d2", "Canon EOS 6D Mark II"},
		{"IMG_1042.CR2", "2026-12-29T14:31:05", "100CANON", "6d2", "Canon EOS 6D Mark II"},
		{"MVI_0044.MP4", "2026-12-29T15:02:10", "100CANON", "6d2", "Canon EOS 6D Mark II"},
		{"IMG_2310.CR2", "2026-08-14T09:15:44", "101CANON", "6d2", "Canon EOS 6D Mark II"},
		{"IMG_0819.JPG", "2024-07-04T18:45:00", "100CANON", "6d2", "Canon EOS 6D Mark II"},
		{"IMG_5490.JPG", "2026-12-29T16:10:03", "100CANON", "g9x", "Canon PowerShot G9 X"},
		{"MVI_0021.MP4", "2025-03-11T11:20:30", "100CANON", "g9x", "Canon PowerShot G9 X"},
	}
	out := make([]Fields, 0, len(rows))
	for _, r := range rows {
		mt, err := time.ParseInLocation("2006-01-02T15:04:05", r.date, loc)
		if err != nil {
			continue
		}
		obj := &ptp.ObjectInfo{Filename: r.name}
		f := FieldsFor(obj, mt, loc, r.cam, r.folder)
		f.SetModel(r.model, "SAMPLE01")
		out = append(out, f)
	}
	return out
}
