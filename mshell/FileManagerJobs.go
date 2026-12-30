package main

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"
)

// A command can suspend in the middle of a binding (including between
// conflict questions). Only its I/O runs elsewhere. Workers receive paths
// and other immutable inputs, never the file manager or the terminal.
// Bound the number abandoned in non-interruptible system calls.
var fmJobSlots = make(chan struct{}, 16)

func fmWork[T any](fm *FileManager, work func(context.Context) T) (T, bool) {
	return fmRunJob(fm, work, false, nil)
}

// A mutation may spend a long time reading or staging before its first
// public rename. Cancellation and the worker cross this boundary in
// opposite order. Either the UI waits or the worker observes cancellation.
type fmMutationContext struct {
	context.Context
	started atomic.Bool
	publishing func(*fmPublication) // for tests, on the worker
}

// A read can be abandoned. When it returns handles, release them even if
// Escape won the race. A mutation must deliver its result exactly once.
func fmRunJob[T any](fm *FileManager, work func(context.Context) T, mutation bool, abandon func()) (T, bool) {
	var zero T
	if fm.cancelled || fm.quit {
		return zero, false
	}
	select {
	case fmJobSlots <- struct{}{}:
	default:
		fm.fail("Too many file operations are still waiting.")
		fm.cancelled = true
		return zero, false
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var job *fmMutationContext
	if mutation {
		job = &fmMutationContext{Context: ctx, publishing: fm.publishing}
		ctx = job
	}
	if fm.reader != nil && fm.observe != nil {
		fm.observe() // before the worker can publish
	}
	done := make(chan struct{})
	var result T
	go func() {
		defer close(done)
		defer func() { <-fmJobSlots }()
		result = work(ctx)
	}()
	if !fm.waitJob(done, nil) {
		cancel()
		if job == nil || !job.started.Load() {
			if abandon != nil {
				go func() {
					<-done
					abandon()
				}()
			}
			return zero, false
		}
		fm.finishMutation(done)
	}
	return result, true
}

// Escape requests cancellation but cannot decide the result of a rename
// already in the kernel. Keep serving display events until it settles.
// Discard type-ahead here just as at the original cancellation boundary.
func (fm *FileManager) finishMutation(done <-chan struct{}) {
	select {
	case <-done:
		return
	default:
	}
	if fm.hasTerminal {
		fm.fail("Stopping. Waiting for the filesystem to finish.")
		fm.render()
	}
	for fm.reader != nil && !fm.quit {
		select {
		case <-done:
			return
		default:
		}
		if fm.input.i >= fm.input.n {
			if !fm.event(done) {
				continue
			}
			n, err := fm.reader.read(fm.input.array)
			if err != nil {
				fm.quit, fm.quitNoCd = true, true
				break
			}
			fm.input.i, fm.input.n = 0, n
			if n == 0 {
				continue
			}
		}
		token, err := fm.readToken()
		if _, eof := token.(EofTerminalToken); eof || err != nil {
			fm.quit, fm.quitNoCd = true, true
			break
		}
	}
	<-done
}

// waitJob keeps serving events until the command can continue. Keys that
// would start another command are replayed in order. Do not call the key
// resolver recursively: it still owns the current binding's snapshots.
func (fm *FileManager) waitJob(done <-chan struct{}, ready func() bool) bool {
	if fm.reader == nil {
		select {
		case <-done:
			return true
		case <-fm.quoteLimit:
			fm.cancelled = true
			return false
		}
	}
	if done == nil && fm.observe != nil {
		fm.observe()
	}
	if ready != nil && ready() {
		return true
	}
	// A paste can do thousands of quick calls. Draw a busy message only
	// when the wait lasts long enough to be visible.
	notice := time.NewTimer(60 * time.Millisecond)
	fm.jobNotice = notice.C
	defer func() {
		notice.Stop()
		fm.jobNotice, fm.busy = nil, false
	}()
	for !fm.quit && !fm.cancelled {
		select {
		case <-done:
			return true
		default:
		}
		if ready != nil && ready() {
			return true
		}
		if fm.input.i >= fm.input.n {
			if !fm.event(done) {
				continue
			}
			n, err := fm.reader.read(fm.input.array)
			if err != nil {
				fm.quit, fm.quitNoCd = true, true
				break
			}
			fm.input.i, fm.input.n = 0, n
			if n == 0 {
				continue
			}
		}
		token, err := fm.readToken()
		if _, eof := token.(EofTerminalToken); eof || err != nil {
			fm.quit, fm.quitNoCd = true, true
			break
		}
		if key, ok := keyOfToken(token); ok {
			// Escape and the following key can share a terminal read.
			t, _ := token.(KeyToken)
			if key == NamedEscape || t.EscOf != 0 && !fm.keyUsed(key) {
				fm.cancelled = true
				fm.fail("Stopped waiting. An operation already started may still finish.")
				fm.queued = nil
				return false
			}
			if fm.busyKey(key) {
				continue
			}
		} else if _, paste := token.(PasteToken); !paste {
			continue // a terminal reply or an unknown sequence
		}
		if len(fm.queued) < 1024 {
			fm.queued = append(fm.queued, token)
			if fm.observe != nil {
				fm.observe()
			}
		} else {
			fm.statusMsg = "Too many keys waiting. Press Escape to cancel."
		}
	}
	// Never replay a cancelled operation's typeahead in another directory.
	fm.queued = nil
	return false
}

// fail says why something the user asked for was not done. A quit that was
// typed before the message is drawn does not close the screen on it.
func (fm *FileManager) fail(message string) {
	fm.statusMsg, fm.failure = message, &fmReceipt{message: message}
}

// loneOp is the op of a binding that is one key and one op.
func (fm *FileManager) loneOp(key KeyCode) (op fmOp, ok bool) {
	nodes := fm.bindingTable().tries[fmModeNormal].nodes
	i, ok := nodes[0].next[key]
	if !ok {
		return op, false
	}
	e := nodes[i].entry
	if e == nil || e.idleBefore != 0 || e.fn != nil || len(e.ops) != 1 || len(nodes[i].next) != 0 {
		return op, false
	}
	return e.ops[0], true
}

// canLeave reports whether quitting or going to the parent may cut short
// what is waiting: only when that, and every key queued behind it, just
// moves around. Anything else the user asked for is finished first, or
// stopped with Escape (formal-ver/file-manager/FileOps.tla).
func (fm *FileManager) canLeave() bool {
	if !fm.onlyMoving {
		return false
	}
	for _, token := range fm.queued {
		key, ok := keyOfToken(token)
		if !ok {
			return false
		}
		if op, ok := fm.loneOp(key); !ok || !op.isMove() {
			return false
		}
	}
	return true
}

// busyKey handles a key that need not wait for the command under way. The
// others are queued.
func (fm *FileManager) busyKey(key KeyCode) bool {
	if fm.mode != fmModeNormal {
		return false
	}
	op, ok := fm.loneOp(key)
	if !ok || (op.ends() || op.kind == fmOpParent) && !fm.canLeave() {
		return false
	}
	switch {
	case op.ends():
		fm.runOp(op, key)
	case op.kind == fmOpParent:
		fm.goParent()
		fm.cancelled = true
	case op.kind == fmOpReload:
		fm.reload()
		fm.refresh()
	case op.isMove() && fm.busy && fm.quoteKeys == nil && !fm.listing.loading && len(fm.queued) == 0:
		fm.runOp(op, key)
		fm.refresh()
	default:
		return false
	}
	return true
}

// Only actions that use the new entries depend on the initial read. In
// particular, a second navigation or quit never waits for a dead mount.
func (fm *FileManager) needListing() bool {
	if !fm.listing.loading || fm.reader == nil {
		return true
	}
	return fm.waitJob(nil, func() bool { return !fm.listing.loading })
}

func (fm *FileManager) fileOp(label string, work func(context.Context) error) bool {
	return fm.doFileOp(label, work, false, nil)
}

func (fm *FileManager) doFileOp(label string, work func(context.Context) error, mutation bool, abandon func()) bool {
	err, ok := fmRunJob(fm, work, mutation, abandon)
	if !ok {
		return false
	}
	if err != nil {
		if abandon != nil {
			abandon()
		}
		fm.fail(label + ": " + err.Error())
		return false
	}
	if mutation && fm.cancelled {
		fm.fail(label + " finished before cancellation took effect.")
	}
	return true
}

// moveJob is doFileOp for an operation that moves an entry. It also returns
// what became of the entry, since a failure does not tell.
func (fm *FileManager) moveJob(label string, work func(context.Context) (fmOutcome, error)) (outcome fmOutcome, ok bool) {
	type result struct {
		outcome fmOutcome
		err     error
	}
	r, ran := fmRunJob(fm, func(ctx context.Context) result {
		outcome, err := work(ctx)
		return result{outcome, err}
	}, true, nil)
	if !ran {
		return fmStayed, false // it never started
	}
	if r.err != nil {
		fm.fail(label + ": " + r.err.Error())
		return r.outcome, false
	}
	if fm.cancelled {
		fm.fail(label + " finished before cancellation took effect.")
	}
	return r.outcome, true
}

func (fm *FileManager) openable(path string) bool {
	return fm.fileOp("Open", func(ctx context.Context) error {
		info, err := os.Stat(path)
		if err == nil && !info.Mode().IsRegular() {
			return errors.New("not a regular file")
		}
		return err
	})
}

// Copy into a new directory. Its children get no overwrite permission.
func copyForPaste(ctx context.Context, src, dest string) error {
	parent, err := fmStat(filepath.Dir(dest))
	if err != nil {
		return err
	}
	return (fmDestination{path: dest, parent: parent}).copyFrom(ctx, src)
}

func (d fmDestination) copyFrom(ctx context.Context, src string) error {
	return d.copyEntry(ctx, src, nil)
}

func (d fmDestination) copyEntry(ctx context.Context, src string, expected os.FileInfo) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	info, err := fmLstat(src)
	if err != nil {
		return err
	}
	if expected != nil && !os.SameFile(expected, info) {
		return errFmChanged
	}
	if info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		if err := d.checkParent(); err != nil {
			return err
		}
		if info.IsDir() {
			realSrc, err := filepath.EvalSymlinks(src)
			if err != nil {
				return err
			}
			parent, err := filepath.EvalSymlinks(filepath.Dir(d.path))
			if err != nil {
				return err
			}
			if rel, err := filepath.Rel(realSrc, parent); err == nil && (rel == "." || filepath.IsLocal(rel)) {
				return errors.New("cannot copy a directory into itself")
			}
			if d.replace != nil {
				if !d.replace.IsDir() || os.SameFile(info, d.replace) || !sameEntry(d.path, d.replace) {
					return errFmChanged
				}
				return copyChildren(ctx, src, d.path, d.replace, true, d.kept)
			}
		}
		if !info.IsDir() {
			return d.copyLink(ctx, src, info)
		}
		// Stage a new tree beside its final name. An incomplete one never
		// has that name. It must not change parents: that takes write
		// permission on the directory itself.
		tmp, err := os.MkdirTemp(filepath.Dir(d.path), ".fm-stage-*")
		if err != nil {
			return err
		}
		stage, err := fmLstat(tmp)
		if err != nil {
			return err
		}
		defer func() {
			if sameEntry(tmp, stage) {
				removeStagedTree(tmp)
			}
		}()
		if err := copyChildren(ctx, src, tmp, stage, false, nil); err != nil {
			return err
		}
		if err := os.Chmod(tmp, info.Mode().Perm()); err != nil {
			return err
		}
		if !sameEntry(src, info) {
			return errFmChanged
		}
		_, err = d.publish(ctx, tmp, stage, true)
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("cannot copy a special file")
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	actual, err := in.Stat()
	if err != nil || !os.SameFile(actual, info) {
		return errFmChanged
	}
	return d.stage(ctx, info.Mode(), func(out *os.File) error {
		_, err := io.Copy(out, fmCopyReader{ctx, in})
		return err
	})
}

