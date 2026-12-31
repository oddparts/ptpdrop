package ptp_test

import (
	"testing"

	"oddparts.dev/ptpdrop/ptpip/ptp"
)

func TestPropertyAndFormatCodes(t *testing.T) {
	for _, test := range []struct{ got, want uint16 }{
		{ptp.PropFNumber, 0x5007},
		{ptp.PropExposureIndex, 0x500F},
		{ptp.PropCopyrightInfo, 0x501F},
		{ptp.PropCanonISO, 0xD103},
		{ptp.FormatJPEG, 0x3801},
		{ptp.FormatTIFFEP, 0x3802},
		{ptp.FormatJFIF, 0x3808},
		{ptp.FormatTIFF, 0x380D},
	} {
		if test.got != test.want {
			t.Errorf("code = %#x, want %#x", test.got, test.want)
		}
	}
	if ptp.PropCodeName(0x5fff) != "0x5FFF" || ptp.FormatName(0xB103) != "0xB103" {
		t.Fatal("unknown code fallback must be four-digit uppercase hex")
	}
	if ptp.FormatName(ptp.FormatTIFF) != "TIFF" || ptp.PropCodeName(ptp.PropCanonISO) != "CanonISO" {
		t.Fatal("named code lookup")
	}
	for _, code := range []uint16{ptp.FormatJPEG, ptp.FormatBMP, ptp.FormatGIF, ptp.FormatPNG, ptp.FormatTIFF, ptp.FormatJP2} {
		if !(ptp.ObjectInfo{Format: code}).IsImage() {
			t.Errorf("format %#x should be image", code)
		}
	}
	if (ptp.ObjectInfo{Format: ptp.FormatAssociation}).IsImage() {
		t.Fatal("association is not an image")
	}
}

func TestDeviceInfoSupportLookups(t *testing.T) {
	d := &ptp.DeviceInfo{
		OperationsSupported: []uint16{0x1014}, EventsSupported: []uint16{0x4002},
		DevicePropertiesSupported: []uint16{ptp.PropFNumber}, CaptureFormatsSupported: []uint16{ptp.FormatJPEG},
		ImageFormatsSupported: []uint16{ptp.FormatPNG},
	}
	checks := []bool{
		d.HasOperation(0x1014), d.HasEvent(0x4002), d.HasProperty(ptp.PropFNumber),
		d.HasCaptureFormat(ptp.FormatJPEG), d.HasImageFormat(ptp.FormatPNG),
		d.HasFormat(ptp.FormatJPEG), d.HasFormat(ptp.FormatPNG),
	}
	for i, supported := range checks {
		if !supported {
			t.Fatalf("missing advertised support at index %d", i)
		}
	}
	if d.HasFormat(ptp.FormatGIF) || d.HasProperty(0xFFFF) || (*ptp.DeviceInfo)(nil).HasFormat(ptp.FormatJPEG) {
		t.Fatal("unadvertised support")
	}
}
