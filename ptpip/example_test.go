package ptpip_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"time"

	"oddparts.dev/ptpdrop/ptpip"
	"oddparts.dev/ptpdrop/ptpip/canon"
	"oddparts.dev/ptpdrop/ptpip/ptp"
	"oddparts.dev/ptpdrop/ptpip/ptpusb"
)

// Both PTP/IP and USB connections implement ptp.Transporter, so ptp.Client code is
// identical over either transport.
var (
	_ ptp.Transporter = (*ptpip.Conn)(nil)
	_ ptp.Transporter = (*ptpusb.Conn)(nil)
)

func ExampleGUIDFromPairs() {
	g := ptpip.GUIDFromPairs(0x7766554433221100, 0x0000000000009988)
	fmt.Println(g.String())
	// Output: 00112233-4455-6677-8899-000000000000
}

func ExampleParseGUID() {
	g, err := ptpip.ParseGUID("0x7766554433221100-0x0000000000009988")
	fmt.Println(g == canon.DefaultGUID, err)
	// Output: true <nil>
}

// storageTransport is a minimal in-memory ptp.Transporter used by examples.
type storageTransport struct {
	objects map[uint32][]byte
}

func (t *storageTransport) Exec(ctx context.Context, op uint16, params []uint32, dataOut []byte, dst io.Writer) ([]uint32, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if dst == nil {
		dst = io.Discard
	}
	switch op {
	case ptp.OpOpenSession, ptp.OpCloseSession:
		return nil, nil
	case ptp.OpGetStorageIDs:
		_, err := dst.Write(ptp.MarshalStorageIDs([]uint32{0x00010001}))
		return nil, err
	case ptp.OpGetObject:
		payload, ok := t.objects[params[0]]
		if !ok {
			return nil, &ptpip.ResponseError{Op: op, Code: ptp.RespInvalidObjectHandle, Params: params}
		}
		_, err := dst.Write(payload)
		return nil, err
	default:
		return nil, &ptpip.ResponseError{Op: op, Code: ptp.RespOperationNotSupported}
	}
}

// Example_overCustomTransporter bridges any transport into ptp.Client: implement
// ptp.Transporter (one Exec method) and the full dataset and operation API works.
func Example_overCustomTransporter() {
	tr := &storageTransport{objects: map[uint32][]byte{0x80000001: []byte("JPEGDATA")}}
	cli := ptp.NewClient(tr)

	ctx := context.Background()
	if err := cli.OpenSession(ctx, 1); err != nil {
		log.Fatal(err)
	}
	ids, err := cli.GetStorageIDs(ctx)
	if err != nil {
		log.Fatal(err)
	}
	var img bytes.Buffer
	n, err := cli.GetObject(ctx, 0x80000001, &img)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("storages=%x bytes=%d data=%s\n", ids, n, img.String())
	// Output: storages=[10001] bytes=8 data=JPEGDATA
}

func ExampleIsResponseCode() {
	err := error(&ptpip.ResponseError{Op: ptp.OpGetObject, Code: ptp.RespTransactionCancelled})
	fmt.Println(ptpip.IsResponseCode(err, ptp.RespTransactionCancelled))

	busy := &ptpip.InitFailError{Reason: ptpip.FailBusy}
	fmt.Println(busy.IsBusy(), busy.IsRejected())
	// Output:
	// true
	// true false
}

// ExampleDial_canon connects to a Canon EOS body over Wi-Fi using airnef's GUID and
// friendly name so existing pairings keep working, then streams an object to dst.
func ExampleDial_canon() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	conn, err := ptpip.Dial(ctx, "192.168.1.42:15740",
		ptpip.WithGUID(canon.DefaultGUID),
		ptpip.WithFriendlyName(canon.DefaultFriendlyName), // "airnef"
	)
	if err != nil {
		var initFail *ptpip.InitFailError
		if errors.As(err, &initFail) && initFail.IsRejected() {
			log.Println("camera rejected initiator: pair it on the camera screen first")
		}
		log.Fatal(err)
	}
	defer conn.Close()

	cli := ptp.NewClient(conn)
	if err := canon.OpenSession(ctx, cli, canon.SessionOpts{
		SessionID:  1,
		RemoteMode: true, // SetRemoteMode(1) for Canon remote control
		EventMode:  true, // SetEventMode(1) for Canon event reporting
	}); err != nil {
		log.Fatal(err)
	}
	defer cli.CloseSession(context.Background())

	if err := canon.SetClock(ctx, cli, time.Now().UTC()); err != nil {
		log.Fatal(err)
	}

	// Object handles come from cli.GetObjectHandles / cli.AllObjectHandles.
	out := io.Discard // replace with *os.File, http.ResponseWriter, etc.
	n, err := cli.GetObject(ctx, 0x80000001, out)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("downloaded %d bytes\n", n)
}

