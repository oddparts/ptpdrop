package ptp

import "fmt"

// Standard property codes use the PIMA device-property namespace.
const (
	PropBatteryLevel             uint16 = 0x5001
	PropFunctionalMode           uint16 = 0x5002
	PropImageSize                uint16 = 0x5003
	PropCompressionSetting       uint16 = 0x5004
	PropWhiteBalance             uint16 = 0x5005
	PropRGBGain                  uint16 = 0x5006
	PropFNumber                  uint16 = 0x5007
	PropFocalLength              uint16 = 0x5008
	PropFocalDistance            uint16 = 0x5009
	PropFocusMode                uint16 = 0x500A
	PropExposureMeteringMode     uint16 = 0x500B
	PropFlashMode                uint16 = 0x500C
	PropExposureTime             uint16 = 0x500D
	PropExposureProgramMode      uint16 = 0x500E
	PropExposureIndex            uint16 = 0x500F
	PropExposureBiasCompensation uint16 = 0x5010
	PropDateTime                 uint16 = 0x5011
	PropCaptureDelay             uint16 = 0x5012
	PropStillCaptureMode         uint16 = 0x5013
	PropContrast                 uint16 = 0x5014
	PropSharpness                uint16 = 0x5015
	PropDigitalZoom              uint16 = 0x5016
	PropEffectMode               uint16 = 0x5017
	PropBurstNumber              uint16 = 0x5018
	PropBurstInterval            uint16 = 0x5019
	PropTimelapseNumber          uint16 = 0x501A
	PropTimelapseInterval        uint16 = 0x501B
	PropFocusMeteringMode        uint16 = 0x501C
	PropUploadURL                uint16 = 0x501D
	PropArtist                   uint16 = 0x501E
	PropCopyrightInfo            uint16 = 0x501F
)

// Canon EOS property codes are vendor-specific, not PIMA property codes.
const (
	PropCanonAperture             uint16 = 0xD101
	PropCanonShutterSpeed         uint16 = 0xD102
	PropCanonISO                  uint16 = 0xD103
	PropCanonExposureCompensation uint16 = 0xD104
	PropCanonAutoExposureMode     uint16 = 0xD105
	PropCanonDriveMode            uint16 = 0xD106
	PropCanonMeteringMode         uint16 = 0xD107
	PropCanonFocusMode            uint16 = 0xD108
	PropCanonWhiteBalance         uint16 = 0xD109
	PropCanonColorTemperature     uint16 = 0xD10A
	PropCanonPictureStyle         uint16 = 0xD110
	PropCanonBatteryPower         uint16 = 0xD111
	PropCanonCameraTime           uint16 = 0xD113
	PropCanonCaptureDestination   uint16 = 0xD11C
	PropCanonImageFormat          uint16 = 0xD120
)

// Standard image formats are PIMA ObjectFormat codes.
const (
	FormatJPEG     uint16 = 0x3801
	FormatTIFFEP   uint16 = 0x3802
	FormatFlashPix uint16 = 0x3803
	FormatBMP      uint16 = 0x3804
	FormatCIFF     uint16 = 0x3805
	FormatGIF      uint16 = 0x3807
	FormatJFIF     uint16 = 0x3808
	FormatPCD      uint16 = 0x3809
	FormatPICT     uint16 = 0x380A
	FormatPNG      uint16 = 0x380B
	FormatTIFF     uint16 = 0x380D
	FormatTIFFIT   uint16 = 0x380E
	FormatJP2      uint16 = 0x380F
	FormatJPX      uint16 = 0x3810
)

// IsImage reports whether the format is a defined PIMA still-image format.
func (o ObjectInfo) IsImage() bool {
	switch o.Format {
	case FormatJPEG, FormatTIFFEP, FormatFlashPix, FormatBMP, FormatCIFF, FormatGIF, FormatJFIF, FormatPCD,
		FormatPICT, FormatPNG, FormatTIFF, FormatTIFFIT, FormatJP2, FormatJPX:
		return true
	}
	return false
}

func hasCode(codes []uint16, code uint16) bool {
	for _, supported := range codes {
		if supported == code {
			return true
		}
	}
	return false
}

