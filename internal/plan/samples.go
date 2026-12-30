package plan

import (
	"strings"

	"oddparts.dev/ptpdrop/internal/layout"
	"oddparts.dev/ptpdrop/ptpip/ptp"
)

// CandidatesFromObjects builds planner candidates from a handle->ObjectInfo map, resolving card folders.
func CandidatesFromObjects(objects map[uint32]ptp.ObjectInfo) []Candidate {
	out := make([]Candidate, 0, len(objects))
	for h, obj := range objects {
		if obj.IsFolder() {
			continue
		}
		folder := "root"
		if p, ok := objects[obj.Parent]; ok && p.IsFolder() {
			folder = p.Filename
		}
		out = append(out, Candidate{Handle: h, Info: obj, FolderName: folder})
	}
	return out
}

// SampleCandidates returns deterministic sample candidates for offline template previews.
func SampleCandidates() []Candidate {
	samples := layout.Samples()
	sizes := []uint64{3_800_000, 26_400_000, 42_000_000, 25_900_000, 3_600_000, 5_100_000, 31_000_000}
	out := make([]Candidate, 0, len(samples))
	for i, f := range samples {
		captureRaw := f.DateCompact + "T" + f.TimeCompact
		sz := sizes[i%len(sizes)]
		folder := strings.TrimPrefix(f.Folder, "DCIM/")
		if idx := strings.LastIndexByte(folder, '/'); idx >= 0 {
			folder = folder[idx+1:]
		}
		out = append(out, Candidate{
			Handle: uint32(1000 + i),
			Info: ptp.ObjectInfo{
				Filename:       f.Filename,
				Size:           sz,
				CaptureDateRaw: captureRaw,
			},
			FolderName: folder,
		})
	}
	return out
}
