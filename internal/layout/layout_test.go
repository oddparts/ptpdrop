package layout

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"oddparts.dev/ptpdrop/ptpip/ptp"
)

func sampleField() Fields {
	mt := time.Date(2026, 12, 29, 14, 30, 22, 0, time.UTC)
	obj := &ptp.ObjectInfo{Filename: "IMG_1042.CR2"}
	f := FieldsFor(obj, mt, time.UTC, "6d2", "100CANON")
	f.SetModel("Canon EOS 6D Mark II", "123456")
	return f
}

func TestPresetsRenderExpectedPaths(t *testing.T) {
	want := map[string]string{
		"flat":        "IMG_1042.CR2",
		"year":        "2026/IMG_1042.CR2",
		"month":       "2026/12/IMG_1042.CR2",
		"date":        "2026/2026-12-29/IMG_1042.CR2",
		"folder":      "100CANON/IMG_1042.CR2",
		"camera_year": "6d2/2026/IMG_1042.CR2",
	}
	f := sampleField()
	for preset, expected := range want {
		t.Run(preset, func(t *testing.T) {
			tmpl, err := Compile(preset, "", "")
			require.NoError(t, err)
			got, err := tmpl.RenderPath(f)
			require.NoError(t, err)
			require.Equal(t, expected, got)
		})
	}
}

func TestCustomTemplates(t *testing.T) {
	tmpl, err := Compile("custom", "{{ .Year }}/{{ .Month }}", "{{ upper .Camera }}-{{ .Timestamp }}-{{ .Basename }}{{ .Ext }}")
	require.NoError(t, err)
	got, err := tmpl.RenderPath(sampleField())
	require.NoError(t, err)
	require.Equal(t, "2026/12/6D2-20261229T143022-IMG_1042.CR2", got)
}

func TestTemplateValidationRejectsUnsafePaths(t *testing.T) {
	cases := []struct {
		name string
		dir  string
		file string
	}{
		{"traversal", "../outside", "{{ .Filename }}"},
		{"absolute", "/abs", "{{ .Filename }}"},
		{"colon filename", "", "x:{{ .Filename }}"},
		{"no extension", "", "{{ .Basename }}"},
		{"reserved device name", "", "CON.JPG"},
		{"slash in filename", "", "{{ .Folder }}/{{ .Filename }}"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Compile("custom", tc.dir, tc.file)
			require.Error(t, err)
		})
	}
}
