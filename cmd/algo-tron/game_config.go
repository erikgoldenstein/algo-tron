package main

import "time"

const (
	baseTickrate        = 1
	maxTickrate         = 10
	tickIncreaseSeconds = 10
	firstTickGrace      = time.Second // extra time before a game's first tick

	// Hybrid board sizing: below constantDensityThreshold players, boards use
	// the classic 2N×2N sizing so small games stay snappy and familiar. At and
	// above the threshold (where 2N×2N reaches 4*12 = 48 cells/player), boards
	// switch seamlessly to constant-density even squares (~48 cells/player) so
	// large lobbies do not balloon into sparse marathons.
	constantDensityThreshold = 12
	targetCellsPerPlayer     = 4 * constantDensityThreshold // 48 cells/player at N >= 12

	// Invalid move assistance is deliberately finite: two consecutive assists
	// are allowed, then the connection is kicked. The cumulative budget grows
	// slowly with game length so a long game does not punish occasional jitter.
	invalidMoveConsecutiveLimit = 3
	invalidMoveBaseLimit        = 5
	invalidMovePercentOfTicks   = 10
)
