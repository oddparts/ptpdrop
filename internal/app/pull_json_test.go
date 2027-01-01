package app

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPullSummaryJSONRoundTrip(t *testing.T) {
	want := pullSummary{
		Cameras: []pullCameraSummary{
			{Camera: "first", FilesDownloaded: 2, BytesDownloaded: 1024, Complete: true},
			{Camera: "second", FilesDownloaded: 1, BytesDownloaded: 512, Complete: false, Error: "camera offline"},
		},
		FilesDownloaded: 3, BytesDownloaded: 1536, Complete: false,
	}
	var out bytes.Buffer
	require.NoError(t, json.NewEncoder(&out).Encode(want))
	encoded := out.String()
	var got pullSummary
	require.NoError(t, json.NewDecoder(&out).Decode(&got))
	require.Equal(t, want, got)
	require.Contains(t, encoded, `"files_downloaded":3`)
	require.Contains(t, encoded, `"bytes_downloaded":1536`)
}
