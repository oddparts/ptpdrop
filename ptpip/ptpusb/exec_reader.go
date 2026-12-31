package ptpusb

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"

	"oddparts.dev/ptpdrop/ptpip"
)

// ExecReader streams a sized USB data-out container using bounded memory.
func (c *Conn) ExecReader(ctx context.Context, op uint16, params []uint32, r io.Reader, size uint64) ([]uint32, error) {
	if len(params) > MaxParams {
		return nil, fmt.Errorf("ptpusb: too many parameters: %d", len(params))
	}
	if size > math.MaxUint32-HeaderLen {
		return nil, fmt.Errorf("ptpusb: upload exceeds USB container limit: %d", size)
	}
	if r == nil {
		return nil, errors.New("ptpusb: nil upload reader")
	}
	c.cmdMu.Lock()
	defer c.cmdMu.Unlock()
	if c.closedFl.Load() || c.brokenFl.Load() {
		return nil, errors.New("ptpusb: transport closed or broken")
	}
	opctx, cancel := c.opContext(ctx)
	defer cancel()
	tx := c.nextTxID()
	c.lastTxID.Store(tx)
	cmd, _ := encodeCommand(op, tx, params)
	if err := c.writePhase(opctx, cmd); err != nil {
		return nil, c.failOp(tx, ctx, fmt.Errorf("ptpusb: writing command block: %w", err))
	}
	header := make([]byte, HeaderLen)
	binary.LittleEndian.PutUint32(header[:4], uint32(size+HeaderLen))
	binary.LittleEndian.PutUint16(header[4:6], TypeData)
	binary.LittleEndian.PutUint16(header[6:8], op)
	binary.LittleEndian.PutUint32(header[8:12], tx)
	mp := c.cfg.maxPacket
	buf := make([]byte, max(64<<10, mp)+mp)
	copy(buf, header)
	pending := HeaderLen
	left := size
	write := func(p []byte) error {
		for len(p) > 0 {
			n, err := c.dev.BulkOut(opctx, p)
			if err != nil {
				return err
			}
			if n <= 0 {
				return io.ErrShortWrite
			}
			p = p[n:]
		}
		return nil
	}
	for left > 0 {
		nwant := min(uint64(len(buf)-pending), left)
		n, err := io.ReadFull(r, buf[pending:pending+int(nwant)])
		pending += n
		left -= uint64(n)
		if err != nil {
			return nil, c.failOp(tx, ctx, fmt.Errorf("ptpusb: upload reader truncated; reopen transport: %w", err))
		}
		for pending >= mp {
			if err := write(buf[:mp]); err != nil {
				return nil, c.failOp(tx, ctx, fmt.Errorf("ptpusb: writing upload payload: %w", err))
			}
			copy(buf, buf[mp:pending])
			pending -= mp
		}
	}
	if pending > 0 {
		if err := write(buf[:pending]); err != nil {
			return nil, c.failOp(tx, ctx, fmt.Errorf("ptpusb: writing final payload: %w", err))
		}
	}
	if (size+HeaderLen)%uint64(mp) == 0 {
		if _, err := c.dev.BulkOut(opctx, []byte{}); err != nil {
			return nil, c.failOp(tx, ctx, fmt.Errorf("ptpusb: writing ZLP: %w", err))
		}
	}
	stream := &bulkStream{c: c}
	for {
		hdr := make([]byte, HeaderLen)
		if err := c.readExactInto(opctx, stream, hdr); err != nil {
			return nil, c.failOp(tx, ctx, fmt.Errorf("ptpusb: reading response: %w", err))
		}
		length, typ, code, rtx, err := decodeHeader(hdr)
		if err != nil || length > c.cfg.maxContainer {
			return nil, c.failOp(tx, ctx, &ptpip.ProtocolError{Msg: "invalid upload response header"})
		}
		if rtx != tx {
			return nil, c.failOp(tx, ctx, &ptpip.ProtocolError{Msg: "upload response transaction mismatch"})
		}
		bodyLen := length - HeaderLen
		if typ == TypeData {
			if code != op {
				return nil, c.failOp(tx, ctx, &ptpip.ProtocolError{Msg: "unexpected upload data response"})
			}
			if _, err := stream.readBytes(opctx, bodyLen, io.Discard); err != nil {
				return nil, c.failOp(tx, ctx, err)
			}
			continue
		}
		if typ != TypeResponse || bodyLen%4 != 0 || bodyLen/4 > MaxParams {
			return nil, c.failOp(tx, ctx, &ptpip.ProtocolError{Msg: "invalid upload response container"})
		}
		body := make([]byte, bodyLen)
		if err := c.readExactInto(opctx, stream, body); err != nil {
			return nil, c.failOp(tx, ctx, err)
		}
		if stream.remainingBuffered() != 0 {
			return nil, c.failOp(tx, ctx, &ptpip.ProtocolError{Msg: "trailing upload response bytes"})
		}
		out := make([]uint32, bodyLen/4)
		for i := range out {
			out[i] = binary.LittleEndian.Uint32(body[i*4:])
		}
		if code != responseOK {
			return nil, &ptpip.ResponseError{Op: op, Code: code, Params: out}
		}
		return out, nil
	}
}
