package dcc

import (
	"bytes"
	"errors"
	"time"

	"github.com/mikesmitty/rp24-dcc-decoder/internal/shared"
	"github.com/mikesmitty/rp24-dcc-decoder/pkg/cv"
	"github.com/mikesmitty/rp24-dcc-decoder/pkg/hal"
	"github.com/mikesmitty/rp24-dcc-decoder/pkg/motor"
	"github.com/mikesmitty/rp24-dcc-decoder/pkg/ringbuffer"
)

//go:generate pioasm -o go dcc.pio dcc_pio.go

type Decoder struct {
	cv    cv.Handler
	hw    *hal.HAL
	motor *motor.Motor

	sm     shared.StateMachine
	offset uint8
	buf    *ringbuffer.RingBuffer[uint32]

	address               []byte
	consistAddress        []byte
	Snoop                 bool
	checksumErrorCount    uint32
	emergencyStopReported bool

	capPin     shared.Pin
	outputPins []shared.Pin
	rcTxPin    shared.Pin
	rcTxQueued bool

	// Service mode state per S-9.2.3
	opMode        opMode
	lastSvcTime   time.Time // Last valid reset or service mode instruction packet
	lastSvcPacket []byte    // Last service mode instruction packet, ignored after leaving service mode
	svcModeReady  bool      // The last valid packet was a reset, a service mode packet now enters service mode

	outputCallbacks map[uint16][]shared.OutputCallback
	outputMapsFwd   map[uint16]uint16
	outputMapsRev   map[uint16]uint16

	consistFuncMask [3]uint8

	lastDirection motor.Direction
}

func NewDecoder(cvHandler cv.Handler, m *motor.Motor, pioNum int, hw *hal.HAL, outputs []shared.Pin) (*Decoder, error) {
	d := &Decoder{
		address:         make([]byte, 0, 2),
		buf:             ringbuffer.NewRingBuffer[uint32](),
		capPin:          hw.Pin("capCharge"),
		consistAddress:  make([]byte, 0, 2),
		cv:              cvHandler,
		hw:              hw,
		motor:           m,
		outputCallbacks: make(map[uint16][]shared.OutputCallback, 12),
		outputMapsFwd:   make(map[uint16]uint16, 12),
		outputMapsRev:   make(map[uint16]uint16, 12),
		outputPins:      outputs,
		rcTxPin:         hw.Pin("railcom"),
	}

	err := d.initPIO(pioNum, hw.Pin("dcc"))
	if err != nil {
		return nil, err
	}

	d.RegisterCallbacks()

	return d, nil
}

// Set the address of the DCC reader
func (d *Decoder) SetAddress(addr uint16) error {
	if addr > 127 {
		if ok := d.cv.SetSync(17, 0xC0|byte(addr>>8)); !ok {
			return errors.New("failed to set extended address MSB")
		}
		if ok := d.cv.SetSync(18, byte(addr)); !ok {
			return errors.New("failed to set extended address LSB")
		}
	} else {
		if ok := d.cv.SetSync(1, byte(addr)); !ok {
			return errors.New("failed to set short address")
		}
	}
	return nil
}

// Enable or disable the DCC reader
func (d *Decoder) Enable(enabled bool) {
	d.sm.SetEnabled(enabled)
}

func (d *Decoder) OpMode() opMode {
	return d.opMode
}

