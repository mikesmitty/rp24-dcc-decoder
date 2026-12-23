package dcc

import (
	"bytes"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/mikesmitty/rp24-dcc-decoder/internal/shared"
	"github.com/mikesmitty/rp24-dcc-decoder/pkg/cv"
	"github.com/mikesmitty/rp24-dcc-decoder/pkg/hal"
	"github.com/mikesmitty/rp24-dcc-decoder/pkg/motor"
)

// packet appends the checksum to a packet's bytes
func packet(b ...byte) []byte {
	var xor byte
	for _, v := range b {
		xor ^= v
	}
	return append(b, xor)
}

var (
	resetPacket = packet(0x00, 0x00)
	idlePacket  = packet(0xFF, 0x00)
	// Direct mode write byte CV29 = 6
	writeCV29 = packet(0b01111100, 28, 6)
	// Function group one, FL on, for short address 3
	loco3FL = packet(0x03, 0b10010000)
)

func TestTrackServiceMode(t *testing.T) {
	type step struct {
		pkt     []byte
		after   time.Duration // Since the previous packet
		service bool
		drop    bool
		mode    opMode
	}
	tests := []struct {
		name  string
		steps []step
	}{
		{
			name: "Reset then service packet enters service mode",
			steps: []step{
				{pkt: resetPacket, mode: OperationsMode},
				{pkt: writeCV29, after: 8 * time.Millisecond, service: true, mode: ServiceMode},
				{pkt: writeCV29, after: 8 * time.Millisecond, service: true, mode: ServiceMode},
			},
		},
		{
			name: "Service packet without a reset is for short address 124",
			steps: []step{
				{pkt: writeCV29, mode: OperationsMode},
			},
		},
		{
			name: "Service packet must immediately follow the reset",
			steps: []step{
				{pkt: resetPacket, mode: OperationsMode},
				{pkt: idlePacket, after: 5 * time.Millisecond, mode: OperationsMode},
				{pkt: writeCV29, after: 5 * time.Millisecond, mode: OperationsMode},
			},
		},
		{
			name: "Service packet more than 20ms after the reset is an operations packet",
			steps: []step{
				{pkt: resetPacket, mode: OperationsMode},
				{pkt: writeCV29, after: 25 * time.Millisecond, mode: OperationsMode},
			},
		},
		{
			// Regression: a broadcast reset used to block everything but 112-127 until power cycled
			name: "Reset followed by operations packets stays in operations mode",
			steps: []step{
				{pkt: resetPacket, mode: OperationsMode},
				{pkt: loco3FL, after: 5 * time.Millisecond, mode: OperationsMode},
				{pkt: loco3FL, after: time.Second, mode: OperationsMode},
			},
		},
		{
			name: "Resets keep service mode alive and aren't acted on",
			steps: []step{
				{pkt: resetPacket, mode: OperationsMode},
				{pkt: writeCV29, after: 5 * time.Millisecond, service: true, mode: ServiceMode},
				{pkt: resetPacket, after: 15 * time.Millisecond, drop: true, mode: ServiceMode},
				{pkt: resetPacket, after: 15 * time.Millisecond, drop: true, mode: ServiceMode},
				{pkt: writeCV29, after: 15 * time.Millisecond, service: true, mode: ServiceMode},
			},
		},
		{
			name: "Non-service packet leaves service mode without being acted on",
			steps: []step{
				{pkt: resetPacket, mode: OperationsMode},
				{pkt: writeCV29, after: 5 * time.Millisecond, service: true, mode: ServiceMode},
				{pkt: loco3FL, after: 5 * time.Millisecond, drop: true, mode: UndefinedMode},
				// A repeat of the service packet isn't an operations packet
				{pkt: writeCV29, after: 5 * time.Millisecond, drop: true, mode: UndefinedMode},
				// Any other operations packet re-enters operations mode
				{pkt: loco3FL, after: 5 * time.Millisecond, mode: OperationsMode},
			},
		},
		{
			name: "Service mode times out 20ms after the last reset or service packet",
			steps: []step{
				{pkt: resetPacket, mode: OperationsMode},
				{pkt: writeCV29, after: 5 * time.Millisecond, service: true, mode: ServiceMode},
				{pkt: writeCV29, after: 25 * time.Millisecond, drop: true, mode: UndefinedMode},
				{pkt: idlePacket, after: 5 * time.Millisecond, mode: OperationsMode},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := &Decoder{motor: &motor.Motor{}}
			now := time.Unix(1000, 0)
			for i, s := range tt.steps {
				now = now.Add(s.after)
				service, drop := d.trackServiceMode(s.pkt, now)
				if service != s.service || drop != s.drop || d.opMode != s.mode {
					t.Errorf("step %d % X: service %t drop %t mode %d, want service %t drop %t mode %d",
						i, s.pkt, service, drop, d.opMode, s.service, s.drop, s.mode)
				}
			}
		})
	}
}

