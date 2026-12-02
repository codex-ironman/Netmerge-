package engine

import (
	"testing"

	"netmerge-android/internal/nics"
)

// primaryPair is a Wi-Fi and a mobile network, both up over IPv4.
func primaryPair() (*Scheduler, *Slot, *Slot) {
	s := NewScheduler([]nics.Nic{nic("Wi-Fi", "10.0.0.1", 1), nic("Mobile data", "10.0.0.2", 1)})
	wifi, mobile := s.slots[0], s.slots[1]
	s.SetState(wifi, Fam4, true)
	s.SetState(mobile, Fam4, true)
	return s, wifi, mobile
}

// setRate sets the throughput net-merge carries over a network, in bytes/s, as a Tick would measure it,
// and re-evaluates primary mode. (Tick itself is not used: it would overwrite the rate from the OS counters.)
func setRate(s *Scheduler, sl *Slot, bytesPerSec float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sl.rateIn[Fam4] = bytesPerSec
	sl.rateOut[Fam4] = 0
	s.updatePrimary()
}

func TestPrimaryTakesEveryFlowUnderThreshold(t *testing.T) {
	s, _, _ := primaryPair()
	s.SetPrimary("Wi-Fi", 40)
	p := acquireN(s, 10)
	if got := countBy(p, "Wi-Fi"); got != 10 {
		t.Fatalf("primary under its threshold should take every flow: Wi-Fi=%d of 10", got)
	}
}

func TestPrimarySpillsOverAtThreshold(t *testing.T) {
	s, wifi, _ := primaryPair()
	s.SetPrimary("Wi-Fi", 40) // 40 Mbit/s = 5,000,000 bytes/s
	setRate(s, wifi, 5_000_000)
	p := acquireN(s, 6)
	if got := countBy(p, "Mobile data"); got != 6 {
		t.Fatalf("at the threshold new flows should go to the other network: Mobile data=%d of 6", got)
	}
}

func TestPrimaryResumesOnlyBelowHysteresis(t *testing.T) {
	s, wifi, _ := primaryPair()
	s.SetPrimary("Wi-Fi", 40)
	setRate(s, wifi, 5_000_000)
	if !s.spilling {
		t.Fatal("primary at its threshold should spill")
	}
	setRate(s, wifi, 4_600_000) // 92%: still above the resume point (90%)
	if !s.spilling {
		t.Fatal("primary should not resume at 92% of its threshold")
	}
	setRate(s, wifi, 4_400_000) // 88%: below it
	if s.spilling {
		t.Fatal("primary should resume once it drops below 90% of its threshold")
	}
	if got := acquireN(s, 4); countBy(got, "Wi-Fi") != 4 {
		t.Fatalf("resumed primary should take new flows again: Wi-Fi=%d of 4", countBy(got, "Wi-Fi"))
	}
}

func TestPrimaryDownFallsBackToOthers(t *testing.T) {
	s, wifi, _ := primaryPair()
	s.SetPrimary("Wi-Fi", 40)
	s.SetState(wifi, Fam4, false)
	if got := countBy(acquireN(s, 4), "Mobile data"); got != 4 {
		t.Fatalf("with the primary down, flows should use the other network: Mobile data=%d of 4", got)
	}
	s.SetState(wifi, Fam4, true)
	if got := s.Acquire(nil); got != wifi {
		t.Fatalf("the primary should take flows again once it is back, got %s", got.Name)
	}
}

func TestPrimaryAbsentStopsSpilling(t *testing.T) {
	s, wifi, _ := primaryPair()
	s.SetPrimary("Wi-Fi", 40)
	setRate(s, wifi, 5_000_000)
	s.Update([]nics.Nic{nic("Mobile data", "10.0.0.2", 1)}) // Wi-Fi goes away
	s.mu.Lock()
	s.updatePrimary()
	s.mu.Unlock()
	if s.spilling {
		t.Fatal("a primary that is not present should not keep spilling")
	}
}

func TestPrimaryAloneKeepsTheFlowWhenNothingElseIsUp(t *testing.T) {
	s := NewScheduler([]nics.Nic{nic("Wi-Fi", "10.0.0.1", 1)})
	wifi := s.slots[0]
	s.SetState(wifi, Fam4, true)
	s.SetPrimary("Wi-Fi", 40)
	setRate(s, wifi, 9_000_000)
	if got := s.Acquire(nil); got != wifi {
		t.Fatalf("with no other network, the primary must keep the flow, got %s", got.Name)
	}
}

func TestPrimaryOffKeepsSpreadingEvenly(t *testing.T) {
	s, wifi, _ := primaryPair()
	s.SetPrimary("", 40)
	setRate(s, wifi, 9_000_000)
	if got := countBy(acquireN(s, 6), "Wi-Fi"); got != 3 {
		t.Fatalf("with primary mode off, flows should spread as before: Wi-Fi=%d of 6", got)
	}
}

func TestPrimaryBurstSendsSeventhToOthers(t *testing.T) {
	s, _, _ := primaryPair()
	s.SetPrimary("Wi-Fi", 40)
	for i := 1; i <= primaryBurst; i++ {
		if got := s.primarySkip("files.example", Fam4); got != "" {
			t.Fatalf("connection %d to one host should still be allowed on the primary, skip %q", i, got)
		}
	}
	if got := s.primarySkip("files.example", Fam4); got != "Wi-Fi" {
		t.Fatalf("the seventh connection to one host should leave the primary, skip %q", got)
	}
	if got := s.AcquireDest(Fam4, map[string]struct{}{"Wi-Fi": {}}, ""); got == nil || got.Name != "Mobile data" {
		t.Fatal("with the primary skipped, the burst's connection should take the other network")
	}
	if got := s.primarySkip("other.example", Fam4); got != "" {
		t.Fatalf("another host starts its own burst, skip %q", got)
	}
}

func TestPrimaryBurstWindowRestartsEachTick(t *testing.T) {
	s, wifi, _ := primaryPair()
	s.SetPrimary("Wi-Fi", 40)
	for range primaryBurst {
		s.primarySkip("files.example", Fam4)
	}
	setRate(s, wifi, 0) // re-evaluates primary mode, as a tick does, and ends the window
	if got := s.primarySkip("files.example", Fam4); got != "" {
		t.Fatalf("a new tick should start a new burst window, skip %q", got)
	}
}

func TestPrimaryBurstNeedsAnotherNetwork(t *testing.T) {
	s := NewScheduler([]nics.Nic{nic("Wi-Fi", "10.0.0.1", 1)})
	s.SetState(s.slots[0], Fam4, true)
	s.SetPrimary("Wi-Fi", 40)
	for range primaryBurst + 3 {
		if got := s.primarySkip("files.example", Fam4); got != "" {
			t.Fatalf("with no other network the primary must keep every connection, skip %q", got)
		}
	}
}

func TestPrimaryBurstOffWhenModeOff(t *testing.T) {
	s, _, _ := primaryPair()
	s.SetPrimary("", 40)
	for range primaryBurst + 3 {
		if got := s.primarySkip("files.example", Fam4); got != "" {
			t.Fatalf("with primary mode off nothing is skipped, skip %q", got)
		}
	}
}
