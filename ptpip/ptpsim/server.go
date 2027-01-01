package ptpsim

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sort"
	"time"

	"oddparts.dev/ptpdrop/ptpip/internal/wire"
	"oddparts.dev/ptpdrop/ptpip/ptp"
)

type netConn = net.Conn

// connWriter applies optional byte-drip sizing to every socket write.
type connWriter struct {
	c   net.Conn
	sim *Simulator
}

func (w *connWriter) Write(p []byte) (int, error) {
	d := int(w.sim.DripBytes.Load())
	if d <= 0 || len(p) <= d {
		return w.c.Write(p)
	}
	return w.c.Write(p[:d])
}

var camGUID = [16]byte{0x53, 0x49, 0x4d, 0x43, 0x41, 0x4d, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1}

// Start binds and begins serving on addr, returning the bound address (useful with "127.0.0.1:0").
func (s *Simulator) Start(addr string) (string, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return "", err
	}
	s.startAddr.Store(ln.Addr().String())
	s.setListener(ln)
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.serveLoop(ln)
	}()
	return ln.Addr().String(), nil
}

func (s *Simulator) setListener(ln net.Listener) {
	s.lnsMu.Lock()
	s.curLn = ln
	s.lnsMu.Unlock()
}

// SetOnline simulates turning camera Wi-Fi off (closes listener and active sockets) and back on.
func (s *Simulator) SetOnline(online bool) {
	s.online.Store(online)
	if !online {
		s.lnsMu.Lock()
		if s.curLn != nil {
			_ = s.curLn.Close()
			s.curLn = nil
		}
		s.lnsMu.Unlock()
		s.connsMu.Lock()
		for c := range s.conns {
			_ = c.Close()
		}
		s.connsMu.Unlock()
	}
}

// Close permanently stops the simulator.
func (s *Simulator) Close() error {
	s.closeOnce.Do(func() {
		s.online.Store(false)
		close(s.closed)
		s.lnsMu.Lock()
		if s.curLn != nil {
			_ = s.curLn.Close()
		}
		s.lnsMu.Unlock()
		s.connsMu.Lock()
		for c := range s.conns {
			_ = c.Close()
		}
		s.connsMu.Unlock()
		s.wg.Wait()
	})
	return nil
}

func (s *Simulator) serveLoop(ln net.Listener) {
	cur := ln
	for {
		select {
		case <-s.closed:
			if cur != nil {
				_ = cur.Close()
			}
			return
		default:
		}
		if !s.online.Load() {
			if cur != nil {
				_ = cur.Close()
				cur = nil
			}
			time.Sleep(20 * time.Millisecond)
			continue
		}
		if cur == nil {
			addr := s.startAddr.Load().(string)
			nl, err := net.Listen("tcp", addr)
			if err != nil {
				time.Sleep(30 * time.Millisecond)
				continue
			}
			cur = nl
			s.setListener(cur)
		}
		conn, err := cur.Accept()
		if err != nil {
			_ = cur.Close()
			cur = nil
			continue
		}
		s.trackConn(conn, true)
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			defer s.trackConn(conn, false)
			defer func() { _ = conn.Close() }()
			s.handleConn(conn)
		}()
	}
}

func (s *Simulator) trackConn(c net.Conn, add bool) {
	s.connsMu.Lock()
	defer s.connsMu.Unlock()
	if add {
		s.conns[c] = true
	} else {
		delete(s.conns, c)
	}
}

func (s *Simulator) allowed(g [16]byte) bool {
	if len(s.cfg.AllowedGUIDs) == 0 {
		return true
	}
	for _, ag := range s.cfg.AllowedGUIDs {
		var arr [16]byte
		copy(arr[:], ag[:])
		if arr == g {
			return true
		}
	}
	return false
}

