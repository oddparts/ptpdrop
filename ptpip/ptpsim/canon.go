package ptpsim

import (
	"encoding/binary"

	"oddparts.dev/ptpdrop/ptpip/ptp"
)

// CanonEventOptions configures the opt-in EOS GetEvent queue.
type CanonEventOptions struct {
	AddObjectEvents bool
	VcamTrailer     bool
}

// CanonRemoteState is a snapshot of opt-in EOS remote control operations.
type CanonRemoteState struct {
	Pressed        bool
	ReleaseMode    uint32
	PressCount     uint64
	ReleaseCount   uint64
	BulbActive     bool
	BulbStartCount uint64
	BulbEndCount   uint64
	LastDriveStep  uint32
	DriveCount     uint64
	KeepOnCount    uint64
}

const (
	opEOSSetDevicePropValue uint16 = 0x9110
	opEOSGetEvent           uint16 = 0x9116
	opEOSKeepDeviceOn       uint16 = 0x911D
	opEOSBulbStart          uint16 = 0x9125
	opEOSBulbEnd            uint16 = 0x9126
	opEOSRemoteReleaseOn    uint16 = 0x9128
	opEOSRemoteReleaseOff   uint16 = 0x9129
	opEOSGetViewFinderData  uint16 = 0x9153
	opEOSDriveLens          uint16 = 0x9155
	respCanonNotReady       uint16 = 0xA102
	eventEOSObjectAddedEx   uint32 = 0xC181
)

// EnableCanonEvents enables GetEvent; each poll drains queued records once.
func (s *Simulator) EnableCanonEvents(opts CanonEventOptions) *Simulator {
	s.mu.Lock()
	s.canonEvents = true
	s.canonEventOptions = opts
	s.mu.Unlock()
	return s
}

// EmitEOSGetEvent queues one vendor record when Canon events are enabled.
func (s *Simulator) EmitEOSGetEvent(eventType uint32, words ...uint32) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.canonEvents {
		s.canonQueue = append(s.canonQueue, canonEventRecord(eventType, words...))
	}
}

func canonEventRecord(eventType uint32, words ...uint32) []byte {
	record := make([]byte, 8+4*len(words))
	binary.LittleEndian.PutUint32(record, uint32(len(record)))
	binary.LittleEndian.PutUint32(record[4:], eventType)
	for i, word := range words {
		binary.LittleEndian.PutUint32(record[8+4*i:], word)
	}
	return record
}

func (s *Simulator) queueObjectAddedLocked(handle uint32) {
	if s.canonEvents && s.canonEventOptions.AddObjectEvents {
		s.canonQueue = append(s.canonQueue, canonEventRecord(eventEOSObjectAddedEx, handle))
	}
}

// SetViewFinderJPEG enables frame and vendor property operations with a copied JPEG.
// An empty JPEG disables both; warmupPolls counts initial 0xA102 responses.
func (s *Simulator) SetViewFinderJPEG(jpeg []byte, warmupPolls int) *Simulator {
	s.mu.Lock()
	s.viewFinderJPEG = append([]byte(nil), jpeg...)
	s.viewFinderWarmup = max(0, warmupPolls)
	s.mu.Unlock()
	return s
}

// EnableCanonRemote enables remote, bulb, lens and keep-on state tracking.
func (s *Simulator) EnableCanonRemote() *Simulator {
	s.mu.Lock()
	s.canonRemote = true
	s.mu.Unlock()
	return s
}

// CanonRemoteState returns an independently copied, mutex-protected snapshot.
func (s *Simulator) CanonRemoteState() CanonRemoteState {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.canonRemoteState
}

// handleCanonOp changes state under s.mu; the caller sends the response after unlocking.
func (s *Simulator) handleCanonOp(op uint16, params []uint32, dataIn []byte) (bool, uint16, []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch op {
	case opEOSGetEvent:
		if !s.canonEvents {
			return false, 0, nil
		}
		length := 8
		for _, rec := range s.canonQueue {
			length += len(rec)
		}
		if s.canonEventOptions.VcamTrailer {
			length += 4
		}
		out := make([]byte, 0, length)
		for _, rec := range s.canonQueue {
			out = append(out, rec...)
		}
		s.canonQueue = nil
		out = append(out, canonEventRecord(0)...)
		if s.canonEventOptions.VcamTrailer {
			out = append(out, 0, 0, 0, 0)
		}
		return true, ptp.RespOK, out
	case opEOSGetViewFinderData:
		if len(s.viewFinderJPEG) == 0 {
			return false, 0, nil
		}
		if s.viewFinderWarmup > 0 {
			s.viewFinderWarmup--
			return true, respCanonNotReady, nil
		}
		out := make([]byte, 8+len(s.viewFinderJPEG))
		binary.LittleEndian.PutUint32(out, uint32(len(out)))
		binary.LittleEndian.PutUint32(out[4:], 1)
		copy(out[8:], s.viewFinderJPEG)
		return true, ptp.RespOK, out
	case opEOSSetDevicePropValue:
		if len(s.viewFinderJPEG) == 0 {
			return false, 0, nil
		}
		if len(dataIn) != 12 || binary.LittleEndian.Uint32(dataIn) != 12 || binary.LittleEndian.Uint32(dataIn[4:]) > 0xffff {
			return true, ptp.RespGeneralError, nil
		}
		code := uint16(binary.LittleEndian.Uint32(dataIn[4:]))
		s.props[code] = append([]byte(nil), dataIn[8:12]...)
		return true, ptp.RespOK, nil
	case opEOSRemoteReleaseOn, opEOSRemoteReleaseOff, opEOSBulbStart, opEOSBulbEnd, opEOSDriveLens, opEOSKeepDeviceOn:
		if !s.canonRemote {
			return false, 0, nil
		}
		state := &s.canonRemoteState
		switch op {
		case opEOSRemoteReleaseOn:
			if len(params) < 2 || params[1] != 0 {
				return true, ptp.RespGeneralError, nil
			}
			state.Pressed, state.ReleaseMode = true, params[0]
			state.PressCount++
		case opEOSRemoteReleaseOff:
			if len(params) < 1 {
				return true, ptp.RespGeneralError, nil
			}
			if state.ReleaseMode == params[0] {
				state.Pressed = false
			}
			state.ReleaseCount++
		case opEOSBulbStart:
			state.BulbActive = true
			state.BulbStartCount++
		case opEOSBulbEnd:
			state.BulbActive = false
			state.BulbEndCount++
		case opEOSDriveLens:
			if len(params) < 1 {
				return true, ptp.RespGeneralError, nil
			}
			state.LastDriveStep = params[0]
			state.DriveCount++
		case opEOSKeepDeviceOn:
			state.KeepOnCount++
		}
		return true, ptp.RespOK, nil
	default:
		return false, 0, nil
	}
}
