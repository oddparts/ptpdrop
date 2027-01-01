package manager

import (
	"time"

	"oddparts.dev/ptpdrop/internal/config"
)

// Worker state enum strings (also used as Prometheus state labels and UI keys).
const (
	StateOffline         = "offline"
	StateConnecting      = "connecting"
	StateEnumerating     = "enumerating"
	StateDownloading     = "downloading"
	StateIdle            = "idle"
	StatePairingRequired = "pairing_required"
	StateModeUnsupported = "mode_unsupported"
	StateStorageMissing  = "storage_missing"
	StatePaused          = "paused"
)

// ActiveFileInfo describes the file currently transferring.
type ActiveFileInfo struct {
	Name       string  `json:"name"`
	DoneBytes  uint64  `json:"done_bytes"`
	TotalBytes uint64  `json:"total_bytes"`
	SpeedBPS   float64 `json:"bytes_per_sec"`
}

// RecentItem is one entry in a camera's recent uploads list.
type RecentItem struct {
	Filename   string `json:"filename"`
	Size       uint64 `json:"size"`
	UploadedAt string `json:"uploaded_at"`
}

// CameraStatusJSON is the JSON snapshot of one camera for the API and UI.
type CameraStatusJSON struct {
	Name              string          `json:"name"`
	Model             string          `json:"model"`
	Serial            string          `json:"serial"`
	IP                string          `json:"ip"`
	Mode              string          `json:"mode"`
	ModeDescription   string          `json:"mode_description"`
	State             string          `json:"state"`
	StateLabel        string          `json:"state_label"`
	LastSeen          string          `json:"last_seen"`
	SessionFiles      int64           `json:"session_files"`
	SessionBytes      int64           `json:"session_bytes"`
	LifetimeFiles     int64           `json:"lifetime_files"`
	LifetimeBytes     int64           `json:"lifetime_bytes"`
	PendingCount      int             `json:"pending_count"`
	ResumablePartials int             `json:"resumable_partials"`
	ActiveFile        *ActiveFileInfo `json:"active_file"`
	LastError         string          `json:"last_error"`
	LastErrorDetail   string          `json:"last_error_detail"`
	LastBatch         string          `json:"last_batch"`
	Layout            string          `json:"layout"`
	DirTemplate       string          `json:"dir_template"`
	FilenameTemplate  string          `json:"filename_template"`
	Recent            []RecentItem    `json:"recent"`
}

// Snapshot is the top-level JSON status payload.
type Snapshot struct {
	Version          string             `json:"version"`
	UptimeSeconds    int64              `json:"uptime_seconds"`
	StorageFreeBytes uint64             `json:"storage_free_bytes"`
	Cameras          []CameraStatusJSON `json:"cameras"`
}

// ModeDescription returns a plain-English description of a selection mode.
func ModeDescription(mode string) string {
	switch mode {
	case config.ModeAll:
		return "all — auto-uploads new files matching extensions and folder filters"
	case config.ModeProtected:
		return "protected — auto-uploads files marked Protected on the camera"
	case config.ModeCameraList:
		return "camera_list — downloads files in the camera's transfer list"
	case config.ModeManual:
		return "manual — lists files on card; downloads only files selected here"
	default:
		return mode
	}
}

// StateLabel maps worker state enum to friendly badge text.
func StateLabel(state string) string {
	switch state {
	case StateIdle:
		return "up to date"
	case StateOffline:
		return "waiting for camera Wi-Fi"
	case StateConnecting:
		return "connecting"
	case StateEnumerating:
		return "checking camera files"
	case StateDownloading:
		return "downloading"
	case StatePairingRequired:
		return "pairing needed"
	case StateModeUnsupported:
		return "mode not supported by camera"
	case StateStorageMissing:
		return "storage not mounted"
	case StatePaused:
		return "paused"
	default:
		return state
	}
}

func formatTimePtr(t time.Time, ok bool) string {
	if !ok || t.IsZero() {
		return ""
	}
	return t.Local().Format("2006-01-02 15:04:05")
}
