package main

import "math"

// updateEloLocked applies a pairwise ELO update where each seat's "place" is
// derived from how long it survived. Winners share place 1; losers are ranked
// by their death tick (later death = better place). Seats that died on the
// same tick share a place (head-on collisions, multiple disconnects).
// Caller holds Server.mu (ratings are player state); the board is quiescent.
//
// Internal filler bots are excluded from rating updates on both sides: they
// neither gain/lose Elo themselves nor count as opponents for humans, so
// games padded with bots can't be farmed for rating.
func (g *Game) updateEloLocked(winners []*Seat) {
	if len(g.seats) == 0 {
		return
	}
	place := g.placesLocked(winners)
	old := map[*Seat]float64{}
	for _, st := range g.seats {
		if st.player.InternalBot {
			continue
		}
		old[st] = st.player.Elo
	}
	opponents := len(old) - 1
	if opponents <= 0 {
		return
	}
	scale := 1.0 / float64(opponents)
	for _, st := range g.seats {
		if st.player.InternalBot {
			continue
		}
		delta := 0.0
		for _, opponent := range g.seats {
			if opponent == st || opponent.player.InternalBot {
				continue
			}
			var score float64
			switch {
			case place[st] < place[opponent]:
				score = 1.0
			case place[st] > place[opponent]:
				score = 0.0
			default:
				score = 0.5
			}
			expected := 1.0 / (1.0 + math.Pow(10, (old[opponent]-old[st])/400.0))
			delta += scale * eloKFactor * (score - expected)
		}
		st.player.Elo += delta
	}
}

// placesLocked ranks every non-bot seat: winners share place 1, losers are
// ordered by death tick (later death = better place), same-tick deaths share
// a place. Bots are skipped; both as ranked seats and as comparison peers;
// so the human field is ranked as if the bots weren't there.
func (g *Game) placesLocked(winners []*Seat) map[*Seat]int {
	won := map[*Seat]bool{}
	for _, st := range winners {
		won[st] = true
	}
	place := map[*Seat]int{}
	for _, st := range g.seats {
		if st.player.InternalBot {
			continue
		}
		if won[st] {
			place[st] = 1
			continue
		}
		better := 0
		for _, other := range g.seats {
			if other == st || other.player.InternalBot {
				continue
			}
			if won[other] || g.deathTick[other] > g.deathTick[st] {
				better++
			}
		}
		place[st] = 1 + better
	}
	return place
}

// survivalUtilitiesLocked computes each human seat's tie-aware survival
// utility u_i = (worse + 0.5*tied_other) / (N - 1) in [0, 1], excluding
// internal filler bots. Returns an empty map when fewer than two humans played
// (there are no human opponents to outlast).
func (g *Game) survivalUtilitiesLocked(winners []*Seat) map[*Seat]float64 {
	place := g.placesLocked(winners)
	n := len(place)
	if n < 2 {
		return nil
	}
	denom := float64(n - 1)
	out := make(map[*Seat]float64, n)
	for st, p := range place {
		worse := 0
		tied := 0
		for other, q := range place {
			if other == st {
				continue
			}
			if q > p {
				worse++
			} else if q == p {
				tied++
			}
		}
		out[st] = (float64(worse) + 0.5*float64(tied)) / denom
	}
	return out
}

// trueskillVW computes the truncated-Gaussian update factors v(t) = φ(t)/Φ(t)
// and w(t) = v(t)(v(t)+t) without catastrophic cancellation for large negative
// t (large upsets). Using Erfc(-t/sqrt(2)) preserves full float64 precision
// down to t ≈ -25; below that, the Mills ratio asymptotic expansion applies.
func trueskillVW(t float64) (v, w float64) {
	if t < -25.0 {
		v = -t - 1.0/t
		w = 1.0 - 1.0/(t*t)
		return v, w
	}
	cdf := 0.5 * math.Erfc(-t/math.Sqrt2)
	pdf := math.Exp(-t*t/2) / math.Sqrt(2*math.Pi)
	v = pdf / cdf
	w = v * (v + t)
	if w < 0 {
		w = 0
	} else if w > 1 {
		w = 1
	}
	return v, w
}

// updateTrueSkillLocked applies a free-for-all TrueSkill update using the
// pairwise approximation from the TrueSkill paper, normalized by the number of
// human opponents so large boards don't swing ratings or collapse variance
// disproportionately compared to small boards. Same-place pairs (co-deaths,
// joint wins) are skipped. Caller holds Server.mu; the board is quiescent.
func (g *Game) updateTrueSkillLocked(winners []*Seat) {
	if len(g.seats) == 0 {
		return
	}
	place := g.placesLocked(winners)
	type snap struct{ mu, sigma2 float64 }
	old := map[*Seat]snap{}
	for _, st := range g.seats {
		if st.player.InternalBot {
			continue
		}
		old[st] = snap{st.player.TsMu, st.player.TsSigma * st.player.TsSigma}
	}
	opponents := len(old) - 1
	if opponents <= 0 {
		return
	}
	scale := 1.0 / float64(opponents)
	for _, st := range g.seats {
		if st.player.InternalBot {
			continue
		}
		muP, s2P := old[st].mu, old[st].sigma2
		muDelta := 0.0
		sigmaDecay := 0.0
		for _, other := range g.seats {
			if other == st || other.player.InternalBot || place[st] == place[other] {
				continue
			}
			muQ, s2Q := old[other].mu, old[other].sigma2
			c2 := 2*tsBeta*tsBeta + s2P + s2Q
			c := math.Sqrt(c2)
			t, sign := (muP-muQ)/c, 1.0
			if place[st] > place[other] {
				t, sign = (muQ-muP)/c, -1.0
			}
			v, w := trueskillVW(t)
			muDelta += scale * sign * (s2P / c) * v
			sigmaDecay += scale * (s2P / c2) * w
		}
		muNew := muP + muDelta
		s2New := s2P * (1 - sigmaDecay)
		// Dynamics drift: bump variance so ratings stay responsive over time.
		s2New += tsTau * tsTau
		if s2New < 1e-6 {
			s2New = 1e-6
		}
		st.player.TsMu = muNew
		st.player.TsSigma = math.Sqrt(s2New)
	}
}