// recorder records output callbacks by output index
type recorder struct {
	mu    sync.Mutex
	state map[uint16]bool
	calls []uint16
}

func newRecorder() *recorder {
	return &recorder{state: make(map[uint16]bool)}
}

func (r *recorder) callback(output uint16, on bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.state[output] = on
	r.calls = append(r.calls, output)
}

func (r *recorder) reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	clear(r.state)
	r.calls = r.calls[:0]
}

func (r *recorder) expect(t *testing.T, want map[uint16]bool) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.state) != len(want) {
		t.Errorf("outputs switched %v, want %v", r.state, want)
		return
	}
	for output, on := range want {
		if got, ok := r.state[output]; !ok || got != on {
			t.Errorf("outputs switched %v, want %v", r.state, want)
			return
		}
	}
}

// newTestDecoder builds a decoder on a real CV handler and store with the default CVs,
// recording the lampFront output
func newTestDecoder(t *testing.T) (*Decoder, *cv.CVHandler, *recorder) {
	t.Helper()
	cvHandler := cv.NewCVHandler([]uint8{1, 0, 0})
	d, err := NewDecoder(cvHandler, &motor.Motor{}, 0, hal.NewHAL(), nil)
	if err != nil {
		t.Fatal(err)
	}
	r := newRecorder()
	d.RegisterOutput("lampFront", r.callback)
	return d, cvHandler, r
}

func process(d *Decoder, cvHandler cv.Handler, pkt []byte) {
	m := NewMessage(cvHandler, d)
	m.AddBytes(pkt)
	m.Process()
}

type monitorTestStateMachine struct {
	samples  []uint32
	finished bool
}

var monitorTestFinished = &struct{}{}

func (sm *monitorTestStateMachine) IsRxFIFOEmpty() bool {
	if len(sm.samples) > 0 {
		return false
	}
	if sm.finished {
		panic(monitorTestFinished)
	}
	sm.finished = true
	return true
}

func (sm *monitorTestStateMachine) IsRxFIFOFull() bool  { return false }
func (sm *monitorTestStateMachine) RxFIFOLevel() uint32 { return uint32(len(sm.samples)) }
func (sm *monitorTestStateMachine) SetEnabled(bool)     {}
func (sm *monitorTestStateMachine) RxGet() uint32 {
	sample := sm.samples[0]
	sm.samples = sm.samples[1:]
	return sample
}

