package catalog

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	ptip "oddparts.dev/ptpdrop/ptpip"
	"oddparts.dev/ptpdrop/ptpip/canon"
	"oddparts.dev/ptpdrop/ptpip/ptp"
	"oddparts.dev/ptpdrop/ptpip/ptpsim"
)

func TestCatalogAgainstLiveSimulatorBatchAndFallback(t *testing.T) {
	for _, tc := range []struct {
		name  string
		batch bool
		fail  uint16
	}{
		{name: "batch enabled over real TCP wire", batch: true},
		{name: "batch advertised but returns GeneralError -> standard fallback", batch: true, fail: 0x2002},
		{name: "batch disabled in simulator -> standard path", batch: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sim := ptpsim.New(ptpsim.Config{Model: "Canon EOS 6D Mark II", Serial: "SIMWIRE1", BatchInfoSupport: tc.batch})
			addr, err := sim.Start("127.0.0.1:0")
			require.NoError(t, err)
			defer func() { _ = sim.Close() }()

			mt := time.Date(2026, 12, 29, 12, 0, 0, 0, time.Local)
			sim.AddFile("100CANON/IMG_0001.JPG", bytes.Repeat([]byte{1}, 2000), mt)
			sim.AddFile("100CANON/IMG_0002.CR2", bytes.Repeat([]byte{2}, 5000), mt.Add(time.Minute))
			sim.AddFile("101CANON/IMG_0003.JPG", bytes.Repeat([]byte{3}, 3000), mt.Add(2*time.Minute))
			sim.AddFile("ROOTSHOT.JPG", bytes.Repeat([]byte{4}, 1500), mt.Add(3*time.Minute))
			if tc.fail != 0 {
				sim.SetBatchInfoFailure(tc.fail)
			}

			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			conn, err := ptip.Dial(ctx, addr, ptip.WithGUID(canon.DefaultGUID))
			require.NoError(t, err)
			defer func() { _ = conn.Close() }()

			cli := ptp.NewClient(conn)
			require.NoError(t, canon.OpenSession(ctx, cli, canon.SessionOpts{SessionID: conn.SessionID()}))

			cs := &memCacheStore{}
			objects, st, err := Enumerate(ctx, cli, cs, Options{})
			require.NoError(t, err)

			// Check all four expected files by name and exact byte size.
			wantSizes := map[string]uint64{"IMG_0001.JPG": 2000, "IMG_0002.CR2": 5000, "IMG_0003.JPG": 3000, "ROOTSHOT.JPG": 1500}
			seen := map[string]bool{}
			for _, inf := range objects {
				if inf.IsFolder() {
					continue
				}
				for wn, ws := range wantSizes {
					if inf.Filename == wn && inf.Size == ws {
						seen[wn] = true
					}
				}
			}
			for wn := range wantSizes {
				require.True(t, seen[wn], "missing expected file %s in catalog result", wn)
			}

			if tc.batch && tc.fail == 0 {
				require.True(t, st.UsedBatch)
				require.Equal(t, 0, st.OICalls, "batch covers files and folders without standard GetObjectInfo")
			} else {
				require.Greater(t, st.OICalls, 0, "standard fallback must fetch ObjectInfo")
			}

			// Second pass must validate warm cache and avoid re-downloading unchanged file metadata via batch/fetch waste.
			_, st2, err := Enumerate(ctx, cli, cs, Options{})
			require.NoError(t, err)
			require.True(t, st2.CacheValid)
			require.GreaterOrEqual(t, st2.FromCache, 4)
		})
	}
}
