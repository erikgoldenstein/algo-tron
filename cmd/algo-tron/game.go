package main

import (
	"context"
	"log/slog"
	"math"
	"math/rand/v2"
	"time"
)

// statsLoop emits one slog.Info line per minute summarizing live load: the
// connected player count, viewer count, running boards, and the last tick's
// build + fanout durations (from tickLocked atomics). Cheap to add, and the
// only way to spot per-tick regressions on the live server without rerunning
// the benchmarks. Skips emitting while idle (no game) to keep logs quiet.
func (s *Server) statsLoop(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	s.updateDisconnectStats() // populate gauges at boot instead of waiting a minute
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.updateDisconnectStats()
			s.mu.Lock()
			players := len(s.players)
			viewers := len(s.viewClients)
			boards := len(s.games)
			s.mu.Unlock()
			if boards == 0 {
				continue
			}
			slog.Info("stats",
				"boards", boards,
				"players", players,
				"viewers", viewers,
				"tick_ms", time.Duration(s.tickDurNs.Load()).Milliseconds(),
				"fanout_ms", time.Duration(s.fanoutDurNs.Load()).Milliseconds(),
			)
		}
	}
}

// boardDimension returns an even-sided square dimension (W = H = 2k) to
// preserve toroidal checkerboard parity. Below constantDensityThreshold (12)
// players it uses the classic 2*players scaling; at 12+ players it transitions
// continuously into constant-density scaling (~48 cells/player), where both
// curves meet at 12 players -> 24x24.
func boardDimension(players int) int {
	if players <= 0 {
		return 0
	}
	if players < constantDensityThreshold {
		return players * 2
	}
	return 2 * int(math.Round(math.Sqrt(float64(players*targetCellsPerPlayer))/2))
}

func toroidalManhattan(a, b Vec2, w, h int) int {
	dx := a.X - b.X
	if dx < 0 {
		dx = -dx
	}
	if w-dx < dx {
		dx = w - dx
	}
	dy := a.Y - b.Y
	if dy < 0 {
		dy = -dy
	}
	if h-dy < dy {
		dy = h - dy
	}
	return dx + dy
}

// targetSpawnDistance returns the target pairwise toroidal Manhattan spacing
// for n players on a w×h board: 4+ on boards with >= 20 cells/player (N >= 5),
// 3 on tighter small boards (N = 2..4) where opposite-parity spacing of 4 is
// geometrically impossible or forces a rigid lattice, and 0 for solo boards.
func targetSpawnDistance(n, w, h int) int {
	if n <= 1 || w <= 0 || h <= 0 {
		return 0
	}
	areaPerPlayer := (w * h) / n
	dMin := int(math.Sqrt(float64(areaPerPlayer))) / 2
	if areaPerPlayer >= 20 {
		if dMin < 4 {
			dMin = 4
		}
	} else if dMin < 3 {
		dMin = 3
	}
	maxOddDist := w/2 + h/2 - 1
	if maxOddDist > 0 && dMin > maxOddDist {
		dMin = maxOddDist
	}
	return dMin
}