func TestMonitorPreambleAndPacketBits(t *testing.T) {
	for _, test := range []struct {
		name       string
		preamble   int
		noise      bool
		recover    bool
		wantOutput bool
	}{
		{name: "nine ones rejected", preamble: 9},
		{name: "ten ones accepted", preamble: 10, wantOutput: true},
		{name: "twelve ones accepted", preamble: 12, wantOutput: true},
		{name: "fourteen ones accepted", preamble: 14, wantOutput: true},
		{name: "invalid timing inside packet rejected", preamble: 14, noise: true},
		{name: "clean packet after invalid timing accepted", preamble: 14, noise: true, recover: true, wantOutput: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			d, _, recorder := newTestDecoder(t)
			sm := &monitorTestStateMachine{}
			for range test.preamble {
				sm.samples = append(sm.samples, 60)
			}
			sm.samples = append(sm.samples, 110)
			for index, value := range loco3FL {
				if index > 0 {
					sm.samples = append(sm.samples, 110)
				}
				for mask := byte(0x80); mask != 0; mask >>= 1 {
					if value&mask != 0 {
						sm.samples = append(sm.samples, 60)
					} else {
						sm.samples = append(sm.samples, 110)
					}
					if test.noise && index == 0 && mask == 0x10 {
						sm.samples = append(sm.samples, 80)
					}
				}
			}
			sm.samples = append(sm.samples, 60)
			if test.recover {
				for _, sample := range sm.samples {
					if sample != 80 {
						sm.samples = append(sm.samples, sample)
					}
				}
			}
			d.sm = sm
			func() {
				defer func() {
					if recovered := recover(); recovered != monitorTestFinished {
						t.Fatalf("monitor stopped unexpectedly: %v", recovered)
					}
				}()
				d.Monitor()
			}()
			if test.wantOutput {
				recorder.expect(t, map[uint16]bool{0: true})
			} else {
				recorder.expect(t, map[uint16]bool{})
			}
		})
	}
}

func TestProcessAddressFiltering(t *testing.T) {
	d, cvHandler, r := newTestDecoder(t)
	if !bytes.Equal(d.address, []byte{3}) || len(d.consistAddress) != 0 {
		t.Fatalf("default address % X consist % X, want 03 and none", d.address, d.consistAddress)
	}

	// Packets for other locos are ignored, with or without a consist address set
	for _, addr := range []byte{5, 0x7F} {
		process(d, cvHandler, packet(addr, 0b10010000))
	}
	process(d, cvHandler, packet(0xC4, 0xD2, 0b10010000)) // Long address 1234
	r.expect(t, map[uint16]bool{})

	// Packets for our address are handled
	process(d, cvHandler, loco3FL)
	r.expect(t, map[uint16]bool{0: true})
	r.reset()

	// Consist control instruction setting consist address 7, with FL enabled for the consist (CV22)
	if !cvHandler.IndexedSetSync(0, 22, 1) {
		t.Fatal("CV22 write failed")
	}
	process(d, cvHandler, packet(0x03, 0b00010010, 7))
	if !bytes.Equal(d.consistAddress, []byte{7}) {
		t.Fatalf("consist address after consist control % X, want 07", d.consistAddress)
	}
	if !bytes.Equal(d.address, []byte{3}) {
		t.Fatalf("consist control changed the loco address to % X", d.address)
	}
	process(d, cvHandler, packet(0x07, 0b10010000))
	r.expect(t, map[uint16]bool{0: true})
	r.reset()

	// Hard reset clears the consist address (CV19)
	process(d, cvHandler, packet(0x03, 0b00000001))
	if len(d.consistAddress) != 0 {
		t.Fatalf("consist address after hard reset % X, want none", d.consistAddress)
	}
	process(d, cvHandler, packet(0x07, 0b10010000))
	r.expect(t, map[uint16]bool{})
}

func TestProcessServiceModeWrite(t *testing.T) {
	d, cvHandler, _ := newTestDecoder(t)
	// Service mode packets skip address filtering once service mode is entered
	process(d, cvHandler, resetPacket)
	process(d, cvHandler, writeCV29)
	if got := cvHandler.CV(29); got != 6 {
		t.Fatalf("CV29 after service mode write = %d, want 6", got)
	}
	if d.opMode != ServiceMode {
		t.Fatalf("op mode = %d, want ServiceMode", d.opMode)
	}

	// Without the preceding reset it's a packet for short address 124, not a CV write
	d, cvHandler, _ = newTestDecoder(t)
	process(d, cvHandler, idlePacket)
	process(d, cvHandler, writeCV29)
	if got := cvHandler.CV(29); got != 0b00000010 {
		t.Fatalf("CV29 after ops mode packet to address 124 = %d, want 2", got)
	}
}

