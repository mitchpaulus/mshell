package main

// Each nonterminal state is the next filesystem action. The interpreter
// reports success or failure and never picks the recovery sequence.
// TestFmCommitTable exports every transition for the Rocq proof.
type fmCommitStep uint8

const (
	fmStart fmCommitStep = iota
	fmSave
	fmCheckSaved
	fmCapture
	fmCheckIncoming
	fmPublish
	fmRestoreSource
	fmRestoreDestination
	fmCleanup
	fmInstalled
	fmRejected
)

func (step fmCommitStep) next(replace, ok bool) fmCommitStep {
	switch step {
	case fmStart:
		if replace {
			return fmSave
		}
		return fmCapture
	case fmSave:
		if ok {
			return fmCheckSaved
		}
		return fmRejected
	case fmCheckSaved:
		if ok {
			return fmCapture
		}
		return fmRestoreDestination
	case fmCapture:
		if ok {
			return fmCheckIncoming
		}
	case fmCheckIncoming:
		if ok {
			return fmPublish
		}
		return fmRestoreSource
	case fmPublish:
		if !ok {
			return fmRestoreSource
		}
		if replace {
			return fmCleanup
		}
		return fmInstalled
	case fmRestoreSource:
		// Even a failed source restore must not skip the other restore.
	case fmRestoreDestination, fmRejected:
		return fmRejected
	case fmCleanup, fmInstalled:
		// Failure to remove an authorized backup is a warning after commit.
		return fmInstalled
	default:
		panic("unknown file manager commit step")
	}
	if replace {
		return fmRestoreDestination
	}
	return fmRejected
}

// A cut belongs to one edit. A later cut at the same name is independent.
func retireCut(current, completed string) bool {
	return current == completed
}

// Count even a move that finished during Escape or left a backup.
// No later entry may start after a failure or cancellation.
func fmBatchStep(installed, failed, cancelled bool) (count, more bool) {
	return installed, installed && !failed && !cancelled
}