func (s *Simulator) handleConn(nc net.Conn) {
	wc := &connWriter{c: nc, sim: s}
	_ = nc.SetDeadline(time.Now().Add(15 * time.Second))
	pt, body, err := wire.ReadPacket(nc, 0)
	if err != nil {
		return
	}
	_ = nc.SetDeadline(time.Time{})
	switch pt {
	case wire.PktInitCommandRequest:
		if s.busy.Load() {
			_ = wire.WritePacket(wc, wire.PktInitFail, wire.EncodeUint32Body(wire.FailBusy))
			return
		}
		g, _, _, err := wire.DecodeInitCommandRequest(body)
		if err != nil {
			return
		}
		if !s.allowed(g) {
			_ = wire.WritePacket(wc, wire.PktInitFail, wire.EncodeUint32Body(wire.FailRejectedInitiator))
			return
		}
		sid := s.sessionSeq.Add(1)
		if sid == 0 {
			sid = s.sessionSeq.Add(1)
		}
		s.sessionsMu.Lock()
		s.sessions[sid] = &evSession{id: sid}
		s.sessionsMu.Unlock()
		defer func() {
			s.sessionsMu.Lock()
			delete(s.sessions, sid)
			s.sessionsMu.Unlock()
		}()
		ack, err := wire.EncodeInitCommandAck(sid, camGUID, s.cfg.Model, wire.ProtocolVersion1_0)
		if err != nil {
			return
		}
		if err := wire.WritePacket(wc, wire.PktInitCommandAck, ack); err != nil {
			return
		}
		_ = s.commandLoop(nc, wc, sid)
	case wire.PktInitEventRequest:
		connNum, err := wire.DecodeUint32Body(body)
		if err != nil {
			return
		}
		s.sessionsMu.Lock()
		sess := s.sessions[connNum]
		if sess != nil {
			sess.mu.Lock()
			sess.ev = nc
			sess.mu.Unlock()
		}
		s.sessionsMu.Unlock()
		if sess == nil {
			_ = wire.WritePacket(wc, wire.PktInitFail, wire.EncodeUint32Body(wire.FailUnspecified))
			return
		}
		defer func() {
			sess.mu.Lock()
			if sess.ev == nc {
				sess.ev = nil
			}
			sess.mu.Unlock()
		}()
		if err := wire.WritePacket(wc, wire.PktInitEventAck, nil); err != nil {
			return
		}
		s.eventLoop(nc, wc)
	}
}

func (s *Simulator) eventLoop(nc net.Conn, wc io.Writer) {
	for {
		pt, _, err := wire.ReadPacket(nc, 0)
		if err != nil {
			return
		}
		if pt == wire.PktProbeRequest {
			if err := wire.WritePacket(wc, wire.PktProbeResponse, nil); err != nil {
				return
			}
		}
	}
}

// EmitEvent sends an event to every connected event channel.
func (s *Simulator) EmitEvent(code uint16, txID uint32, params ...uint32) {
	s.sessionsMu.Lock()
	list := make([]*evSession, 0, len(s.sessions))
	for _, sess := range s.sessions {
		list = append(list, sess)
	}
	s.sessionsMu.Unlock()
	for _, sess := range list {
		sess.mu.Lock()
		if sess.ev != nil {
			evData := wire.EncodeEvent(code, txID, params)
			_ = wire.WritePacket(sess.ev, wire.PktEvent, evData)
		}
		sess.mu.Unlock()
	}
}

func (s *Simulator) broadcastEvent(code uint16, param uint32) {
	s.EmitEvent(code, 0, param)
}

func respond(w io.Writer, txID uint32, code uint16, rparams []uint32, data []byte) error {
	if data != nil {
		if err := sendDataFrames(w, txID, data); err != nil {
			return err
		}
	}
	return wire.WritePacket(w, wire.PktOperationResponse, wire.EncodeOpResponse(code, txID, rparams))
}

// sendDataFrames writes StartData then one EndData carrying the payload (CIPA DC-X005
// clauses 2.3.10-2.3.11: Data fragmentation is optional and EndData may carry payload).
func sendDataFrames(w io.Writer, txID uint32, data []byte) error {
	if err := wire.WritePacket(w, wire.PktStartData, wire.EncodeStartData(txID, uint64(len(data)))); err != nil {
		return err
	}
	return wire.WritePacket(w, wire.PktEndData, wire.EncodeDataPacket(txID, data))
}

func packU32List(ids []uint32) []byte {
	out := make([]byte, 4+4*len(ids))
	binary.LittleEndian.PutUint32(out[0:4], uint32(len(ids)))
	for i, id := range ids {
		binary.LittleEndian.PutUint32(out[4+i*4:8+i*4], id)
	}
	return out
}

