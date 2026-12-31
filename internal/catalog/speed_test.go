package catalog

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"oddparts.dev/ptpdrop/ptpip/ptp"
)

// slowMock adds simulated per-RPC latency to mockCam outside its mutex for wall-time measurements.
type slowMock struct {
	base *mockCam
}

func (s *slowMock) Exec(ctx context.Context, op uint16, params []uint32, dataOut []byte, dst io.Writer) ([]uint32, error) {
	if op == ptp.OpGetObjectInfo {
		time.Sleep(2 * time.Millisecond)
	} else if op == ptp.OpGetObjectHandles {
		time.Sleep(1 * time.Millisecond)
	}
	return s.base.Exec(ctx, op, params, dataOut, dst)
}

func TestBatchEnumerationIsOrderOfMagnitudeFasterWithSimulatedLatency(t *testing.T) {
	// 500 files at ~2ms simulated per-ObjectInfo latency: batch should be >20x faster than serial.
	camSlow := buildLargeCam(false, 10, 50)
	t0 := time.Now()
	_, stSlow, err := Enumerate(t.Context(), ptp.NewClient(&slowMock{base: camSlow}), nil, Options{})
	require.NoError(t, err)
	dSlow := time.Since(t0)

	camFast := buildLargeCam(true, 10, 50)
	t1 := time.Now()
	_, stFast, err := Enumerate(t.Context(), ptp.NewClient(&slowMock{base: camFast}), nil, Options{})
	require.NoError(t, err)
	dFast := time.Since(t1)

	require.Equal(t, 500, camSlow.fileOICalls)
	require.Equal(t, 0, camFast.fileOICalls)
	require.Less(t, dFast*20, dSlow, "batch enumeration should be >20x faster than serial GetObjectInfo (batch=%v, serial=%v)", dFast, dSlow)
	t.Logf("500 files simulated latency: standard GetObjectInfo=%v (%d OI calls) vs batch=%v (%d batch calls)", dSlow, stSlow.OICalls, dFast, stFast.BatchCalls)
}

func TestWarmCacheLatencyAdvantageWithoutBatch(t *testing.T) {
	cam := buildLargeCam(false, 3, 100) // 300 files, 3 folders.
	cs := &memCacheStore{}
	cli := ptp.NewClient(&slowMock{base: cam})

	_, _, err := Enumerate(t.Context(), cli, cs, Options{})
	require.NoError(t, err)

	t0 := time.Now()
	_, st, err := Enumerate(t.Context(), cli, cs, Options{})
	require.NoError(t, err)
	require.Less(t, time.Since(t0), 150*time.Millisecond, "warm cache only revalidates 3 folders (0 file OI calls), took %v (stats %+v)", time.Since(t0), st)
}