// trackServiceMode applies the S-9.2.3 service mode entry and exit rules to a valid packet
// (checksum included) before any address filtering, as they depend on every packet on the
// track. It returns service if the packet is a service mode instruction to act on, and
// drop if the packet must be ignored entirely.
//
//   - A service mode instruction packet (first byte 112-127) immediately preceded by a
//     reset packet enters service mode. Otherwise it's an operations mode packet for one
//     of the short addresses 112-127.
//   - Service mode is left, without entering operations mode, on any non-service-mode
//     instruction packet or 20ms after the last valid reset or service mode instruction.
//   - After that, operations mode is only re-entered on a valid operations mode packet
//     that isn't identical to the last service mode packet.
func (d *Decoder) trackServiceMode(b []byte, now time.Time) (service, drop bool) {
	if d.opMode == ServiceMode && now.Sub(d.lastSvcTime) > svcModeTimeout {
		d.opMode = UndefinedMode
	}
	resetPreceded := d.svcModeReady && now.Sub(d.lastSvcTime) <= svcModeTimeout
	d.svcModeReady = false

	switch {
	case isResetPacket(b):
		// Arms service mode entry for the next packet, and keeps service mode alive.
		// It's only executed as a decoder reset while in operations mode
		d.svcModeReady = true
		d.lastSvcTime = now
		if d.opMode == ServiceMode {
			return false, true
		}

	case len(b) > 0 && b[0] >= 112 && b[0] <= 127 && (d.opMode == ServiceMode || resetPreceded):
		d.opMode = ServiceMode
		d.lastSvcTime = now
		d.lastSvcPacket = append(d.lastSvcPacket[:0], b...)
		return true, false

	case d.opMode == ServiceMode:
		// Non-service-mode instruction packet, leave service mode but don't act on it
		d.opMode = UndefinedMode
		return false, true

	case d.opMode == UndefinedMode && bytes.Equal(b, d.lastSvcPacket):
		// A repeat of the service mode packet isn't an operations mode packet
		return false, true
	}

	d.opMode = OperationsMode
	return false, false
}

// isResetPacket checks for the Digital Decoder Reset packet, 00000000 00000000 00000000
func isResetPacket(b []byte) bool {
	return len(b) == 3 && b[0] == 0 && b[1] == 0 && b[2] == 0
}

func (d *Decoder) Reset() {
	// TODO: Implement reset packet handling
	/* When a Digital Decoder receives a Digital Decoder Reset Packet, it shall erase all
	volatile memory (including any speed and direction data), and return to its normal
	power-up state. If the Digital Decoder is operating a locomotive at a non-zero speed
	when it receives a Digital Decoder Reset, it shall bring the locomotive to an
	immediate stop. */
}

// factoryReset restores every CV to its default. The address and every motor setting are
// about to change, so the motor is stopped first
func (d *Decoder) factoryReset() bool {
	println("factory reset requested, restoring CV defaults")
	d.motor.SetSpeed(1, d.motor.Direction() == motor.Reverse) // Speed 1 is an emergency stop
	return d.cv.ResetAll()
}

func (d *Decoder) RegisterCallbacks() {
	d.cv.RegisterCallback(1, d.CVCallback())
	for i := uint16(17); i <= 22; i++ {
		d.cv.RegisterCallback(i, d.CVCallback())
	}
	d.cv.RegisterCallback(29, d.CVCallback())
	for i := uint16(33); i <= 46; i++ {
		d.cv.RegisterCallback(i, d.CVCallback())
	}
	d.cv.RegisterCallback(113, d.CVCallback())
}

