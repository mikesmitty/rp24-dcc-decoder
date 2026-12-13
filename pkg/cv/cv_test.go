package cv

import "testing"

// TestSetAndResetRunCallbacks checks that Set and Reset keep callback caches in step with
// the store like IndexedSet does, including rolling back rejected values
func TestSetAndResetRunCallbacks(t *testing.T) {
	c := NewCVHandler([]uint8{1, 0, 0})

	var cached uint8
	c.RegisterCallback(19, func(_ uint16, value uint8) bool {
		if value == 99 {
			return false
		}
		cached = value
		return true
	})

	if !c.Set(19, 7) {
		t.Fatal("Set(19, 7) failed")
	}
	if cached != 7 || c.CV(19) != 7 {
		t.Fatalf("after Set(19, 7): cached %d, CV19 %d, want 7 and 7", cached, c.CV(19))
	}

	if c.Set(19, 99) {
		t.Fatal("Set(19, 99) should have been rejected by the callback")
	}
	if cached != 7 || c.CV(19) != 7 {
		t.Fatalf("after rejected Set: cached %d, CV19 %d, want 7 and 7", cached, c.CV(19))
	}

	if !c.Reset(19) {
		t.Fatal("Reset(19) failed")
	}
	if cached != 0 || c.CV(19) != 0 {
		t.Fatalf("after Reset(19): cached %d, CV19 %d, want the default 0 for both", cached, c.CV(19))
	}
}

// TestResetAll checks that ResetAll restores every CV to its default and passes the changed
// values, and only those, to their callbacks
func TestResetAll(t *testing.T) {
	c := NewCVHandler([]uint8{1, 0, 0})

	var cached uint8
	c.RegisterCallback(1, func(_ uint16, value uint8) bool {
		cached = value
		return true
	})
	// CV2 keeps its default, so the reset shouldn't call its callback
	unchangedCalls := 0
	c.RegisterCallback(2, func(uint16, uint8) bool {
		unchangedCalls++
		return true
	})
	unchangedCalls = 0

	for cv, value := range map[uint16]uint8{1: 42, 3: 9, 29: 6} {
		if !c.IndexedSetSync(0, cv, value) {
			t.Fatalf("CV%d write failed", cv)
		}
	}

	if !c.ResetAll() {
		t.Fatal("ResetAll failed")
	}
	for cv, want := range map[uint16]uint8{1: 3, 3: 0, 29: 0b00000010, 8: 0x0D} {
		if got := c.CV(cv); got != want {
			t.Errorf("CV%d after ResetAll = %d, want %d", cv, got, want)
		}
	}
	if cached != 3 {
		t.Errorf("CV1 callback cache after ResetAll = %d, want the default 3", cached)
	}
	if unchangedCalls != 0 {
		t.Errorf("CV2 callback called %d times for an unchanged CV, want 0", unchangedCalls)
	}
}

// TestCV8IsReadOnly checks that the CV handler refuses CV8 writes rather than resetting
// anything. The factory reset is triggered by the DCC layer, only from service mode
func TestCV8IsReadOnly(t *testing.T) {
	writes := map[string]func(c *CVHandler) bool{
		"IndexedSet":     func(c *CVHandler) bool { return c.IndexedSet(0, 8, 8) },
		"IndexedSetSync": func(c *CVHandler) bool { return c.IndexedSetSync(0, 8, 8) },
	}
	for name, write := range writes {
		t.Run(name, func(t *testing.T) {
			c := NewCVHandler([]uint8{1, 0, 0})
			if !c.IndexedSetSync(0, 1, 42) {
				t.Fatal("CV1 write failed")
			}
			if write(c) {
				t.Error("CV8 write succeeded, want it refused")
			}
			if c.CV(1) != 42 || c.CV(8) != 0x0D {
				t.Errorf("after CV8 write: CV1 %d, CV8 %#x, want 42 and 0xd unchanged", c.CV(1), c.CV(8))
			}
		})
	}
}
