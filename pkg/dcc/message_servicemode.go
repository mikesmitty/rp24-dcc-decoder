package dcc

// Writing 8 to CV8, the read-only manufacturer ID, is a factory reset (RCN-225). Only a
// service mode byte write triggers it, so a stray write on the main (a single operations
// mode packet, a broadcast or an XPOM write) can't wipe the decoder. Any other CV8 write is
// refused like a write to any read-only CV
const (
	factoryResetCV    = 8
	factoryResetValue = 8
)

// serviceModePacket handles a service mode instruction. Entering and leaving service
// mode is handled by Decoder.trackServiceMode before we get here
func (m *Message) serviceModePacket(b []byte) bool {
	ack := false

	// Direct CV Addressing commands
	// 0111CCAA AAAAAAAA DDDDDDDD EEEEEEEE
	if b[0]&0b11110000 == 0b01110000 {
		if isFactoryReset(b) {
			return m.decoder.factoryReset()
		}
		// CV access/programming command
		ack = m.cvCommand(m.cv.IndexPage(), b)
	}

	return ack
}

// isFactoryReset checks for a direct mode write byte of 8 to CV8: 0111-1100 0000-0111 0000-1000
func isFactoryReset(b []byte) bool {
	return len(b) >= 3 && b[0]&0b00001111 == 0b1100 && b[1] == factoryResetCV-1 && b[2] == factoryResetValue
}

func (m *Message) cvCommand(index uint16, b []byte) bool {
	// CV programming command format
	// C = command type, A = address, D = data
	// C: 01 = verify, 11 = write byte
	// xxxxCCAA AAAAAAAA DDDDDDDD
	//
	// C: 10 = bit manipulation
	// F: 0 = verify, 1 = write
	// D: bit value
	// B: bit position
	// xxxxCCAA AAAAAAAA 111FDBBB

	op := (b[0] >> 2) & 0b11                         // CC
	cvNum := uint16(b[0]&0b11)<<8 | uint16(b[1]) + 1 // AA AAAAAAAA (n-1, CV1 = 0)
	data := b[2]                                     // DDDDDDDD

	ack := false
	switch op {
	case 0b01:
		// Verify byte
		if v, ok := m.cv.IndexedCVOk(index, cvNum); ok && v == data {
			ack = true
		}
	case 0b10:
		// Bit manipulation (write/verify bit)
		ack = m.bitCommand(index, cvNum, data)
	case 0b11:
		// Write byte
		if ok := m.cv.IndexedSetSync(index, cvNum, data); ok {
			ack = true
		} else {
			println("CV write error")
		}
	}
	return ack
}

// bitCommand verifies or writes a single bit of a CV. data is 111K-DBBB, as in the long
// form and XPOM CV access commands: K = 1 writes, K = 0 verifies, D is the bit's value
// and BBB its position
func (m *Message) bitCommand(index, cvNum uint16, data uint8) bool {
	if data&0b11100000 != 0b11100000 {
		// Invalid command
		return false
	}
	pos := data & 0b111
	bit := (data >> 3) & 1
	v, ok := m.cv.IndexedCVOk(index, cvNum)
	if !ok {
		println("CV not found")
		return false
	}

	if data&0b10000 == 0 {
		// Verify
		return (v>>pos)&1 == bit
	}
	// Write
	if !m.cv.IndexedSetSync(index, cvNum, (v&^(1<<pos))|(bit<<pos)) {
		println("CV write error")
		return false
	}
	return true
}
