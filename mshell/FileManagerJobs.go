package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"
)

// A command can suspend in the middle of a binding (including between
// conflict questions). Only its I/O runs elsewhere. Workers receive paths
// and other immutable inputs, never the file manager or the terminal.
// Bound the number abandoned in non-interruptible system calls.
var fmJobSlots = make(chan struct{}, 16)

func fmWork[T any](fm *FileManager, work func(context.Context) T) (T, bool) {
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
	done := make(chan struct{})
	var result T
	go func() {
		defer close(done)
		defer func() { <-fmJobSlots }()
		result = work(ctx)
	}()
	if !fm.waitJob(done, nil) {
		return zero, false
	}
	return result, true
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
				fm.statusMsg = "Stopped waiting. An operation already started may still finish."
				fm.queued = nil
				if t.EscOf != 0 {
					fm.queued = []TerminalToken{KeyToken{Code: t.EscOf}}
				}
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
	fm.statusMsg, fm.unseen = message, true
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
	err, ok := fmWork(fm, work)
	if !ok {
		return false
	}
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			fm.fail(label + ": " + err.Error())
		}
		return false
	}
	return true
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

// Never truncate the destination of a copy in progress. Cancellation or
// loss of the source leaves the previous file intact. Only regular files
// are opened: opening a FIFO might never return.
func copyForPaste(ctx context.Context, src, dest string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	info, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(src)
		if err != nil {
			return err
		}
		return os.Symlink(target, dest)
	}
	if info.IsDir() {
		realSrc, err := filepath.EvalSymlinks(src)
		if err != nil {
			return err
		}
		parent, err := filepath.EvalSymlinks(filepath.Dir(dest))
		if err != nil {
			return err
		}
		if rel, err := filepath.Rel(realSrc, parent); err == nil && (rel == "." || filepath.IsLocal(rel)) {
			return errors.New("cannot copy a directory into itself")
		}
		if err := os.Mkdir(dest, info.Mode().Perm()); err != nil {
			if existing, e := os.Lstat(dest); e != nil || !existing.IsDir() || os.SameFile(existing, info) {
				return err
			}
		}
		entries, err := os.ReadDir(src)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if err := copyForPaste(ctx, filepath.Join(src, entry.Name()), filepath.Join(dest, entry.Name())); err != nil {
				return err
			}
		}
		return nil
	}
	if !info.Mode().IsRegular() {
		return errors.New("cannot copy a special file")
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.CreateTemp(filepath.Dir(dest), ".fm-copy-*")
	if err != nil {
		return err
	}
	defer os.Remove(out.Name())
	_, err = io.Copy(out, fmCopyReader{ctx, in})
	if err == nil {
		err = out.Chmod(info.Mode().Perm())
	}
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return os.Rename(out.Name(), dest)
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
