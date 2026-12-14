package main

import "time"

const (
	viewWriteTimeout      = 250 * time.Millisecond
	viewSinkBuf           = 16 // pending delta messages per viewer before we kick them
	maxViewClients        = 512
	viewWSRateBurst       = 20
	viewWSRatePerSec      = 5.0
	httpReadHeaderTimeout = 10 * time.Second
	httpIdleTimeout       = 60 * time.Second
)
