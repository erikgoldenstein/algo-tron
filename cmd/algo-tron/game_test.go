package main

import (
	"math"
	"testing"
	"time"
)

func TestNewGame(t *testing.T) {
	s := testServer(t)
	players := []*Player{
		{Username: "a", Elo: 1000},
		{Username: "b", Elo: 1000},
		{Username: "c", Elo: 1000},
	}
	g := newGame(s, players)

	wantDim := boardDimension(len(players))
	if g.width != wantDim || g.height != wantDim {
		t.Errorf("dimensions = %dx%d, want %dx%d", g.width, g.height, wantDim, wantDim)
	}
	for _, st := range g.seats {
		if !st.alive {
			t.Errorf("player %s should be alive after newGame", st.player.Username)
		}
		if st.player.seat.Load() != st {
			t.Errorf("player %s should point at its seat", st.player.Username)
		}
		if g.fields[st.pos.X][st.pos.Y] != st.id {
			t.Errorf("field at %v not set to player %s id %d", st.pos, st.player.Username, st.id)
		}
	}
}

func TestBoardDimensionEvenAndConstantDensity(t *testing.T) {
	anchors := map[int]int{
		1:  8,
		2:  12,
		3:  16,
		4:  18,
		8:  24,
		12: 30,
		16: 36,
		20: 40,
		24: 44,
	}
	for n, want := range anchors {
		if got := boardDimension(n); got != want {
			t.Errorf("boardDimension(%d) = %d, want %d", n, got, want)
		}
	}
	for n := 1; n <= 32; n++ {
		dim := boardDimension(n)
		if dim < minBoardDim || dim%2 != 0 {
			t.Errorf("boardDimension(%d) = %d, want even >= %d", n, dim, minBoardDim)
		}
	}
}

func TestSampleSpawnsMixedParityAndMinDistance(t *testing.T) {
	for n := 1; n <= 24; n++ {
		dim := boardDimension(n)
		spawns := sampleSpawns(n, dim, dim)
		if len(spawns) != n {
			t.Fatalf("n=%d: got %d spawns, want %d", n, len(spawns), n)
		}
		dMin := int(math.Sqrt(float64(dim*dim)/float64(n))) / 2
		if dMin < 4 {
			dMin = 4
		}
		even := 0
		seen := map[Vec2]bool{}
		for i, sp := range spawns {
			if sp.X < 0 || sp.X >= dim || sp.Y < 0 || sp.Y >= dim {
				t.Fatalf("n=%d: spawn %v out of bounds %dx%d", n, sp, dim, dim)
			}
			if seen[sp] {
				t.Fatalf("n=%d: duplicate spawn %v", n, sp)
			}
			seen[sp] = true
			if (sp.X+sp.Y)&1 == 0 {
				even++
			}
			for j := i + 1; j < len(spawns); j++ {
				if d := toroidalManhattan(sp, spawns[j], dim, dim); d < dMin {
					t.Fatalf("n=%d: spawns %v and %v distance %d < dMin %d", n, sp, spawns[j], d, dMin)
				}
			}
		}
		if even != n/2 {
			t.Errorf("n=%d: even spawns = %d, want %d", n, even, n/2)
		}
	}
}

func TestSampleSpawnsTightFallbackUnique(t *testing.T) {
	for _, n := range []int{12, 16} {
		spawns := sampleSpawns(n, 4, 4)
		if len(spawns) != n {
			t.Fatalf("n=%d on 4x4: got %d spawns", n, len(spawns))
		}
		seen := map[Vec2]bool{}
		for _, sp := range spawns {
			if seen[sp] {
				t.Fatalf("n=%d on 4x4: duplicate spawn %v", n, sp)
			}
			seen[sp] = true
		}
	}
}

func TestTickRateForElapsedCapped(t *testing.T) {
	cases := []struct {
		elapsed time.Duration
		want    int
	}{
		{-5 * time.Second, baseTickrate},
		{0, 1},
		{9 * time.Second, 1},
		{10 * time.Second, 2},
		{50 * time.Second, 6},
		{90 * time.Second, maxTickrate},
		{5 * time.Minute, maxTickrate},
	}
	for _, c := range cases {
		if got := tickRateForElapsed(c.elapsed); got != c.want {
			t.Errorf("tickRateForElapsed(%v) = %d, want %d", c.elapsed, got, c.want)
		}
	}
}