// acked reports whether the ack pin has been driven high since the last call
func (p *ackPin) acked() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	acked := !p.high.IsZero()
	p.high = time.Time{}
	return acked
}

// TestServiceModeFactoryReset checks that a service mode write of 8 to CV8 is acked and
// restores the default CVs, taking the decoder back to short address 3 and out of its consist
func TestServiceModeFactoryReset(t *testing.T) {
	// The reset stops the motor, which needs a real one
	cvHandler := cv.NewCVHandler([]uint8{1, 0, 0})
	m := motor.NewMotor(cvHandler, hal.NewHAL(), shared.MockPin(1), shared.MockPin(2), shared.MockPin(3), shared.MockPin(4))
	pin := &ackPin{}
	d, err := NewDecoder(cvHandler, m, 0, hal.NewHAL(), []shared.Pin{pin})
	if err != nil {
		t.Fatal(err)
	}
	service := func(pkt []byte) {
		t.Helper()
		process(d, cvHandler, resetPacket)
		process(d, cvHandler, pkt)
		if d.opMode != ServiceMode {
			t.Fatalf("op mode after % X = %d, want ServiceMode", pkt, d.opMode)
		}
	}

	// Long address 1024 and consist address 5
	for _, w := range []struct {
		cv    byte
		value byte
	}{{17, 0xC4}, {18, 0x00}, {29, 0b00100110}, {19, 5}} {
		service(packet(0b01111100, w.cv-1, w.value))
	}
	if !bytes.Equal(d.address, []byte{0xC4, 0x00}) || !bytes.Equal(d.consistAddress, []byte{5}) {
		t.Fatalf("address % X consist % X before reset, want C4 00 and 05", d.address, d.consistAddress)
	}
	pin.acked()

	service(packet(0b01111100, 7, 8))
	if !pin.acked() {
		t.Error("factory reset wasn't acked")
	}
	for cv, want := range map[uint16]uint8{17: 0, 18: 0, 19: 0, 29: 0b00000010, 8: 0x0D} {
		if got := cvHandler.CV(cv); got != want {
			t.Errorf("CV%d after factory reset = %d, want %d", cv, got, want)
		}
	}
	if !bytes.Equal(d.address, []byte{3}) || len(d.consistAddress) != 0 {
		t.Errorf("address % X consist % X after factory reset, want 03 and none", d.address, d.consistAddress)
	}
}

// TestCV8WritesDontReset checks that only a service mode byte write of 8 to CV8 resets the
// decoder. Other CV8 writes are refused as CV8 is read-only, and no operations mode packet
// triggers a reset: XPOM's third address byte is the CV number - 1, so 8 addresses CV9
func TestCV8WritesDontReset(t *testing.T) {
	d, cvHandler, _ := newTestDecoder(t)
	pin := &ackPin{}
	d.outputPins = []shared.Pin{pin}
	if !cvHandler.IndexedSetSync(0, 2, 99) {
		t.Fatal("CV2 write failed")
	}

	for name, pkt := range map[string][]byte{
		"byte write of 0x0D": packet(0b01111100, 7, 0x0D),
		"bit write":          packet(0b01111000, 7, 0b11111000), // Bit 0 = 1, already set
	} {
		process(d, cvHandler, resetPacket)
		process(d, cvHandler, pkt)
		if d.opMode != ServiceMode {
			t.Fatalf("op mode after service mode %s = %d, want ServiceMode", name, d.opMode)
		}
		if pin.acked() {
			t.Errorf("service mode CV8 %s was acked, want it refused", name)
		}
	}

	// One Message for every packet, as the decoder's monitor does, so XPOM sees its two
	// identical packets
	m := NewMessage(cvHandler, d)
	for _, pkt := range [][]byte{
		idlePacket,                     // Leaves service mode
		idlePacket,                     // Enters operations mode
		packet(0x03, 0b11101100, 7, 8), // Long form CV8 write
		packet(0x00, 0b11101100, 7, 8), // The same to the broadcast address
		packet(0x03, 0b11101100, 0, 0, 8, 77),
		packet(0x03, 0b11101100, 0, 0, 8, 77),
	} {
		m.AddBytes(pkt)
		m.Process()
		m.Reset()
	}
	if d.opMode != OperationsMode {
		t.Fatalf("op mode = %d, want OperationsMode", d.opMode)
	}
	for cv, want := range map[uint16]uint8{2: 99, 8: 0x0D, 9: 77} {
		if got := cvHandler.CV(cv); got != want {
			t.Errorf("CV%d = %d, want %d", cv, got, want)
		}
	}
}

