package engine

// Primary mode makes one network the first choice for new connections. It takes every new flow
// while the traffic net-merge carries over it is below a threshold, typically the speed of its plan.
// Once it reaches the threshold, new flows go to the other networks. The primary takes new flows
// again only when its traffic falls below primaryResume times the threshold, so the choice does not
// flap every tick.
//
// The mode decides only where a new flow starts. A flow that is already open stays where it is, as
// everywhere else in the engine: one connection always stays on one network.

// primaryResume is the fraction of the threshold the primary must drop below before it takes new
// flows again.
const primaryResume = 0.9

// primaryBurst is how many new connections one host may get in a tick (a second) and still go to the
// primary. Browsers open at most six connections to a host, so a seventh in the same second comes from a
// download manager splitting a file. Its parts start before any traffic has reached the threshold, so
// the rate alone cannot hold them back; from the seventh on, they go to the other networks.
const primaryBurst = 6

// primarySkip is called for every new TCP connection, before it is placed. It counts the connection
// and returns the primary's name when the connection is past the host's burst and another network that
// has an address of family f can take it. The caller keeps the connection off the returned network. It
// returns "" otherwise, including when primary mode is off. The caller does not hold s.mu.
func (s *Scheduler) primarySkip(host string, f Family) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.primary == "" {
		return ""
	}
	if s.hosts == nil {
		s.hosts = map[string]int{}
	}
	s.hosts[host]++
	if s.hosts[host] <= primaryBurst {
		return ""
	}
	for _, sl := range s.slots {
		if sl.present && sl.key != s.primary && sl.ip(f) != nil {
			return s.primary
		}
	}
	return ""
}

// SetPrimary makes the network called name the primary, with mbitPerSec as its threshold in Mbit/s.
// An empty name or a threshold that is not above 0 turns the mode off.
func (s *Scheduler) SetPrimary(name string, mbitPerSec float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.primary, s.primaryBps, s.spilling = "", 0, false
	if name != "" && mbitPerSec > 0 {
		s.primary, s.primaryBps = name, mbitPerSec*bytesPerMbit
	}
}

// preferPrimary narrows the pool for a new flow in primary mode. While the primary is under its
// threshold it gets the flow alone; once it is at the threshold, the other networks get it. When the
// primary is not in the pool (it is down, was skipped after a failed dial, or the mode is off), the
// pool is returned unchanged. If nothing else is usable, the primary keeps the flow. The caller holds
// s.mu.
func (s *Scheduler) preferPrimary(pool []*Slot) []*Slot {
	if s.primary == "" {
		return pool
	}
	var prim *Slot
	for _, sl := range pool {
		if sl.key == s.primary {
			prim = sl
		}
	}
	if prim == nil {
		return pool
	}
	if !s.spilling {
		return []*Slot{prim}
	}
	others := make([]*Slot, 0, len(pool)-1)
	for _, sl := range pool {
		if sl != prim {
			others = append(others, sl)
		}
	}
	if len(others) == 0 {
		return []*Slot{prim}
	}
	return others
}

// updatePrimary sets whether the primary is at its threshold, from the throughput net-merge carries
// over it in both directions and both families, as sampled by the last Tick. A primary that is not
// present has no traffic, so it starts fresh when it comes back. The caller holds s.mu.
func (s *Scheduler) updatePrimary() {
	clear(s.hosts) // a tick starts a new one-second burst window for primarySkip
	if s.primary == "" {
		s.spilling = false
		return
	}
	var rate float64
	for _, sl := range s.slots {
		if sl.key == s.primary && sl.present {
			rate = sl.rateIn[Fam4] + sl.rateIn[Fam6] + sl.rateOut[Fam4] + sl.rateOut[Fam6]
		}
	}
	switch {
	case rate >= s.primaryBps:
		s.spilling = true
	case rate < primaryResume*s.primaryBps:
		s.spilling = false
	}
}
