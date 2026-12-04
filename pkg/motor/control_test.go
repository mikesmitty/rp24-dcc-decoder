package motor

import (
	"sync"
	"testing"
	"time"

	"github.com/mikesmitty/rp24-dcc-decoder/internal/shared"
	"github.com/mikesmitty/rp24-dcc-decoder/pkg/cv"
	"github.com/mikesmitty/rp24-dcc-decoder/pkg/hal"
)

// TestPauseControlHoldsOffLoops checks that while control is paused neither the back-EMF
// cutout nor the speed control step can stop the motor or restore the control loop duty,
// which would cut a service mode acknowledgment pulse short
func TestPauseControlHoldsOffLoops(t *testing.T) {
	defer func() {
		hal.PWMInitHook = nil
		hal.PWMSetDutyHook = nil
	}()

	pinA := shared.MockPin(1)
	var mu sync.Mutex
	var dutyA float32
	pwmPin := make(map[*hal.SimplePWM]shared.Pin)
	hal.PWMInitHook = func(pin shared.Pin, freq uint64, duty float32) (*hal.SimplePWM, error) {
		p := &hal.SimplePWM{}
		pwmPin[p] = pin
		return p, nil
	}
	hal.PWMSetDutyHook = func(p *hal.SimplePWM, duty float32) {
		mu.Lock()
		defer mu.Unlock()
		if pwmPin[p] == pinA {
			dutyA = duty
		}
	}
	driven := func() float32 {
		mu.Lock()
		defer mu.Unlock()
		return dutyA
	}

	mockCV := cv.NewMockHandler(true, map[uint16]uint8{
		29:  0b00000010, // 28 speed steps, forward
		49:  1,          // Back-EMF control enabled
		50:  20,         // 100us settle
		116: 50,         // 5ms interval
		117: 50,
		118: 10, // 1ms cutout
		119: 10,
	})
	m := NewMotor(mockCV, hal.NewHAL(), pinA, shared.MockPin(2), shared.MockPin(3), shared.MockPin(4))
	if m.Direction() != Forward {
		t.Fatalf("motor direction = %s, want Forward", m.Direction())
	}

	for _, step := range []struct {
		name string
		fn   func()
	}{
		{"back-EMF measurement", m.emfStep},
		{"speed control step", m.controlStep},
	} {
		t.Run(step.name, func(t *testing.T) {
			// Stopped, so the control loop's duty is 0
			m.PauseControl()
			paused := true
			defer func() {
				// Don't leave control paused for the next subtest if this one fails
				if paused {
					m.ResumeControl()
				}
			}()
			m.ApplyPWM(1.0)

			done := make(chan struct{})
			go func() {
				step.fn()
				close(done)
			}()

			select {
			case <-done:
				t.Fatalf("%s ran while control was paused", step.name)
			case <-time.After(20 * time.Millisecond):
			}
			if d := driven(); d != 1.0 {
				t.Fatalf("driven duty changed to %.2f while control was paused, want 1.00", d)
			}

			m.ResumeControl()
			paused = false
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatalf("%s didn't run after control resumed", step.name)
			}
			if d := driven(); d != 0 {
				t.Errorf("driven duty after %s = %.2f, want the control loop's 0.00", step.name, d)
			}
		})
	}
}