// TestXPOMWriteBits checks that an XPOM bit write (data byte 1111-DBBB) sets the addressed
// bit instead of misreading the packet as a long form command
func TestXPOMWriteBits(t *testing.T) {
	d, cvHandler, _ := newTestDecoder(t)
	m := NewMessage(cvHandler, d)
	// Set bit 0 of CV9 (default 40). The address bytes are CV31, CV32 and the CV number - 1
	pkt := packet(0x03, 0b11101000, 0, 0, 8, 0b11111000)
	for range 2 {
		m.AddBytes(pkt)
		m.Process()
		m.Reset()
	}
	if got := cvHandler.CV(9); got != 41 {
		t.Errorf("CV9 after XPOM bit write = %d, want 41", got)
	}
}

func TestAddressCVs(t *testing.T) {
	d, cvHandler, _ := newTestDecoder(t)
	expect := func(addr, consist []byte) {
		t.Helper()
		if !bytes.Equal(d.address, addr) {
			t.Errorf("address = % X, want % X", d.address, addr)
		}
		if !bytes.Equal(d.consistAddress, consist) {
			t.Errorf("consist address = % X, want % X", d.consistAddress, consist)
		}
	}
	write := func(cvNumber uint16, value uint8, want bool) {
		t.Helper()
		// The service mode/ops mode CV write path
		m := NewMessage(cvHandler, d)
		got := m.cvCommand(0, []byte{0b01111100 | byte((cvNumber-1)>>8), byte(cvNumber - 1), value})
		if got != want {
			t.Errorf("write CV%d = %d: ack %t, want %t", cvNumber, value, got, want)
		}
	}

	// CV29 = 6 with short addressing is accepted (JMRI writes this)
	write(29, 6, true)
	expect([]byte{3}, nil)

	write(1, 0, false) // Short address 0 is invalid
	write(1, 10, true)
	expect([]byte{10}, nil)

	// Extended address 1024 written while using the short address doesn't take effect yet
	write(17, 0xC4, true)
	write(18, 0x00, true)
	expect([]byte{10}, nil)
	write(29, 0b00100110, true)
	expect([]byte{0xC4, 0x00}, nil)

	// Changing it to 200 one CV at a time passes through an invalid address 0 (CV17 = 192,
	// CV18 = 0), which keeps the old address until CV18 is written
	write(17, 0xC0, true)
	expect([]byte{0xC4, 0x00}, nil)
	write(18, 200, true)
	expect([]byte{0xC0, 200}, nil)

	// Writing the short address while using the extended address doesn't switch to it
	write(1, 20, true)
	expect([]byte{0xC0, 200}, nil)
	write(29, 6, true)
	expect([]byte{20}, nil)

	// Switching to an invalid extended address is rejected and leaves the address alone
	write(17, 0, true)
	write(29, 0b00100110, false)
	expect([]byte{20}, nil)
	if got := cvHandler.CV(29); got != 6 {
		t.Errorf("CV29 after rejected write = %d, want 6", got)
	}

	// Consist address (draft S-9.2.2): with CV20 at 0, CV19 bits 0-6 are a 7-bit consist
	// address and bit 7 is the direction
	write(19, 5, true)
	expect([]byte{20}, []byte{5})
	write(19, 0x80|5, true)
	expect([]byte{20}, []byte{5})
	// A non-zero CV20 makes it the 14-bit address CV20 * 100 + CV19, even below 128
	write(20, 1, true)
	expect([]byte{20}, []byte{0xC0, 105})
	write(20, 2, true)
	expect([]byte{20}, []byte{0xC0, 205})
	// CV19 values above 99 are tolerated: 2 * 100 + 120 = 320
	write(19, 0x80|120, true)
	expect([]byte{20}, []byte{0xC1, 0x40})
	write(19, 0x80|5, true)
	// All of CV20 counts, so bit 7 puts the address above 10239: not in a consist
	write(20, 0x80|2, true)
	expect([]byte{20}, []byte{})
	write(20, 0x80, true)
	expect([]byte{20}, []byte{})
	// So does any other address above 10239
	write(20, 102, true)
	expect([]byte{20}, []byte{0xE7, 0xDD}) // 10205 = 0x27DD
	write(20, 103, true)
	expect([]byte{20}, []byte{})
	write(20, 0, true)
	expect([]byte{20}, []byte{5})
	// CV19 bits 0-6 = CV20 = 0 means not in a consist, whatever the direction bit
	write(19, 0x80, true)
	expect([]byte{20}, []byte{})
}

