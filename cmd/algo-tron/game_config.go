package main

import "time"

const (
	baseTickrate        = 1
	maxTickrate         = 10
	tickIncreaseSeconds = 10
	firstTickGrace      = time.Second // extra time before a game's first tick

	// Constant-density even-square boards: every board has even side length
	// (W = H = 2k) to preserve toroidal checkerboard parity while keeping
	// cells/player roughly uniform from small lobbies up to full 24-player games.
	targetCellsPerPlayer = 78
	minBoardDim          = 8

	// Invalid move assistance is deliberately finite: two consecutive assists
	// are allowed, then the connection is kicked. The cumulative budget grows
	// slowly with game length so a long game does not punish occasional jitter.
	invalidMoveConsecutiveLimit = 3
	invalidMoveBaseLimit        = 5
	invalidMovePercentOfTicks   = 10
)
