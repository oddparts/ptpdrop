package config

import "testing"

func TestAdvertiseOptionParsesAndDefaultsFalse(t *testing.T) {
	base := `
state_dir = "/tmp/st"
[[cameras]]
name = "g9x"
ip = "192.0.2.99"
dir = "/tmp/photos"
`
	cfg, err := Parse([]byte(base))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Cameras[0].Advertise {
		t.Fatal("Advertise should default to false")
	}
	cfg2, err := Parse([]byte(base + "advertise = true\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg2.Cameras[0].Advertise {
		t.Fatal("Advertise = true not parsed")
	}
}