// copyLink makes a symlink under a random name, and then publishes it.
func (d fmDestination) copyLink(ctx context.Context, src string, info os.FileInfo) error {
	target, err := os.Readlink(src)
	if err != nil {
		return err
	}
	tmp := filepath.Join(filepath.Dir(d.path), ".fm-copy-"+rand.Text())
	if d.replace != nil {
		tmp = fmAsideName(d.path) // see stage
	}
	if err := os.Symlink(target, tmp); err != nil {
		return err
	}
	link, err := fmLstat(tmp)
	if err != nil {
		return err
	}
	err = errFmChanged
	if sameEntry(src, info) {
		_, err = d.publish(ctx, tmp, link, true)
	}
	if err != nil && sameEntry(tmp, link) {
		os.Remove(tmp)
	}
	return err
}

// removeStagedTree removes a copy that was not finished. Directories in it
// can have the permissions of the original already.
func removeStagedTree(dir string) {
	filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if entry != nil && entry.IsDir() {
			os.Chmod(path, 0700)
		}
		return nil
	})
	os.RemoveAll(dir)
}

func copyChildren(ctx context.Context, src, dest string, parent os.FileInfo, merge bool, kept *[]string) error {
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !sameEntry(dest, parent) {
			return errFmChanged
		}
		from, to := filepath.Join(src, entry.Name()), filepath.Join(dest, entry.Name())
		child := fmDestination{path: to, parent: parent, kept: kept}
		var pins fmPins
		if merge {
			// Only a confirmed directory overwrite permits merging.
			old, e := pins.entry(to)
			if e != nil && !errors.Is(e, os.ErrNotExist) {
				pins.close()
				return e
			}
			child.replace = old
		}
		err := child.copyFrom(ctx, from)
		pins.close()
		if err != nil {
			return err
		}
	}
	return nil
}

type fmCopyReader struct {
	ctx context.Context
	src io.Reader
}

func (r fmCopyReader) Read(b []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.src.Read(b)
}