// ExampleDial_noInitialProbe connects to a generic non-Canon PTP/IP responder that
// does not implement the post-InitEventAck probe round-trip.
func ExampleDial_noInitialProbe() {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	guid, err := ptpip.ParseGUID("00112233-4455-6677-8899-aabbccddeeff")
	if err != nil {
		log.Fatal(err)
	}
	conn, err := ptpip.Dial(ctx, "192.168.1.50:15740",
		ptpip.WithInitialProbe(false),
		ptpip.WithGUID(guid),
		ptpip.WithFriendlyName("my-ptp-client"),
	)
	if err != nil {
		log.Fatal(err)
	}
	defer conn.Close()

	cli := ptp.NewClient(conn)
	if err := cli.OpenSession(ctx, 1); err != nil {
		log.Fatal(err)
	}
	defer cli.CloseSession(context.Background())

	info, err := cli.GetDeviceInfo(ctx)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(info.Model)
}

// Example_openUSB opens a camera on Linux via sysfs + usbfs and shares ptp.Client code
// with PTP/IP callers.
func Example_openUSB() {
	// Needs read/write access to the matching /dev/bus/usb/... node (udev rule or root).
	conn, err := ptpusb.OpenUSB("/sys/bus/usb/devices/1-4")
	if err != nil {
		log.Fatal(err)
	}
	defer conn.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	cli := ptp.NewClient(conn)
	if err := cli.OpenSession(ctx, 1); err != nil {
		log.Fatal(err)
	}
	defer cli.CloseSession(context.Background())

	ids, err := cli.GetStorageIDs(ctx)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(ids)
}

// ExampleConn_ExecStream streams an upload from an io.Reader (file, pipe, HTTP body)
// in 64 KiB chunks. Use ptpip.UnknownDataLength when the total size is not known.
func ExampleConn_ExecStream() {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	conn, err := ptpip.Dial(ctx, "192.168.1.42:15740",
		ptpip.WithGUID(canon.DefaultGUID),
		ptpip.WithFriendlyName(canon.DefaultFriendlyName),
	)
	if err != nil {
		log.Fatal(err)
	}
	defer conn.Close()

	cli := ptp.NewClient(conn)
	if err := canon.OpenSession(ctx, cli, canon.SessionOpts{SessionID: 1}); err != nil {
		log.Fatal(err)
	}
	defer cli.CloseSession(context.Background())

	// Standard object upload: SendObjectInfo first, then stream SendObject.
	info := &ptp.ObjectInfo{Filename: "IMG_0001.JPG", Format: 0x3801, Size: 100_000}
	_, _, _, err = cli.SendObjectInfo(ctx, info, 0, 0)
	if err != nil {
		log.Fatal(err)
	}
	payload := bytes.NewReader(make([]byte, 100_000)) // any io.Reader, e.g. os.Open(...) file
	rparams, err := conn.ExecStream(ctx, ptp.OpSendObject, nil, payload, 100_000, io.Discard)
	if err != nil {
		// On any transport/data error after command transmission, reconnect before reuse.
		log.Fatal(err)
	}
	fmt.Println(rparams)
}

// ExampleConn_CancelTransaction cancels an in-flight operation from a second
// goroutine without closing the TCP sockets.
func ExampleConn_CancelTransaction() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	conn, err := ptpip.Dial(ctx, "192.168.1.42:15740", ptpip.WithGUID(canon.DefaultGUID))
	if err != nil {
		log.Fatal(err)
	}
	defer conn.Close()

	done := make(chan error, 1)
	go func() {
		_, err := conn.Exec(ctx, 0x900D, nil, nil, io.Discard)
		done <- err
	}()

	// Give the operation time to start (or coordinate via your caller's txID source).
	time.Sleep(50 * time.Millisecond)
	txID := conn.LastTransactionID()

	cctx, ccancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer ccancel()
	if err := conn.CancelTransaction(cctx, txID); err != nil {
		log.Fatal(err)
	}
	err = <-done
	// A cancelled synchronous operation fails with *ResponseError code 0x201F.
	fmt.Println(ptpip.IsResponseCode(err, ptp.RespTransactionCancelled))
}
