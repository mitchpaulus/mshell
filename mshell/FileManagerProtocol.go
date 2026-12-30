package main

// A cut belongs to one edit. A later cut at the same name is independent.
func retireCut(current, completed string) bool {
	return current == completed
}

// Count even a move that finished during Escape or left a backup.
// No later entry may start after a failure or cancellation.
func fmBatchStep(installed, failed, cancelled bool) (count, more bool) {
	return installed, installed && !failed && !cancelled
}