// HasOperation reports whether the operation appears in OperationsSupported.
func (d *DeviceInfo) HasOperation(op uint16) bool {
	return d != nil && hasCode(d.OperationsSupported, op)
}

// HasEvent reports whether the event appears in EventsSupported.
func (d *DeviceInfo) HasEvent(code uint16) bool { return d != nil && hasCode(d.EventsSupported, code) }

// HasProperty reports whether the property appears in DevicePropertiesSupported.
func (d *DeviceInfo) HasProperty(code uint16) bool {
	return d != nil && hasCode(d.DevicePropertiesSupported, code)
}

// HasCaptureFormat reports whether the format appears in CaptureFormatsSupported.
func (d *DeviceInfo) HasCaptureFormat(code uint16) bool {
	return d != nil && hasCode(d.CaptureFormatsSupported, code)
}

// HasImageFormat reports whether the format appears in ImageFormatsSupported.
func (d *DeviceInfo) HasImageFormat(code uint16) bool {
	return d != nil && hasCode(d.ImageFormatsSupported, code)
}

// HasFormat checks both CaptureFormatsSupported and ImageFormatsSupported.
func (d *DeviceInfo) HasFormat(code uint16) bool {
	return d.HasCaptureFormat(code) || d.HasImageFormat(code)
}

var standardPropNames = []string{
	"BatteryLevel", "FunctionalMode", "ImageSize", "CompressionSetting", "WhiteBalance", "RGBGain", "FNumber",
	"FocalLength", "FocalDistance", "FocusMode", "ExposureMeteringMode", "FlashMode", "ExposureTime",
	"ExposureProgramMode", "ExposureIndex", "ExposureBiasCompensation", "DateTime", "CaptureDelay",
	"StillCaptureMode", "Contrast", "Sharpness", "DigitalZoom", "EffectMode", "BurstNumber", "BurstInterval",
	"TimelapseNumber", "TimelapseInterval", "FocusMeteringMode", "UploadURL", "Artist", "CopyrightInfo",
}

// PropCodeName returns a known property name or four-digit uppercase hex for an unknown code.
func PropCodeName(code uint16) string {
	if code >= PropBatteryLevel && code <= PropCopyrightInfo {
		return standardPropNames[code-PropBatteryLevel]
	}
	switch code {
	case PropCanonAperture:
		return "CanonAperture"
	case PropCanonShutterSpeed:
		return "CanonShutterSpeed"
	case PropCanonISO:
		return "CanonISO"
	case PropCanonExposureCompensation:
		return "CanonExposureCompensation"
	case PropCanonAutoExposureMode:
		return "CanonAutoExposureMode"
	case PropCanonDriveMode:
		return "CanonDriveMode"
	case PropCanonMeteringMode:
		return "CanonMeteringMode"
	case PropCanonFocusMode:
		return "CanonFocusMode"
	case PropCanonWhiteBalance:
		return "CanonWhiteBalance"
	case PropCanonColorTemperature:
		return "CanonColorTemperature"
	case PropCanonPictureStyle:
		return "CanonPictureStyle"
	case PropCanonBatteryPower:
		return "CanonBatteryPower"
	case PropCanonCameraTime:
		return "CanonCameraTime"
	case PropCanonCaptureDestination:
		return "CanonCaptureDestination"
	case PropCanonImageFormat:
		return "CanonImageFormat"
	}
	return fmt.Sprintf("0x%04X", code)
}

// FormatName returns a known format name or four-digit uppercase hex for an unknown code.
func FormatName(code uint16) string {
	switch code {
	case FormatAssociation:
		return "Association"
	case FormatJPEG:
		return "JPEG"
	case FormatTIFFEP:
		return "TIFFEP"
	case FormatFlashPix:
		return "FlashPix"
	case FormatBMP:
		return "BMP"
	case FormatCIFF:
		return "CIFF"
	case FormatGIF:
		return "GIF"
	case FormatJFIF:
		return "JFIF"
	case FormatPCD:
		return "PCD"
	case FormatPICT:
		return "PICT"
	case FormatPNG:
		return "PNG"
	case FormatTIFF:
		return "TIFF"
	case FormatTIFFIT:
		return "TIFFIT"
	case FormatJP2:
		return "JP2"
	case FormatJPX:
		return "JPX"
	}
	return fmt.Sprintf("0x%04X", code)
}
