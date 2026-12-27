package main

import (
	"time"
)

type disconnectSnapshot struct {
	reason string
	remote string
	at     time.Time
	age    time.Duration
	total  uint64
	streak uint64
}

func newSeat(g *Game, p *Player, id, x, y int) *Seat {
	st := &Seat{player: p, game: g, id: id, alive: true}
	st.setPos(x, y)
	return st
}

func (st *Seat) setPos(x, y int) {
	st.pos = Vec2{x, y}
	st.trail = append(st.trail, st.pos)
}

// consumeMoveLocked consumes st's queued move for the current tick, or
// accounts for a missing move and kicks the seat when its invalid-move budget
// is exhausted. A non-kicked MoveNone return tells the caller to resolve the
// clockwise fallback after all pre-move kicks have cleared their trails.
func (st *Seat) consumeMoveLocked(g *Game) (Move, bool) {
	if st.move == MoveNone {
		metricInvalidMoves.WithLabelValues("missing").Inc()
		st.invalidMoveStreak++
		st.invalidMoveTotal++
		if st.invalidMoveStreak >= invalidMoveConsecutiveLimit || st.invalidMoveTotal > maxInvalidMovesAllowed(g.tick) {
			g.kickInvalidMoveLocked(st)
			return MoveNone, true
		}
		st.player.send("error", "ERROR_NO_MOVE")
		return MoveNone, false
	}
	move := st.move
	st.move = MoveNone
	st.lastMove = move
	st.invalidMoveStreak = 0
	return move, false
}

func (st *Seat) readMoveLocked(g *Game) (Move, bool) {
	move, kicked := st.consumeMoveLocked(g)
	if kicked {
		return MoveNone, false
	}
	if move == MoveNone {
		// Resolve the fallback against the board as it exists before this
		// tick's movement/collision phase. The resulting position is then
		// included in the same tick frame as every other move.
		metricAssistedMoves.Inc()
		return g.fallbackMoveLocked(st), true
	}
	return move, true
}

func (st *Seat) winLocked()  { st.scoreTime = st.player.recordScoreLocked(st.game.server, 1) }
func (st *Seat) loseLocked() { st.scoreTime = st.player.recordScoreLocked(st.game.server, 0) }

// patchScoreRatingLocked writes the post-game rating onto the ScoreHistory
// entry this seat recorded at win/lose time. Matched by timestamp rather
// than index because the player may have died here, joined another board,
// and recorded further entries before this game ended. Two entries in the
// same millisecond would patch the later one; harmless, the values are
// near-identical. A bot's scoreTime is 0 (see recordScoreLocked) so the
// scan finds nothing; no-op for bots.
func (st *Seat) patchScoreRatingLocked(survival *float64) {
	h := st.player.ScoreHistory
	for i := len(h) - 1; i >= 0; i-- {
		if h[i].Time == st.scoreTime {
			h[i].Elo = st.player.Elo
			h[i].TsMu = st.player.TsMu
			h[i].TsSigma = st.player.TsSigma
			if survival != nil {
				u := *survival
				h[i].Survival = &u
			}
			return
		}
	}
}

// recordScoreLocked appends a win/lose entry and sends the matching packet.
// Returns the entry's timestamp so the seat can patch its rating at game
// end. Internal bots are skipped: they have no ScoreHistory to persist and
// no sink to receive the packet, so callers get scoreTime=0 and the later
// patch becomes a no-op.
func (p *Player) recordScoreLocked(s *Server, typ int) int64 {
	if p.InternalBot || p.transientDisconnected {
		return 0
	}
	now := time.Now().UnixMilli()
	p.ScoreHistory = append(p.ScoreHistory, Score{Type: typ, Time: now, Elo: p.Elo, TsMu: p.TsMu, TsSigma: p.TsSigma})
	s.markDirtyLocked(p)
	w, l := p.winsLosses()
	if typ == 1 {
		p.send("win", w, l)
	} else {
		p.send("lose", w, l)
	}
	return now
}