func TestDefaultFunctionMapsHighAux(t *testing.T) {
	d, _, _ := newTestDecoder(t)
	var switched []string
	for _, output := range []string{"aux7", "aux8", "aux10", "aux11", "aux12"} {
		d.RegisterOutput(output, func(uint16, bool) { switched = append(switched, output) })
	}

	// The default mappings (CV41-46) send F7-F12 to aux7-aux12. These boards have no
	// aux9, so F9 drives nothing rather than shifting F10-F12 onto the wrong outputs
	for f, want := range map[uint16][]string{
		7:  {"aux7"},
		8:  {"aux8"},
		9:  nil,
		10: {"aux10"},
		11: {"aux11"},
		12: {"aux12"},
	} {
		switched = nil
		d.callFunction(f, true)
		if !slices.Equal(switched, want) {
			t.Errorf("F%d switched %v, want %v", f, switched, want)
		}
	}
}

func TestCallFunction(t *testing.T) {
	mockCV := cv.NewMockHandler(true, map[uint16]uint8{29: 0b00000010})
	m := motor.NewMotor(mockCV, hal.NewHAL(), shared.MockPin(1), shared.MockPin(2), shared.MockPin(3), shared.MockPin(4))
	d := &Decoder{
		motor:           m,
		outputCallbacks: make(map[uint16][]shared.OutputCallback),
		outputMapsFwd: map[uint16]uint16{
			0: 0b000001, // F0f: lampFront
			1: 0b000100, // F1: aux1
			4: 0b100000, // F4: aux4
		},
		outputMapsRev: map[uint16]uint16{
			0: 0b000010, // F0r: lampRear
		},
	}
	r := newRecorder()
	for _, output := range []string{"lampFront", "lampRear", "aux1", "aux4"} {
		d.RegisterOutput(output, r.callback)
	}

	// Forward: F0 uses the F0f map and turns off the F0r outputs
	d.callFunction(0, true)
	r.expect(t, map[uint16]bool{0: true, 1: false})
	r.reset()

	// F1 and F4 switch the outputs in their maps, not the outputs numbered 1 and 4
	d.callFunction(1, true)
	d.callFunction(4, true)
	r.expect(t, map[uint16]bool{2: true, 5: true})
	r.reset()

	// Reverse (CV29 bit 0): F0 uses the F0r map and turns off the F0f outputs
	mockCV.SetCV(29, 0b00000011)
	if m.Direction() != motor.Reverse {
		t.Fatalf("motor direction = %s, want Reverse", m.Direction())
	}
	d.callFunction(0, true)
	r.expect(t, map[uint16]bool{0: false, 1: true})
	r.reset()

	// Functions without a reverse map use the forward map in reverse
	d.callFunction(1, false)
	r.expect(t, map[uint16]bool{2: false})
	r.reset()

	// Unmapped functions do nothing
	d.callFunction(2, true)
	r.expect(t, map[uint16]bool{})
}

