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