func (p *Player) winsLosses() (int, int) {
	p.trimScores()
	w, l := 0, 0
	for _, s := range p.ScoreHistory {
		if s.Type == 1 {
			w++
		} else {
			l++
		}
	}
	return w, l
}

// avgSurvival returns the player's mean survival utility in [0, 1] over games
// inside the rolling score window that recorded one, or nil if none exist.
func (p *Player) avgSurvival() *float64 {
	p.trimScores()
	var sum float64
	count := 0
	for _, s := range p.ScoreHistory {
		if s.Survival != nil {
			sum += *s.Survival
			count++
		}
	}
	if count == 0 {
		return nil
	}
	avg := sum / float64(count)
	return &avg
}

func (p *Player) passwordResetAllowed(now time.Time) bool {
	return p.conn == nil && p.sink.Load() == nil && p.seat.Load() == nil && !p.LastSeen.IsZero() && now.Sub(p.LastSeen) >= accountPasswordResetAfter
}

func (p *Player) trimScores() {
	cutoff := time.Now().Add(-scoreWindow).UnixMilli()
	kept := p.ScoreHistory[:0]
	for _, s := range p.ScoreHistory {
		if s.Time >= cutoff {
			kept = append(kept, s)
		}
	}
	p.ScoreHistory = kept
}

func trimScoreHistoryBefore(p *Player, cutoff int64) bool {
	kept := p.ScoreHistory[:0]
	for _, score := range p.ScoreHistory {
		if score.Time >= cutoff {
			kept = append(kept, score)
		}
	}
	changed := len(kept) != len(p.ScoreHistory)
	p.ScoreHistory = kept
	return changed
}

// send enqueues one packet on the player's sink. Safe to call from any
// goroutine under any lock (or none): the sink pointer is atomic and
// enqueue never blocks. A no-op while the player is disconnected.
func (p *Player) send(parts ...any) {
	if sink := p.sink.Load(); sink != nil {
		sink.enqueue(formatPacket(parts...))
	}
}

// tickInterval is the rate-limit accounting interval for this player: the
// tick interval of their own board, or 1s while unseated. Lock-free.
func (p *Player) tickInterval() time.Duration {
	if st := p.seat.Load(); st != nil {
		if ns := st.game.tickNs.Load(); ns > 0 {
			return time.Duration(ns)
		}
	}
	return time.Second
}

func (p *Player) recordDisconnect(reason, remote string, now time.Time) disconnectSnapshot {
	if reason == "" {
		reason = "unknown"
	}
	prevNs := p.lastDisconnectAtNs.Load()
	total := p.disconnectsTotal.Add(1)
	streak := uint64(1)
	if prevNs > 0 && now.Sub(time.Unix(0, prevNs)) <= disconnectRepeatWindow {
		streak = p.disconnectStreak.Add(1)
	} else {
		p.disconnectStreak.Store(streak)
	}
	p.lastDisconnectReason.Store(reason)
	p.lastDisconnectRemote.Store(remote)
	p.lastDisconnectAtNs.Store(now.UnixNano())
	return disconnectSnapshot{reason: reason, remote: remote, at: now, total: total, streak: streak}
}

func (p *Player) disconnectSnapshot(now time.Time) disconnectSnapshot {
	ns := p.lastDisconnectAtNs.Load()
	if ns == 0 {
		return disconnectSnapshot{}
	}
	at := time.Unix(0, ns)
	reason, _ := p.lastDisconnectReason.Load().(string)
	remote, _ := p.lastDisconnectRemote.Load().(string)
	return disconnectSnapshot{
		reason: reason,
		remote: remote,
		at:     at,
		age:    now.Sub(at),
		total:  p.disconnectsTotal.Load(),
		streak: p.disconnectStreak.Load(),
	}
}
