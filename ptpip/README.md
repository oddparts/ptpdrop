# ptpip

Go implementation of PTP/IP (CIPA DC-X005) and PTP over USB (PIMA 15740) with zero
non-standard-library dependencies — including its tests and examples.

- Module: `oddparts.dev/ptpdrop/ptpip` (nested module inside the `ptpdrop` repository)
- Go version: **1.27+** (`go 1.27.0` in `ptpip/go.mod`)
- External module requirements: **none** (`go.mod` contains no `require` directives)

## Packages

| Package | What it provides |
| --- | --- |
| `oddparts.dev/ptpdrop/ptpip` | CIPA DC-X005 PTP/IP initiator transport over two TCP sockets (`Dial`, `Conn`). Operations via `Exec`, `ExecBytes` and streaming `ExecStream`; protocol cancellation via `CancelTransaction`; PTP events on `Events()`. |
| `oddparts.dev/ptpdrop/ptpip/ptp` | ISO 15740 datasets and all Table 18 operations over `ptp.Transporter` (`Execute` escape hatch for vendor ops). Adds `DevicePropDesc` and DTS `Value` codecs, typed `GetProp`/`SetProp`/`GetPropAs`/`SetPropChecked` and `WatchProperty`, strict checked marshalers, writer-level `DownloadObject` and streaming `UploadObject`, `EventHub` fan-out, thread-safe `ObjectCache`, `Session`/`Storage` lifecycle wrappers with explicit `Reconnect`, and `CaptureOnce`/`OpenCapture` capture helpers. |
| `oddparts.dev/ptpdrop/ptpip/canon` | Canon vendor extensions: EOS `GetObjectInfoEx` (`0x9109`) batch codec, `BatchProvider` for `ptpcat`, connection `Profile` preambles (airnef-compatible zero-state-change default), shared `SessionContext` with `.EOS()` and `.PowerShot()` handles on one client, airnef pairing defaults (`DefaultGUID`, `DefaultFriendlyName = "airnef"`), `OpenSession`, `SetClock`, SSDP discovery (`Discover`) and UPnP advertisement (`Advertise`). |
| `oddparts.dev/ptpdrop/ptpip/ptpcat` | Public card metadata enumerator (`Enumerate`) with ground-truth handle completeness, optional injected `BatchProvider` and `CacheStore` interfaces, and `Entry` paths with handles. |
| `oddparts.dev/ptpdrop/ptpip/ptpfs` | Read-only `io/fs.FS` adapter (`fs.FS`, `fs.ReadDirFS`, `fs.StatFS`, `fs.ReadFileFS`) over camera storage with bounded-memory partial-object reads and `Invalidate`. |
| `oddparts.dev/ptpdrop/ptpip/ptpdl` | Atomic file download helper (`DownloadToFile`) writing to a temp file, syncing, and renaming into place only on verified success. |
| `oddparts.dev/ptpdrop/ptpip/ptpusb` | PIMA 15740 USB transport. On Linux `OpenUSB` claims the Still Image interface via usbfs async URBs; `ListUSBDevices` enumerates PTP interfaces from sysfs without libusb; `ExecReader` streams Data-Out uploads in bounded memory. Also `Open` over any pluggable `Device`. |
| `oddparts.dev/ptpdrop/ptpip/ptpsim` | In-process PTP/IP camera simulator (`ptpsim.New`, `Start`, `AddFile`, `SetBusy`) with `SetOnOpData` vendor-op hook, variadic `EmitEvent`, thumbnails, protection-aware delete, uploads, raw property tables and optional `0x9109` batch support (`BatchInfoSupport: true`). |

## Getting the module into another project

### Local `replace` directive (always works)

With a local checkout of this repository (cloned from the public mirror
`https://github.com/oddparts/ptpdrop.git`, for example at `/abs/path/to/ptpdrop`),
add a `replace` to your consumer `go.mod`:

```go
require oddparts.dev/ptpdrop/ptpip v0.0.0

replace oddparts.dev/ptpdrop/ptpip => /abs/path/to/ptpdrop/ptpip
```

A relative replacement also works (relative paths in `replace` are resolved
against the directory containing your `go.mod`):

```go
replace oddparts.dev/ptpdrop/ptpip => ../ptpdrop/ptpip
```

Then run `go mod tidy`. Because `ptpip` has no dependencies outside the Go standard
library, the replacement does not pull anything else into your module graph.

### Once the GitHub mirror and `oddparts.dev` vanity metadata are enabled

For public `go get` to work, the vanity endpoint must serve a `go-import` meta tag at
`/ptpdrop` (and any sub-prefix Go queries while resolving the module path):

```html
<meta name="go-import" content="oddparts.dev/ptpdrop git https://github.com/oddparts/ptpdrop.git">
```

