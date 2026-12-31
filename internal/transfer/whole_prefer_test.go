package transfer

import (
	"bytes"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
	"oddparts.dev/ptpdrop/ptpip/ptp"
)

func TestPreferWholeStreamsSmallFileWithoutPartialOps(t *testing.T) {
	payload := bytes.Repeat([]byte{0x3b}, 32*1024)
	tr := &fakeObjectTransport{payload: payload}
	cli := ptp.NewClient(tr)
	dir := t.TempDir()

	res, err := DownloadFile(t.Context(), cli, Task{
		Handle: 7, Info: ptp.ObjectInfo{Size: uint64(len(payload)), Filename: "IMG_0007.JPG"},
		Dir: dir, TargetRel: "IMG_0007.JPG", PreferWhole: true,
	}, DefaultChunkSize, nil)
	require.NoError(t, err)
	require.Equal(t, []uint16{ptp.OpGetObject}, tr.calls, "PreferWhole must stream with one GetObject call")

	got, err := os.ReadFile(res.FinalPath)
	require.NoError(t, err)
	require.True(t, bytes.Equal(payload, got))
}

func TestPreferWholeFalseKeepsChunkedPartialPath(t *testing.T) {
	payload := bytes.Repeat([]byte{0x4c}, 16*1024)
	tr := &fakeObjectTransport{payload: payload}
	cli := ptp.NewClient(tr)
	dir := t.TempDir()

	res, err := DownloadFile(t.Context(), cli, Task{
		Handle: 8, Info: ptp.ObjectInfo{Size: uint64(len(payload)), Filename: "IMG_0008.JPG"},
		Dir: dir, TargetRel: "IMG_0008.JPG",
	}, DefaultChunkSize, nil)
	require.NoError(t, err)
	require.Equal(t, []uint16{ptp.OpGetPartialObject}, tr.calls)

	got, err := os.ReadFile(res.FinalPath)
	require.NoError(t, err)
	require.True(t, bytes.Equal(payload, got))
}
