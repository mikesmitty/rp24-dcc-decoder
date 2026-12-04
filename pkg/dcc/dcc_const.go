package dcc

import "time"

const (
	// CV29 bit 5: 0 = short address (CV1), 1 = extended address (CV17/18)
	cv29ExtendedAddress = 0b00100000

	// Service mode is left 20ms after the last valid reset or service mode instruction packet (S-9.2.3)
	svcModeTimeout = 20 * time.Millisecond

	// Basic acknowledgment is an increased load of at least 60mA for 6ms +/- 1ms (S-9.2.3)
	ackPulseDuration = 6 * time.Millisecond
)

const (
	// 2 MHz PIO clock for easy timing calculations
	// 2 instructions per counter increment gives the counter in microseconds
	smFreq = 2_000_000

	maxMsgLength     = 11
	preambleLength   = 11
	rcCutoutStartMin = 26
	rcCutoutStartMax = 32
	tr1MinTime       = 52
	tr1MaxTime       = 64
	tr0MinTime       = 90
	tr0MaxTime       = 10_000
)

type decoderState int

const (
	Preamble decoderState = iota
	Bits
	Terminator
)

type opMode int

const (
	UndefinedMode opMode = iota
	OperationsMode
	ServiceMode
)