func (s *Simulator) commandLoop(conn net.Conn, wc io.Writer, sid uint32) error {
	sessionOpen := false
	for {
		pt, body, err := wire.ReadPacket(conn, 0)
		if err != nil {
			return err
		}
		if pt == wire.PktProbeRequest {
			_ = wire.WritePacket(wc, wire.PktProbeResponse, nil)
			continue
		}
		// Simulator handles requests serially, so an in-flight response is already sent; ignore late Cancel.
		if pt == wire.PktCancel {
			continue
		}
		if pt != wire.PktOperationRequest {
			return errors.New("unexpected non-operation packet on command channel")
		}
		phase, op, txID, params, err := wire.DecodeOpRequest(body)
		if err != nil {
			return err
		}
		var dataIn []byte
		if phase == wire.PhaseDataOut {
			// Consume every data frame before handling the operation to preserve framing.
			for {
				dpt, db, rerr := wire.ReadPacket(conn, 0)
				if rerr != nil {
					return rerr
				}
				switch dpt {
				case wire.PktStartData:
					if _, _, rerr = wire.DecodeStartData(db); rerr != nil {
						return rerr
					}
				case wire.PktData, wire.PktEndData:
					_, payload, derr := wire.DecodeDataPacket(db)
					if derr != nil {
						return derr
					}
					dataIn = append(dataIn, payload...)
					if dpt == wire.PktEndData {
						goto dataRead
					}
				}
			}
		}
	dataRead:

		if s.OnOp != nil {
			code, drop := s.OnOp(op, params)
			if drop {
				return errors.New("dropped by OnOp hook")
			}
			if code != 0 {
				if err := wire.WritePacket(wc, wire.PktOperationResponse, wire.EncodeOpResponse(code, txID, nil)); err != nil {
					return err
				}
				continue
			}
		}

		s.mu.RLock()
		hook := s.onOpData
		s.mu.RUnlock()
		if hook != nil {
			result := hook(op, append([]uint32(nil), params...), append([]byte(nil), dataIn...))
			if result.Handled {
				if result.Code == 0 {
					result.Code = ptp.RespOK
				}
				if err := respond(wc, txID, result.Code, result.RParams, result.Data); err != nil {
					return err
				}
				continue
			}
		}

		switch op {
		case ptp.OpGetDeviceInfo:
			if err := respond(wc, txID, ptp.RespOK, nil, ptp.MarshalDeviceInfo(s.deviceInfo())); err != nil {
				return err
			}
		case ptp.OpOpenSession:
			sessionOpen = true
			if err := respond(wc, txID, ptp.RespOK, nil, nil); err != nil {
				return err
			}
		case ptp.OpCloseSession:
			sessionOpen = false
			if err := respond(wc, txID, ptp.RespOK, nil, nil); err != nil {
				return err
			}
		default:
			if !sessionOpen {
				if err := wire.WritePacket(wc, wire.PktOperationResponse, wire.EncodeOpResponse(ptp.RespSessionNotOpen, txID, nil)); err != nil {
					return err
				}
				continue
			}
			if err := s.handleObjectOp(conn, wc, op, txID, params, dataIn); err != nil {
				return err
			}
		}
	}
}

