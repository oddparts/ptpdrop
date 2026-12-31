package ptpsim_test

import (
	"bytes"
	"context"
	"testing"
	"time"

	"oddparts.dev/ptpdrop/ptpip"
	"oddparts.dev/ptpdrop/ptpip/canon"
	"oddparts.dev/ptpdrop/ptpip/ptp"
	"oddparts.dev/ptpdrop/ptpip/ptpsim"
)

func TestOpHookAndEvents(t *testing.T) {
	sim := ptpsim.New(ptpsim.Config{})
	addr, err := sim.Start("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer sim.Close()
	sim.SetOnOpData(func(op uint16, params []uint32, data []byte) ptpsim.OpResult {
		if op != 0x90c0 || len(params) != 1 || !bytes.Equal(data, []byte("in")) {
			return ptpsim.OpResult{}
		}
		return ptpsim.OpResult{Handled: true, Code: 0x2017, Data: []byte("out"), RParams: []uint32{params[0] + 1}}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := ptpip.Dial(ctx, addr, ptpip.WithGUID(canon.DefaultGUID))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	cli := ptp.NewClient(conn)
	if err := canon.OpenSession(ctx, cli, canon.SessionOpts{}); err != nil {
		t.Fatal(err)
	}
	data, params, err := cli.Execute(ctx, 0x90c0, []uint32{9}, []byte("in"))
	if !ptpip.IsResponseCode(err, 0x2017) || !bytes.Equal(data, []byte("out")) {
		t.Fatalf("hook result data=%q params=%v err=%v", data, params, err)
	}
	sim.EmitEvent(0x4002, 123, 1, 2, 3)
	select {
	case event := <-conn.Events():
		if event.Code != 0x4002 || event.TransactionID != 123 || len(event.Params) != 3 {
			t.Fatalf("unexpected event: %+v", event)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}
