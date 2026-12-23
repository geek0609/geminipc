package main

import "fmt"

// awake is a request to the system not to go to sleep from being idle. The system drops it when geminipc ends
// for any reason, so it never outlives geminipc, and no setting of the computer is changed.
type awake struct {
	note  string          // what can still put this computer to sleep, besides the lid and the user
	stop  func()          // drops the request
	ended <-chan struct{} // closed when the request is gone, or nil when that can't happen before geminipc ends
}

// awakeLines says in the window whether --keep-awake works. It must never say that it's on when it isn't.
func awakeLines(a awake, err error) string {
	if err != nil {
		return fmt.Sprintf("%s %s. This computer can still go to sleep.", styled("1;31", "--keep-awake is not on:"), visible(err.Error()))
	}
	text := styled("1", "--keep-awake is on.") + " This computer doesn't go to sleep from being idle. That uses more battery.\n" +
		"  Closing the lid or choosing Sleep can still put it to sleep."
	if a.note != "" {
		text += "\n  " + a.note
	}
	return text
}