func (d *Decoder) CVCallback() shared.CVCallbackFunc {
	return func(cvNumber uint16, value uint8) bool {
		switch cvNumber {
		case 1:
			// Set the short address
			// Not allowing 0 because DC mode is out of scope
			if value < 1 || value > 127 {
				return false
			}
			if d.cv.CV(29)&cv29ExtendedAddress == 0 {
				d.address = append(d.address[:0], value)
			}

		case 17, 18:
			// Set the extended address. CV17 and CV18 are written one at a time, so only
			// switch over once they form a valid address, keeping the old one until then
			cv17, cv18 := d.cv.CV(17), d.cv.CV(18)
			if cvNumber == 17 {
				cv17 = value
			} else {
				cv18 = value
			}
			if d.cv.CV(29)&cv29ExtendedAddress != 0 && validExtendedAddress(cv17, cv18) {
				d.address = append(d.address[:0], cv17, cv18)
			}

		case 19, 20:
			// Set the consist address
			cv19, cv20 := d.cv.CV(19), d.cv.CV(20)
			if cvNumber == 19 {
				cv19 = value
			} else {
				cv20 = value
			}
			return d.setConsistAddress(cv19, cv20)

		case 21:
			// Convert CV21 to a bitmask for enabling the functions via consist address (F1-F8)
			// Clear the bits for F1-F4
			mask := d.consistFuncMask[0] & 0b11110000
			// Set the bits for F1-F4
			mask |= value & 0b00001111
			d.consistFuncMask[0] = mask

			// Set the bits for F5-F8
			d.consistFuncMask[1] = value >> 4

		case 22:
			// Convert CV22 to a bitmask for enabling the functions via consist address (FLf, FLr, F9-F12)
			// TODO: Implement this for FLf and FLr separately
			// Clear the bit for FL (F0)
			mask := d.consistFuncMask[0] &^ (1 << 4)
			// Set the bit for FL (F0) (CV bit 0 -> mask bit 4, FLr is CV bit 1)
			mask |= (value & 1) << 4
			d.consistFuncMask[0] = mask

			// Set the mask bits for F9-F12 (CV bits 2-5)
			d.consistFuncMask[2] = (value & 0b00111100) >> 2

		case 29:
			// CV29 bit 5: 0 = short address, 1 = extended address
			// Reject switching to an address that isn't valid so the decoder stays reachable
			if (value & cv29ExtendedAddress) != 0 {
				cv17, cv18 := d.cv.CV(17), d.cv.CV(18)
				if !validExtendedAddress(cv17, cv18) {
					return false
				}
				d.address = append(d.address[:0], cv17, cv18)
			} else {
				cv1 := d.cv.CV(1)
				if cv1 < 1 || cv1 > 127 {
					return false
				}
				d.address = append(d.address[:0], cv1)
			}
		case 33:
			// Configure function mapping to output F0f
			d.outputMapsFwd[0] = uint16(value)
		case 34:
			// Configure function mapping to output F0r
			d.outputMapsRev[0] = uint16(value)
		case 35, 36, 37, 38, 39, 40, 41, 42, 43, 44, 45, 46:
			// Configure function mapping for F1-F12 to outputs AUX1-AUX12 (fwd and rev)
			outputNum := cvNumber - 34
			outputs := uint16(value)
			if cvNumber >= 43 {
				// AUX5-AUX12
				outputs = outputs << 6
			} else if cvNumber >= 38 {
				// AUX2-AUX9
				outputs = outputs << 3
			}
			d.outputMapsFwd[outputNum] = outputs
		case 113:
			// Set watchdog timeout in 32.768ms steps
			// Controls when the decoder will reset when running on a keepalive capacitor
			ms := float32(max(1, value)) * 32.768
			d.hw.WatchdogSet(time.Duration(ms) * time.Millisecond)
		}

		return true
	}
}

// validExtendedAddress checks that CV17/18 hold an extended address in the range 1-10239.
// CV17 must be 192-231 (11000000-11100111) and the address can't be 0
func validExtendedAddress(cv17, cv18 uint8) bool {
	return cv17 >= 192 && cv17 <= 231 && !(cv17 == 192 && cv18 == 0)
}

// setConsistAddress updates the consist address from CV19 and CV20 (draft S-9.2.2). CV19
// bit 7 is the direction within the consist, not part of the address. With CV20 at 0,
// CV19 bits 0-6 are a 7-bit consist address. Otherwise the consist uses the 14-bit
// address CV20 * 100 + CV19 bits 0-6, tolerating CV19 values above 99, and an address
// above 10239 means the decoder isn't in a consist. So does CV19 bits 0-6 = CV20 = 0.
//
// All of CV20 counts towards the address, so a CV20 with bit 7 set (RCN-225's RailCom
// lead loco flag) is always above 10239 and takes the decoder out of the consist.
func (d *Decoder) setConsistAddress(cv19, cv20 uint8) bool {
	low := uint16(cv19 & 0x7F)

	d.consistAddress = d.consistAddress[:0]
	if cv20 == 0 {
		if low != 0 {
			d.consistAddress = append(d.consistAddress, byte(low))
		}
		return true
	}
	if addr := uint16(cv20)*100 + low; addr <= 10239 {
		d.consistAddress = append(d.consistAddress, 0xC0|byte(addr>>8), byte(addr))
	}
	return true
}

/* TODO: Might be useful?
// SetSampleFrequency sets the sample frequency of the I2S peripheral.
func (d *DCCReader) SetFrequency(freq uint32) error {
	freq *= 32 // 32 bits per sample
	whole, frac, err := pio.ClkDivFromFrequency(freq, machine.CPUFrequency())
	if err != nil {
		return err
	}
	i2s.sm.SetClkDiv(whole, frac)
	return nil
}
*/
