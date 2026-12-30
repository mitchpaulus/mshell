package main

// A cut belongs to one edit. A later cut at the same name is independent.
func retireCut(current, completed string) bool {
	return current == completed
}

// fmBatchStep accounts for one entry of a paste. A cut leaves the clipboard
// unless its entry is known to have stayed. Otherwise the next paste could
// move whatever has that name by then. Only an entry that is known to have
// moved counts as pasted, also if it did so during Escape or left something
// behind. No later entry may start after a failure or cancellation.
func fmBatchStep(outcome fmOutcome, failed, cancelled bool) (retire, count, more bool) {
	count = outcome == fmMoved
	return outcome != fmStayed, count, count && !failed && !cancelled
}
