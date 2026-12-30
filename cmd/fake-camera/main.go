// Command fake-camera serves a directory (or synthetic sample files) over PTP/IP for local testing.
package main

import (
	"bytes"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"oddparts.dev/ptpdrop/ptpip/ptpsim"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:15740", "TCP listen address (host:port)")
	dir := flag.String("dir", "", "directory of files to serve on virtual SD card (default: synthetic demo files)")
	model := flag.String("model", "Canon EOS 6D Mark II", "camera model string reported in GetDeviceInfo")
	serial := flag.String("serial", "12345678", "serial number reported in GetDeviceInfo")
	count := flag.Int("count", 6, "number of synthetic files to generate when --dir is empty")
	sizeKB := flag.Int("size-kb", 512, "size of each synthetic file in KiB")
	dropAfter := flag.Int64("drop-after", 0, "drop the next file transfer after N payload bytes (0 = disabled)")
	dropPreResp := flag.Bool("drop-before-response", false, "drop after EndData before OperationResponse once")
	flag.Parse()

	cfg := ptpsim.Config{Model: *model, Serial: *serial, DotZeroDates: true}
	if *dir != "" {
		fi, err := os.Stat(*dir)
		if err != nil || !fi.IsDir() {
			log.Fatalf("--dir %q is not a readable directory", *dir)
		}
		cfg.FS = os.DirFS(*dir)
	}
	sim := ptpsim.New(cfg)
	defer func() { _ = sim.Close() }()
	if *dropAfter > 0 {
		sim.DropNextTransferAfter(*dropAfter)
	}
	if *dropPreResp {
		sim.DropBeforeResponseOnce()
	}

	if *dir == "" {
		mt := time.Date(2026, 12, 29, 14, 30, 22, 0, time.UTC)
		sz := *sizeKB * 1024
		if sz < 1024 {
			sz = 1024
		}
		for i := 0; i < *count; i++ {
			data := bytes.Repeat([]byte{byte(0x40 + i%50)}, sz)
			name := fmt.Sprintf("DCIM/100CANON/IMG_%04d.JPG", i+1)
			if i%3 == 1 {
				name = fmt.Sprintf("DCIM/100CANON/IMG_%04d.CR2", i+1)
			}
			sim.AddFile(name, data, mt.Add(time.Duration(i)*time.Minute))
		}
	}

	addr, err := sim.Start(*listen)
	if err != nil {
		log.Fatalf("listen on %s: %v", *listen, err)
	}
	log.Printf("fake-camera serving %s on %s (dir=%q)", *model, addr, *dir)
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	<-sig
}