// sampleSpawns places n players on a w×h toroidal board with exact checkerboard
// parity balance (floor(n/2) even, ceil(n/2) odd) and pairwise toroidal
// Manhattan distance >= targetSpawnDistance(n, w, h) (gracefully relaxing if
// called on an unusually cramped board).
func sampleSpawns(n, w, h int) []Vec2 {
	if n <= 0 || w <= 0 || h <= 0 {
		return nil
	}
	dMin := targetSpawnDistance(n, w, h)
	targetEven := n / 2
	parities := make([]int, n)
	for i := targetEven; i < n; i++ {
		parities[i] = 1
	}

	spawns := make([]Vec2, 0, n)
	for {
		for attempt := 0; attempt < 250; attempt++ {
			spawns = spawns[:0]
			rand.Shuffle(len(parities), func(i, j int) { parities[i], parities[j] = parities[j], parities[i] })
			ok := true
			for _, wantParity := range parities {
				placed := false
				for tries := 0; tries < 200; tries++ {
					cand := Vec2{X: rand.IntN(w), Y: rand.IntN(h)}
					if (cand.X+cand.Y)&1 != wantParity {
						continue
					}
					farEnough := true
					for _, prev := range spawns {
						if toroidalManhattan(cand, prev, w, h) < dMin {
							farEnough = false
							break
						}
					}
					if farEnough {
						spawns = append(spawns, cand)
						placed = true
						break
					}
				}
				if !placed {
					ok = false
					break
				}
			}
			if ok {
				return spawns
			}
		}
		if dMin <= 2 {
			// Fallback for extraordinarily cramped boards: distinct cells
			// with parity balance when space permits.
			var evenCells, oddCells []Vec2
			for y := 0; y < h; y++ {
				for x := 0; x < w; x++ {
					p := Vec2{X: x, Y: y}
					if (x+y)&1 == 0 {
						evenCells = append(evenCells, p)
					} else {
						oddCells = append(oddCells, p)
					}
				}
			}
			rand.Shuffle(len(evenCells), func(i, j int) { evenCells[i], evenCells[j] = evenCells[j], evenCells[i] })
			rand.Shuffle(len(oddCells), func(i, j int) { oddCells[i], oddCells[j] = oddCells[j], oddCells[i] })
			spawns = spawns[:0]
			for i := 0; i < targetEven && i < len(evenCells); i++ {
				spawns = append(spawns, evenCells[i])
			}
			for i := 0; len(spawns) < n && i < len(oddCells); i++ {
				spawns = append(spawns, oddCells[i])
			}
			for i := targetEven; len(spawns) < n && i < len(evenCells); i++ {
				spawns = append(spawns, evenCells[i])
			}
			rand.Shuffle(len(spawns), func(i, j int) { spawns[i], spawns[j] = spawns[j], spawns[i] })
			return spawns
		}
		dMin--
	}
}

func newGame(s *Server, players []*Player) *Game {
	rand.Shuffle(len(players), func(i, j int) { players[i], players[j] = players[j], players[i] })
	dim := boardDimension(len(players))
	g := &Game{server: s, id: randID(), lobby: defaultLobbyName, width: dim, height: dim, startTime: time.Now(), deathTick: map[*Seat]int{}}
	g.fields = make([][]int, g.width)
	for x := range g.fields {
		g.fields[x] = make([]int, g.height)
		for y := range g.fields[x] {
			g.fields[x][y] = -1
		}
	}
	spawns := sampleSpawns(len(players), g.width, g.height)
	for i, p := range players {
		sp := spawns[i]
		st := newSeat(g, p, i, sp.X, sp.Y)
		g.seats = append(g.seats, st)
		p.seat.Store(st)
		g.fields[sp.X][sp.Y] = i
	}
	return g
}

func (g *Game) startLocked() {
	slog.Info("game start", "id", g.id, "players", len(g.seats), "width", g.width, "height", g.height)
	for _, st := range g.seats {
		st.player.send("game", g.width, g.height, st.id)
	}
	g.mu.Lock()
	frame := append(g.snapshotFrameLocked(), "tick\n"...)
	g.broadcastAliveLocked(frame)
	g.mu.Unlock()
	g.server.broadcastBoardsLocked()
	g.server.bgWG.Add(1)
	go func() {
		defer g.server.bgWG.Done()
		g.run()
	}()
}

// snapshotFrameLocked builds the start-style wire frame describing every
// alive seat: player lines first, then pos lines.
func (g *Game) snapshotFrameLocked() []byte {
	frame := make([]byte, 0, len(g.seats)*32)
	for _, st := range g.seats {
		if st.alive {
			frame = appendPlayer(frame, st.id, st.player.Username)
		}
	}
	for _, st := range g.seats {
		if st.alive {
			frame = appendPos(frame, st.id, st.pos.X, st.pos.Y)
		}
	}
	return frame
}

// resyncLocked re-sends the game header and board snapshot to one bot that
// reconnected while its seat is still alive (only possible within one tick
// of the disconnect; killDisconnectedLocked kills the seat otherwise), so
// the bot can reorient. Trails cannot be replayed; the wire protocol has
// no message for them; but a reconnect this fast usually still has its
// own state. No "tick" line: the next regular tick prompts the move.
func (g *Game) resyncLocked(st *Seat) {
	st.player.send("game", g.width, g.height, st.id)
	if sink := st.player.sink.Load(); sink != nil {
		sink.enqueue(g.snapshotFrameLocked())
	}
}