Go checks `/ptpdrop?go-get=1` (and `/ptpdrop/ptpip?go-get=1`) when resolving the
nested module path `oddparts.dev/ptpdrop/ptpip`, so the `oddparts.dev/ptpdrop` prefix
mapping above covers `ptpip` once it serves that tag. Because `ptpip` is a nested
module, releases are tagged `ptpip/vX.Y.Z`:

```sh
go get oddparts.dev/ptpdrop/ptpip@ptpip/v0.1.0
```

Once the mirror and meta tag are live and a `ptpip/vX.Y.Z` tag is mirrored to the
public repository, standard `go get` works through the default public module proxy
and checksum database with no `GOPRIVATE` or git URL rewrite:

```sh
go get oddparts.dev/ptpdrop/ptpip@ptpip/v0.1.0
```

Until then, clone the public repository (`https://github.com/oddparts/ptpdrop.git`)
and use the local `replace` directive above.

## Examples

### 1. Canon EOS over Wi-Fi (PTP/IP, airnef identity)

Many Canon bodies only pair with initiator profiles they already know. Passing
`canon.DefaultGUID` and `canon.DefaultFriendlyName` reuses an airnef pairing.

```go
ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
defer cancel()

conn, err := ptpip.Dial(ctx, "192.168.1.42:15740",
	ptpip.WithGUID(canon.DefaultGUID),
	ptpip.WithFriendlyName(canon.DefaultFriendlyName), // "airnef"
)
if err != nil {
	var initFail *ptpip.InitFailError
	if errors.As(err, &initFail) && initFail.IsRejected() {
		// Pair with the camera on its Wi-Fi menu, then retry.
	}
	return err
}
defer conn.Close()

cli := ptp.NewClient(conn)
if err := canon.OpenSession(ctx, cli, canon.SessionOpts{
	SessionID:  1,
	RemoteMode: true, // SetRemoteMode(1), needed for Canon remote shooting
	EventMode:  true, // SetEventMode(1) for Canon proprietary events
}); err != nil {
	return err
}
defer cli.CloseSession(context.Background())

if err := canon.SetClock(ctx, cli, time.Now().UTC()); err != nil {
	return err
}

// List handles and stream an object straight to an io.Writer (file, HTTP response, etc.).
handles, err := cli.AllObjectHandles(ctx, 0x00010001)
if err != nil || len(handles) == 0 {
	return err
}
info, err := cli.GetObjectInfo(ctx, handles[len(handles)-1])
if err != nil {
	return err
}
f, err := os.Create(filepath.Join("/tmp", info.Filename))
if err != nil {
	return err
}
defer f.Close()
n, err := cli.GetObject(ctx, handles[len(handles)-1], f) // streams Data-In to io.Writer
_ = n
return err
```

Discover cameras on the local network with Canon's SSDP target before dialing:

```go
found, err := canon.Discover(ctx, canon.DiscoverConfig{}) // default 2s M-SEARCH window
// found[i].IP can be combined with ptpip.DefaultPort (15740).
```

### 2. Non-Canon camera over PTP/IP

Canon bodies expect an initial `ProbeRequest`/`ProbeResponse` round-trip on the event
socket right after `InitEventAck`; some other PTP/IP responders do not implement
probe. Pass `WithInitialProbe(false)` for those and use `ptp.Client` directly rather
than `canon.OpenSession` (which sends Canon-specific `SetRemoteMode`/`SetEventMode`
vendor calls):

```go
conn, err := ptpip.Dial(ctx, "192.168.1.50:15740",
	ptpip.WithInitialProbe(false),
	ptpip.WithFriendlyName("my-ptp-client"),
)
if err != nil {
	return err
}
defer conn.Close()

cli := ptp.NewClient(conn)
if err := cli.OpenSession(ctx, 1); err != nil { // standard OpenSession, no Canon vendor calls
	return err
}
defer cli.CloseSession(context.Background())

info, err := cli.GetDeviceInfo(ctx)
```

### 3. PTP/USB on Linux — and the same code over USB or IP

`ptpusb.OpenUSB` takes a sysfs device directory (the path containing `descriptors`,
`busnum` and `devnum`). It opens `/dev/bus/usb/BBB/DDD` read/write and claims the
Still Image interface. Your user needs read/write permission on that USB device node
through a udev rule (for example `SUBSYSTEM=="usb", ATTRS{idVendor}=="04a9", MODE="0660", GROUP="plugdev"`)
or root; a kernel driver bound to the interface must also allow claiming it.

```go
usbConn, err := ptpusb.OpenUSB("/sys/bus/usb/devices/1-4")
if err != nil {
	return err
}
defer usbConn.Close()

// Identical ptp.Client code works on *ptpusb.Conn and *ptpip.Conn: both implement ptp.Transporter.
cli := ptp.NewClient(usbConn)
if err := cli.OpenSession(ctx, 1); err != nil {
	return err
}
handles, err := cli.AllObjectHandles(ctx, 0x00010001)
```

