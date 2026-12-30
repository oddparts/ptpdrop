// Package plan computes pure download plans and layout simulation results.
package plan

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"oddparts.dev/ptpdrop/internal/config"
	"oddparts.dev/ptpdrop/internal/layout"
	"oddparts.dev/ptpdrop/internal/store"
	"oddparts.dev/ptpdrop/ptpip/ptp"
)

// Action labels for planned candidates.
type Action string

const (
	ActionDownload   Action = "download"
	ActionSkipUpload Action = "skip_uploaded"
	ActionSkipOnDisk Action = "skip_on_disk"
	ActionSkipFilter Action = "skip_filter"
	ActionError      Action = "error"
)

// Candidate is a non-folder object discovered on the camera.
type Candidate struct {
	Handle     uint32
	Info       ptp.ObjectInfo
	FolderName string
}

// Input carries configuration and current state for pure planning.
type Input struct {
	Camera         config.Camera
	Dedup          *store.DedupSnapshot
	CameraModel    string
	Serial         string
	OccupiedRel    map[string]bool // relative slash paths currently occupied on disk (for collision simulation).
	FallbackTime   time.Time       // used when ObjectInfo capture date is missing.
	ManualSelected map[uint32]bool // explicit handles selected by user in manual mode.
	Force          bool            // ignore dedup skips (explicit user re-pull); still collision-safe.
}

// Item is one planned action for a candidate.
type Item struct {
	Handle         uint32 `json:"handle"`
	SourceFilename string `json:"source_filename"`
	Capture        string `json:"capture_time"`
	Size           uint64 `json:"size"`
	TargetRel      string `json:"target_rel"`
	TargetFull     string `json:"target_full"`
	Action         Action `json:"action"`
	Renamed        bool   `json:"renamed"`
	Reason         string `json:"reason"`
}

// Counts summarizes planned actions.
type Counts struct {
	Download int `json:"download"`
	Renamed  int `json:"renamed_on_collision"`
	OnDisk   int `json:"already_in_folder"`
	Uploaded int `json:"uploaded_before"`
	Filtered int `json:"filtered_out"`
	Errors   int `json:"errors"`
}

// Run computes a pure plan over candidates for the given camera and input state.
func Run(cands []Candidate, in Input) ([]Item, Counts) {
	var counts Counts
	loc := time.Local
	cam := in.Camera

	extSet := map[string]bool{}
	for _, e := range cam.Extensions {
		extSet[strings.ToUpper(e)] = true
	}
	folderSet := map[string]bool{}
	for _, f := range cam.Folders {
		folderSet[strings.ToLower(f)] = true
	}

	used := map[string]bool{}
	for k := range in.OccupiedRel {
		used[strings.ToLower(filepath.ToSlash(k))] = true
	}

	out := make([]Item, 0, len(cands))
	nowFallback := in.FallbackTime
	if nowFallback.IsZero() {
		nowFallback = time.Unix(0, 0).UTC()
	}

	for _, c := range cands {
		if c.Info.IsFolder() {
			continue
		}
		capture, err := c.Info.CaptureTime(loc)
		if err != nil {
			capture = nowFallback
		}
		pi := Item{
			Handle:         c.Handle,
			SourceFilename: c.Info.Filename,
			Capture:        capture.In(loc).Format("2006-01-02T15:04:05"),
			Size:           c.Info.Size,
		}

		var skipReason string
		if cam.Mode == config.ModeManual && !in.ManualSelected[c.Handle] {
			skipReason = "manual mode (select specific files to download)"
		} else {
			skipReason = filterReason(c, cam, extSet, folderSet)
		}
		if skipReason != "" {
			pi.Action = ActionSkipFilter
			pi.Reason = skipReason
		} else if !in.Force {
			if in.Dedup != nil {
				m := in.Dedup.Lookup(c.Info.Filename, c.Info.Size, capture.Unix())
				switch m.Kind {
				case store.DedupUploaded:
					pi.Action = ActionSkipUpload
					pi.Reason = "already uploaded by ptpdrop"
				case store.DedupOnDisk:
					pi.Action = ActionSkipOnDisk
					pi.Reason = "already present in destination folder"
				}
			}
		}

		if pi.Action == ActionSkipFilter || pi.Action == ActionSkipUpload || pi.Action == ActionSkipOnDisk {
			bumpCounts(&counts, &pi)
			out = append(out, pi)
			continue
		}

		fields := layout.FieldsFor(&c.Info, capture, loc, cam.Name, c.FolderName)
		fields.SetModel(in.CameraModel, in.Serial)
		rel, rerr := cam.Templates.RenderPath(fields)
		if rerr != nil {
			pi.Action = ActionError
			pi.Reason = rerr.Error()
			bumpCounts(&counts, &pi)
			out = append(out, pi)
			continue
		}

		finalRel := rel
		renamed := false
		key := strings.ToLower(filepath.ToSlash(rel))
		if used[key] {
			// In planner context, collision check only applies to occupied non-dedup files on disk;
			// files skipped by dedup above never reach here, so an occupied path with same target is a real name collision.
			ext := filepath.Ext(rel)
			base := strings.TrimSuffix(rel, ext)
			stamp := capture.In(loc).Format("20060102T150405")
			candidate := fmt.Sprintf("%s-%s%s", base, stamp, ext)
			ck := strings.ToLower(filepath.ToSlash(candidate))
			for n := 2; used[ck]; n++ {
				candidate = fmt.Sprintf("%s-%s-%d%s", base, stamp, n, ext)
				ck = strings.ToLower(filepath.ToSlash(candidate))
			}
			finalRel = candidate
			renamed = true
		}
		used[strings.ToLower(filepath.ToSlash(finalRel))] = true
		pi.TargetRel = finalRel
		pi.TargetFull = filepath.Join(cam.Dir, filepath.FromSlash(finalRel))
		pi.Renamed = renamed
		pi.Action = ActionDownload
		if renamed {
			pi.Reason = "target name in use by different file; added capture timestamp"
		} else {
			pi.Reason = "new file to download"
		}
		bumpCounts(&counts, &pi)
		out = append(out, pi)
	}

	sort.SliceStable(out, func(i, j int) bool {
		iDl := out[i].Action == ActionDownload
		jDl := out[j].Action == ActionDownload
		if iDl != jDl {
			return iDl
		}
		return out[i].Capture < out[j].Capture
	})
	return out, counts
}

func bumpCounts(c *Counts, pi *Item) {
	switch pi.Action {
	case ActionDownload:
		c.Download++
		if pi.Renamed {
			c.Renamed++
		}
	case ActionSkipOnDisk:
		c.OnDisk++
	case ActionSkipUpload:
		c.Uploaded++
	case ActionSkipFilter:
		c.Filtered++
	case ActionError:
		c.Errors++
	}
}

func filterReason(c Candidate, cam config.Camera, extSet, folderSet map[string]bool) string {
	ext := strings.ToUpper(filepath.Ext(c.Info.Filename))
	if !extSet[ext] {
		return fmt.Sprintf("extension %s not in configured extensions", ext)
	}
	if len(folderSet) > 0 && !folderSet[strings.ToLower(c.FolderName)] {
		return fmt.Sprintf("card folder %q not in folders filter", c.FolderName)
	}
	if cam.Mode == config.ModeProtected && !c.Info.IsProtected() {
		return "not marked Protected on camera"
	}
	return ""
}