func (s *Simulator) handleObjectOp(conn net.Conn, wc io.Writer, op uint16, txID uint32, params []uint32, dataIn []byte) error {
	if handled, code, data := s.handleCanonOp(op, params, dataIn); handled {
		return respond(wc, txID, code, nil, data)
	}
	paramAt := func(i int) uint32 {
		if i < len(params) {
			return params[i]
		}
		return 0
	}
	switch op {
	case ptp.OpGetStorageInfo:
		return respond(wc, txID, ptp.RespOK, nil, ptp.MarshalStorageInfo(&ptp.StorageInfo{
			StorageType: 3, FileSystemType: 2, AccessCapability: 0,
			MaxCapacityBytes: 64 << 30, FreeSpaceBytes: 32 << 30, FreeSpaceInImages: 10000,
		}))
	case ptp.OpGetNumObjects:
		storageID, format, parent := paramAt(0), uint32(0), uint32(0)
		if len(params) >= 3 {
			format, parent = params[1], params[2]
		}
		s.mu.RLock()
		cnt := len(s.handlesLocked(storageID, format, parent))
		s.mu.RUnlock()
		return respond(wc, txID, ptp.RespOK, []uint32{uint32(cnt)}, nil)
	case ptp.OpGetStorageIDs:
		if !s.cardPresent.Load() {
			return wire.WritePacket(wc, wire.PktOperationResponse, wire.EncodeOpResponse(ptp.RespStoreNotAvailable, txID, nil))
		}
		return respond(wc, txID, ptp.RespOK, nil, packU32List([]uint32{0x00010001}))
	case ptp.OpGetObjectHandles:
		if !s.cardPresent.Load() {
			return wire.WritePacket(wc, wire.PktOperationResponse, wire.EncodeOpResponse(ptp.RespStoreNotAvailable, txID, nil))
		}
		s.mu.RLock()
		ids := s.handlesLocked(paramAt(0), paramAt(1), paramAt(2))
		s.mu.RUnlock()
		return respond(wc, txID, ptp.RespOK, nil, packU32List(ids))
	case ptp.OpGetThumb:
		h := paramAt(0)
		s.mu.RLock()
		thumb, ok := s.thumbs[h]
		thumb = append([]byte(nil), thumb...)
		s.mu.RUnlock()
		if !ok {
			return wire.WritePacket(wc, wire.PktOperationResponse, wire.EncodeOpResponse(ptp.RespNoThumbnailPresent, txID, nil))
		}
		return respond(wc, txID, ptp.RespOK, nil, thumb)
	case ptp.OpDeleteObject:
		h := paramAt(0)
		s.mu.Lock()
		n, ok := s.byHandle[h]
		if ok && n.prot != ptp.ProtectionNone {
			s.mu.Unlock()
			return wire.WritePacket(wc, wire.PktOperationResponse, wire.EncodeOpResponse(ptp.RespObjectWriteProtected, txID, nil))
		}
		if ok {
			delete(s.byHandle, h)
			delete(s.nodes, n.path)
			delete(s.thumbs, h)
		}
		s.mu.Unlock()
		if !ok {
			return wire.WritePacket(wc, wire.PktOperationResponse, wire.EncodeOpResponse(ptp.RespInvalidObjectHandle, txID, nil))
		}
		return respond(wc, txID, ptp.RespOK, nil, nil)
	case ptp.OpSetObjectProtection:
		s.mu.Lock()
		n, ok := s.byHandle[paramAt(0)]
		if ok {
			n.prot = uint16(paramAt(1))
		}
		s.mu.Unlock()
		if !ok {
			return wire.WritePacket(wc, wire.PktOperationResponse, wire.EncodeOpResponse(ptp.RespInvalidObjectHandle, txID, nil))
		}
		return respond(wc, txID, ptp.RespOK, nil, nil)
	case ptp.OpSendObjectInfo:
		info, err := ptp.ParseObjectInfo(dataIn)
		if err != nil {
			return wire.WritePacket(wc, wire.PktOperationResponse, wire.EncodeOpResponse(ptp.RespInvalidObjectFormatCode, txID, nil))
		}
		name := info.Filename
		if name == "" {
			name = "UPLOAD.BIN"
		}
		s.mu.Lock()
		h := s.uniqueHandleLocked(handleForPath("upload:"+name), name)
		if _, exists := s.byHandle[h]; exists {
			h++
		}
		n := &node{handle: h, path: name, name: name, size: info.Size, mtime: time.Now(), prot: info.ProtectionStatus}
		s.nodes[n.path] = n
		s.byHandle[h] = n
		s.pendingInfo = info
		s.pendingH = h
		s.mu.Unlock()
		return respond(wc, txID, ptp.RespOK, []uint32{0x00010001, info.Parent, h}, nil)
	case ptp.OpSendObject:
		s.mu.Lock()
		h := s.pendingH
		n, ok := s.byHandle[h]
		if ok {
			n.data = append([]byte(nil), dataIn...)
			n.hasData = true
			n.size = uint64(len(dataIn))
		}
		s.pendingH = 0
		s.pendingInfo = nil
		s.mu.Unlock()
		if !ok {
			return wire.WritePacket(wc, wire.PktOperationResponse, wire.EncodeOpResponse(ptp.RespNoValidObjectInfo, txID, nil))
		}
		return respond(wc, txID, ptp.RespOK, nil, nil)
	case ptp.OpInitiateCapture:
		s.mu.Lock()
		name := "CAPTURE.JPG"
		for i := 1; ; i++ {
			candidate := name
			if i > 1 {
				candidate = fmt.Sprintf("CAPTURE_%03d.JPG", i)
			}
			if _, exists := s.nodes[candidate]; !exists {
				name = candidate
				break
			}
		}
		h := s.addFileLocked(name, []byte{}, nil, time.Now(), 0)
		s.mu.Unlock()
		return respond(wc, txID, ptp.RespOK, []uint32{h}, nil)
	case ptp.OpGetDevicePropDesc, ptp.OpGetDevicePropValue:
		code := uint16(paramAt(0))
		s.mu.RLock()
		var value []byte
		var ok bool
		if op == ptp.OpGetDevicePropDesc {
			value, ok = s.propDescs[code]
		} else {
			value, ok = s.props[code]
		}
		value = append([]byte(nil), value...)
		s.mu.RUnlock()
		if !ok {
			return wire.WritePacket(wc, wire.PktOperationResponse, wire.EncodeOpResponse(ptp.RespDevicePropNotSupported, txID, nil))
		}
		return respond(wc, txID, ptp.RespOK, nil, value)
	case ptp.OpSetDevicePropValue:
		code := uint16(paramAt(0))
		s.mu.Lock()
		_, knownValue := s.props[code]
		_, knownDesc := s.propDescs[code]
		if knownValue || knownDesc {
			s.props[code] = append([]byte(nil), dataIn...)
		}
		s.mu.Unlock()
		if !knownValue && !knownDesc {
			return wire.WritePacket(wc, wire.PktOperationResponse, wire.EncodeOpResponse(ptp.RespDevicePropNotSupported, txID, nil))
		}
		return respond(wc, txID, ptp.RespOK, nil, nil)
	case ptp.OpGetObjectInfo:
		h := paramAt(0)
		s.mu.RLock()
		n, ok := s.byHandle[h]
		var infoData []byte
		if ok {
			infoData = ptp.MarshalObjectInfo(s.objectInfoLocked(n))
		}
		s.mu.RUnlock()
		if !ok {
			return wire.WritePacket(wc, wire.PktOperationResponse, wire.EncodeOpResponse(ptp.RespInvalidObjectHandle, txID, nil))
		}
		return respond(wc, txID, ptp.RespOK, nil, infoData)
	case opEOSGetObjectInfoEx:
		if !s.cfg.BatchInfoSupport {
			return wire.WritePacket(wc, wire.PktOperationResponse, wire.EncodeOpResponse(ptp.RespOperationNotSupported, txID, nil))
		}
		if code := s.batchFail.Load(); code != 0 {
			return wire.WritePacket(wc, wire.PktOperationResponse, wire.EncodeOpResponse(uint16(code), txID, nil))
		}
		storageID, parent, maxBytes := paramAt(0), paramAt(1), paramAt(2)
		if maxBytes < 56 {
			return wire.WritePacket(wc, wire.PktOperationResponse, wire.EncodeOpResponse(ptp.RespGeneralError, txID, nil))
		}
		s.mu.RLock()
		nodes := make([]*node, 0)
		for _, n := range s.nodes {
			if storageID != 0xFFFFFFFF && storageID != 0x00010001 {
				continue
			}
			if parent == 0xFFFFFFFF {
				if n.parentH == 0 {
					nodes = append(nodes, n)
				}
			} else if n.parentH == parent {
				nodes = append(nodes, n)
			}
		}
		sort.Slice(nodes, func(i, j int) bool { return nodes[i].handle < nodes[j].handle })
		out := make([]byte, 4, 4+56*len(nodes))
		binary.LittleEndian.PutUint32(out[0:4], uint32(len(nodes)))
		for _, n := range nodes {
			info := s.objectInfoLocked(n)
			rec := make([]byte, 56)
			binary.LittleEndian.PutUint32(rec[0:4], 56)
			binary.LittleEndian.PutUint32(rec[4:8], n.handle)
			binary.LittleEndian.PutUint32(rec[8:12], info.StorageID)
			binary.LittleEndian.PutUint16(rec[12:14], info.Format)
			binary.LittleEndian.PutUint16(rec[14:16], info.ProtectionStatus)
			if info.ProtectionStatus != 0 {
				rec[20] = 1
			}
			binary.LittleEndian.PutUint32(rec[24:28], uint32(info.Size))
			copy(rec[36:52], info.Filename)
			binary.LittleEndian.PutUint32(rec[52:56], uint32(n.mtime.Unix()))
			out = append(out, rec...)
		}
		s.mu.RUnlock()
		return respond(wc, txID, ptp.RespOK, nil, out)
	case ptp.OpGetTransferList:
		if !s.cfg.TransferListSupport {
			return wire.WritePacket(wc, wire.PktOperationResponse, wire.EncodeOpResponse(ptp.RespOperationNotSupported, txID, nil))
		}
		s.mu.RLock()
		ids := []uint32{}
		for h := range s.transferSet {
			if _, ok := s.byHandle[h]; ok {
				ids = append(ids, h)
			}
		}
		s.mu.RUnlock()
		return respond(wc, txID, ptp.RespOK, nil, packU32List(ids))
	case ptp.OpGetPartialObject, ptp.OpGetObject:
		h := paramAt(0)
		s.mu.RLock()
		n, ok := s.byHandle[h]
		var data []byte
		if ok && !n.folder {
			var berr error
			data, berr = s.fileBytes(n)
			if berr != nil {
				ok = false
			}
		}
		s.mu.RUnlock()
		if !ok {
			return wire.WritePacket(wc, wire.PktOperationResponse, wire.EncodeOpResponse(ptp.RespInvalidObjectHandle, txID, nil))
		}
		payload := data
		if op == ptp.OpGetPartialObject {
			off := uint64(paramAt(1))
			want := uint64(paramAt(2))
			if off >= uint64(len(data)) {
				payload = []byte{}
			} else {
				end := min(off+want, uint64(len(data)))
				payload = data[off:end]
			}
			if s.dropNextBytes.Load() >= 0 {
				target := s.dropOffset.Load()
				if target != 0xFFFFFFFF && target != paramAt(1) {
					return respond(wc, txID, ptp.RespOK, nil, payload)
				}
				s.dropOffset.Store(0xFFFFFFFF)
			}
		}
		return s.sendTransfer(conn, wc, txID, payload)
	case ptp.OpResetDevicePropValue:
		code := uint16(paramAt(0))
		s.mu.RLock()
		_, ok := s.props[code]
		s.mu.RUnlock()
		if !ok && paramAt(0) != ptp.ResetAllDeviceProps {
			return wire.WritePacket(wc, wire.PktOperationResponse, wire.EncodeOpResponse(ptp.RespDevicePropNotSupported, txID, nil))
		}
		return respond(wc, txID, ptp.RespOK, nil, nil)
	case 0x9114, 0x9115:
		return respond(wc, txID, ptp.RespOK, nil, nil)
	default:
		return wire.WritePacket(wc, wire.PktOperationResponse, wire.EncodeOpResponse(ptp.RespOperationNotSupported, txID, nil))
	}
}

func (s *Simulator) sendTransfer(conn net.Conn, wc io.Writer, txID uint32, data []byte) error {
	dropAfter := s.dropNextBytes.Swap(-1)
	if dropAfter >= 0 {
		if err := wire.WritePacket(wc, wire.PktStartData, wire.EncodeStartData(txID, uint64(len(data)))); err != nil {
			return err
		}
		const piece = 64 * 1024
		sent := int64(0)
		for sent < dropAfter && int(sent) < len(data) {
			end := sent + int64(piece)
			rem := dropAfter - sent
			if end-sent > rem {
				end = sent + rem
			}
			if end > int64(len(data)) {
				end = int64(len(data))
			}
			if err := wire.WritePacket(wc, wire.PktData, wire.EncodeDataPacket(txID, data[sent:end])); err != nil {
				return err
			}
			sent = end
		}
		_ = conn.Close()
		return errors.New("dropped mid-transfer")
	}
	if s.dropBeforeResp.Swap(false) {
		if err := sendDataFrames(wc, txID, data); err != nil {
			return err
		}
		_ = conn.Close()
		return errors.New("dropped before operation response")
	}
	return respond(wc, txID, ptp.RespOK, nil, data)
}
