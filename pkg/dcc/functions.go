package dcc

import (
	"github.com/mikesmitty/rp24-dcc-decoder/internal/shared"
	"github.com/mikesmitty/rp24-dcc-decoder/pkg/motor"
)

func (d *Decoder) RegisterOutput(output string, fn shared.OutputCallback) {
	index := IndexFromOutput(output)
	d.outputCallbacks[index] = append(d.outputCallbacks[index], fn)
}

// Control DCC functions. Each set bit in a function's output map is an output index (see
// IndexFromOutput) to switch
func (d *Decoder) callFunction(number uint16, on bool) {
	// If there's no separate reverse map use the forward map in both directions
	direction := d.motor.Direction()
	outputMapRev, hasReverse := d.outputMapsRev[number]
	outputMapFwd, hasForward := d.outputMapsFwd[number]
	outputMap := outputMapFwd
	if direction == motor.Reverse && hasReverse {
		outputMap = outputMapRev
	} else if !hasForward {
		return
	}

	// If the direction has changed and this function has separate forward/reverse output maps,
	// turn off the outputs that were on for the previous direction. Not needed if there's no
	// separate reverse output map, as the forward map is used for both directions
	if d.lastDirection != direction && hasReverse {
		d.lastDirection = direction

		outputMapPrev := outputMapRev
		if direction == motor.Reverse {
			outputMapPrev = outputMapFwd
		}
		// Outputs in both maps are set below
		d.setOutputs(outputMapPrev&^outputMap, false)
	}

	d.setOutputs(outputMap, on)
}

// setOutputs switches every output whose index is set in the outputs bitmap
func (d *Decoder) setOutputs(outputs uint16, on bool) {
	for i := range uint16(16) {
		if outputs&(1<<i) == 0 {
			continue
		}
		for _, fn := range d.outputCallbacks[i] {
			fn(i, on)
		}
	}
}

// IndexFromOutput returns an output's bit in the function output maps: NMRA output
// numbering minus 1, so lampFront and lampRear are 0 and 1 and auxN is N+1. Boards
// without an aux9 output still leave its bit unused rather than shifting aux10-12 down
func IndexFromOutput(output string) uint16 {
	// TODO: Switch away from strings?
	switch output {
	case "lampFront":
		return 0
	case "lampRear":
		return 1
	case "aux1":
		return 2
	case "aux2":
		return 3
	case "aux3":
		return 4
	case "aux4":
		return 5
	case "aux5":
		return 6
	case "aux6":
		return 7
	case "aux7":
		return 8
	case "aux8":
		return 9
	case "aux9":
		return 10
	case "aux10":
		return 11
	case "aux11":
		return 12
	case "aux12":
		return 13
	}
	return 255
}
