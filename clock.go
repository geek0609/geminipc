package main

import "time"

// clocks returns the time on two clocks. The first ignores changes to the clock of the computer, but on macOS and Linux
// it stops while the computer sleeps. The second is the clock of the computer, which goes on. Tests replace it.
var clocks = func() (steady, wall time.Time) {
	now := time.Now()
	return now, now.Round(0)
}

// elapsed is like time.Since, but counts time asleep, and setting the clock back doesn't shorten it.
// Use it and passed for everything that has to end after some time.
func elapsed(t time.Time) time.Duration {
	steady, wall := clocks()
	return max(steady.Sub(t), wall.Sub(t.Round(0)))
}

func passed(until time.Time) bool { return elapsed(until) >= 0 }