For non-Linux platforms or custom USB backends, implement `ptpusb.Device` (`BulkOut`,
`BulkIn`, `InterruptIn`, `Control`, `ClearHalt`, `Close`) and call `ptpusb.Open(dev)`.

### 4. Bridging a custom transport (`ptp.Transporter`)

`ptp.Client` only needs one method. Any transport that can run one PTP command with
optional Data-Out bytes and stream Data-In bytes into `dst` can be adapted in a few
lines:

```go
type Transporter interface {
	Exec(ctx context.Context, op uint16, params []uint32, dataOut []byte, dst io.Writer) ([]uint32, error)
}

// Example adapter wrapping an arbitrary byte-stream link (serial bridge, custom IPC, etc.):
type linkTransport struct {
	call func(ctx context.Context, op uint16, params []uint32, dataOut []byte, dst io.Writer) ([]uint32, error)
}

func (l *linkTransport) Exec(ctx context.Context, op uint16, params []uint32, dataOut []byte, dst io.Writer) ([]uint32, error) {
	if dst == nil {
		dst = io.Discard
	}
	// Return response parameters on success, or *ptpip.ResponseError on non-OK response codes.
	return l.call(ctx, op, params, dataOut, dst)
}

var _ ptp.Transporter = (*linkTransport)(nil)

// Usage: cli := ptp.NewClient(&linkTransport{call: myLinkRoundTrip})
```

### 5. Error handling

Use `errors.As` / `ptpip.IsResponseCode` to distinguish transport init failures,
PTP-level response codes, and wire protocol violations:

```go
conn, err := ptpip.Dial(ctx, addr)
if err != nil {
	var initFail *ptpip.InitFailError
	switch {
	case errors.As(err, &initFail) && initFail.IsRejected():
		// Reason 1: pairing/bonding rejected — pair on the camera.
	case errors.As(err, &initFail) && initFail.IsBusy():
		// Reason 2: responder busy — back off and retry.
	}
	return err
}
defer conn.Close()

_, err = conn.Exec(ctx, op, params, nil, &buf)
switch {
case ptpip.IsResponseCode(err, ptp.RespDeviceBusy):
	// Equivalent to checking ResponseError.Code == 0x2019.
case ptpip.IsResponseCode(err, ptp.RespTransactionCancelled):
	// Code 0x201F: transaction cancelled (e.g. after CancelTransaction).
default:
	var re *ptpip.ResponseError // non-OK PTP response: Op, Code, Params
	var pe *ptpip.ProtocolError  // malformed packet, txID mismatch, length overrun/underrun
	switch {
	case errors.As(err, &re):
		log.Printf("PTP error code 0x%04x params %v", re.Code, re.Params)
	case errors.As(err, &pe):
		log.Printf("framing/protocol violation: %v", pe)
	default:
		log.Printf("socket/context/IO error: %v", err)
	}
}
```

`ptpip.ResponseError` and `ptpip.ProtocolError` are shared with `ptpusb`, so `ptp`
client error handling works the same over USB and IP.

### 6. Events, `Event.TransactionID` and dropped events

`conn.Events()` returns a receive-only channel closed by `conn.Close()`. Events arrive
on the event socket from `eventLoop`, or inline on the command socket during `Exec`/
`ExecStream` (CIPA allows Event packets there while an operation is in flight); both
paths populate `Code`, `TransactionID` and `Params`:

```go
for ev := range conn.Events() {
	// ev.Code (uint16), ev.TransactionID (uint32), ev.Params ([]uint32)
	_ = ev
	break // or keep draining until the channel closes
}
```

Delivery is non-blocking: `Events()` is buffered with 64 slots, and if that buffer is
full an incoming event is dropped rather than stalling probe responses or command
reads. Check `conn.DroppedEvents()` to see how many have been dropped. Always drain
`Events()` in a dedicated goroutine when your application cares about events.

### 7. Cancellation: `context.Context` vs `CancelTransaction`

- **Canceling `ctx`** passed to `Exec` or `ExecStream` aborts socket I/O via deadlines
  and wraps `context.Canceled`/`context.DeadlineExceeded`. As with any transport error
  after a command is sent, reconnect before issuing more operations because the peer
  may still write Data packets.
- **`conn.CancelTransaction(ctx, txID)`** sends the CIPA Cancel packet (type 11,
  `Length=12`, 4-byte `TransactionID` body, CIPA DC-X005 §2.3.12) on **both** the
  Data/Command TCP connection and the Event TCP connection as required by §2.7.1
  (Data-Out, Data-In and other phases). It does **not** acquire `cmdMu`, so call it
  from another goroutine while an `Exec`/`ExecStream` is in flight. Outbound bytes on
  each socket are serialized by `cmdWriteMu`/`evWriteMu` so Cancel never interleaves
  inside another packet. When the responder answers with `OperationResponse` code
  `Transaction_Cancelled` (`0x201F`), the in-flight `Exec` returns
  `*ResponseError{Code: 0x201F}` and the session remains usable for the next command.