// ackPin records when an output pin goes high and low
type ackPin struct {
	mu        sync.Mutex
	high, low time.Time
}

func (p *ackPin) Configure(shared.MockPinConfig) {}
func (p *ackPin) Get() bool                      { return false }
func (p *ackPin) High()                          { p.Set(true) }
func (p *ackPin) Low()                           { p.Set(false) }
func (p *ackPin) Set(on bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if on {
		p.high = time.Now()
	} else {
		p.low = time.Now()
	}
}
func (p *ackPin) SetInterrupt(shared.MockPinChange, func(shared.Pin)) error { return nil }

func TestBasicAck(t *testing.T) {
	defer func() {
		hal.PWMInitHook = nil
		hal.PWMSetDutyHook = nil
	}()

	// Record when the driven (forward) side of the H-bridge turns on and off
	pinA := shared.MockPin(1)
	pwmPin := make(map[*hal.SimplePWM]shared.Pin)
	hal.PWMInitHook = func(pin shared.Pin, freq uint64, duty float32) (*hal.SimplePWM, error) {
		p := &hal.SimplePWM{}
		pwmPin[p] = pin
		return p, nil
	}
	var mu sync.Mutex
	var on, off time.Time
	hal.PWMSetDutyHook = func(p *hal.SimplePWM, duty float32) {
		mu.Lock()
		defer mu.Unlock()
		if pwmPin[p] != pinA {
			return
		}
		if duty == 1.0 && on.IsZero() {
			on = time.Now()
		} else if duty == 0 && !on.IsZero() {
			off = time.Now()
		}
	}
	started := func() bool {
		mu.Lock()
		defer mu.Unlock()
		return !on.IsZero()
	}

	mockCV := cv.NewMockHandler(true, map[uint16]uint8{29: 0b00000010})
	m := motor.NewMotor(mockCV, hal.NewHAL(), pinA, shared.MockPin(2), shared.MockPin(3), shared.MockPin(4))
	pin := &ackPin{}
	d := &Decoder{motor: m, outputPins: []shared.Pin{pin}}

	ackDone := make(chan struct{})
	go func() {
		d.BasicAck()
		close(ackDone)
	}()

	// The motor control loops must stay paused until the pulse is over
	deadline := time.Now().Add(time.Second)
	for !started() {
		if time.Now().After(deadline) {
			t.Fatal("ack pulse didn't start")
		}
		time.Sleep(100 * time.Microsecond)
	}
	m.PauseControl()
	resumed := time.Now()
	m.ResumeControl()
	<-ackDone

	mu.Lock()
	defer mu.Unlock()
	if on.IsZero() || off.IsZero() {
		t.Fatalf("motor pulse not seen: on %v off %v", on, off)
	}
	// S-9.2.3: at least 60mA for 6ms +/- 1ms, aiming for the middle of the window
	const want = 6 * time.Millisecond
	if pulse := off.Sub(on); pulse < want {
		t.Errorf("motor pulse lasted %v, want at least %v", pulse, want)
	}
	if pulse := pin.low.Sub(pin.high); pulse < want {
		t.Errorf("output pulse lasted %v, want at least %v", pulse, want)
	}
	if resumed.Before(off) {
		t.Errorf("motor control could resume %v before the pulse ended", off.Sub(resumed))
	}
}