- **Asynchronous operations** (§2.7.3, e.g. open-ended capture or vendor async ops) do
  not end with an `OperationResponse` when cancelled: the responder reports completion
  with a PTP event (such as Capture Complete) on `Events()`.
- `conn.LastTransactionID()` returns the transaction ID allocated for the most recent
  `Exec`/`ExecStream` (and on `ptpusb.Conn` for `Exec`). Because `Exec` calls are
  serialized, the transaction ID of an in-flight synchronous call is also the value
  sent on the wire for that command. The `ptp` client's `InitiateOpenCapture` uses this
  to return the transaction ID that `TerminateOpenCapture(ctx, txID)` requires.

```go
done := make(chan error, 1)
go func() {
	_, err := conn.Exec(ctx, op, params, nil, &buf)
	done <- err
}()

cctx, ccancel := context.WithTimeout(context.Background(), 5*time.Second)
defer ccancel()
if err := conn.CancelTransaction(cctx, txID); err != nil {
	// Cancel socket write failed; treat connection as broken.
}
if err := <-done; err != nil {
	var re *ptpip.ResponseError
	if !errors.As(err, &re) || re.Code != ptp.RespTransactionCancelled {
		// Context cancellation, timeout or transport failure: reconnect.
	}
}
```

### 8. Streaming Data-Out (`ExecStream`)

Use `ExecStream` to upload large objects or firmware from an `io.Reader` without
holding the whole payload in a `[]byte`. `ptpip.Conn` provides it directly (it is not
part of the minimal `ptp.Transporter` interface):

```go
f, err := os.Open("firmware.bin")
if err != nil {
	return err
}
defer f.Close()
st, err := f.Stat()
if err != nil {
	return err
}

// Standard object upload sequence: SendObjectInfo, then SendObject with Data-Out.
// Format and storageID must be valid for the target camera's storage.
const storageID uint32 = 0x00010001
info := &ptp.ObjectInfo{Filename: "IMG_UPLOAD.JPG", Format: 0x3801, Size: uint64(st.Size())}
_, _, _, err = cli.SendObjectInfo(ctx, info, storageID, 0)
if err != nil {
	return err
}
_, err = conn.ExecStream(ctx, ptp.OpSendObject, nil, f, uint64(st.Size()), io.Discard)
return err
```

Framing and length rules:

- `dataOut == nil` performs a normal NoData-or-In operation and ignores `dataOutLen`.
- With `dataOut != nil`, `ExecStream` sends `OperationRequest` with `PhaseDataOut`,
  `StartData` with `TotalDataLength = dataOutLen`, then 64 KiB chunks with one-chunk
  lookahead: non-final chunks are `Data` packets (type 10) and the final chunk — even
  when it is exactly 64 KiB, or empty for a zero-byte stream — goes in `EndData`
  (type 12).
- Pass `ptpip.UnknownDataLength` (`0xFFFFFFFFFFFFFFFF`) for `dataOutLen` when the
  total byte count is unknown: `StartData` carries the CIPA unknown-length marker and
  the stream ends at `EndData`.
- With a known `dataOutLen`, `ExecStream` returns an error if the reader yields extra
  bytes (never writing more than `dataOutLen` payload bytes) or ends early. After any
  such error — like any post-transmission `Exec` error — discard the connection and
  reconnect rather than reusing a potentially desynchronized socket.

## Main `ptpip` options and methods

- `WithGUID(g GUID)` / `WithFriendlyName(s string)` — initiator identity in `InitCommandRequest` (friendly name max 39 UTF-16 code units). Without `WithGUID` a random GUID is generated per dial; pass a fixed GUID for repeat pairing.
- `WithInitialProbe(bool)` — default `true` (Canon behavior); set `false` for non-probing PTP/IP responders.
- `WithDialTimeout(d)` — max duration of each TCP connect during `Dial` (default 10s).
- `WithIOTimeout(d)` — max idle time on command-socket reads/writes when `ctx` has no earlier deadline (default 20s).
- `WithDialer(fn)` — custom `func(ctx, network, addr) (net.Conn, error)` for tunnels or custom dialing.
- `WithLogger(l *slog.Logger)` — structured logs (default discards all logs).
- `Exec` / `ExecBytes` / `ExecStream`, `Probe(ctx)`, `CancelTransaction(ctx, txID)`, `Events()`, `DroppedEvents()`, `LastTransactionID()`, `SessionID()`, `GUID()`, `Close()`.
