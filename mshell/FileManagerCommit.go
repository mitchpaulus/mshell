package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// The only decisions that can publish a staged file or move an entry.
// formal-ver/file-manager checks every input to this function.
type fmDecision uint8

const (
	fmStopCommit fmDecision = iota
	fmWrongTarget
	fmConflict
	fmCreate
	fmReplace
)

func decideCommit(cancelled, sameTarget, exists, authorized bool) fmDecision {
	switch {
	case cancelled:
		return fmStopCommit
	case !sameTarget:
		return fmWrongTarget
	case !exists:
		return fmCreate
	case !authorized:
		return fmConflict
	default:
		return fmReplace
	}
}

var errFmChanged = errors.New("entry or directory changed, try again")

// A stat result alone can compare equal to a later, unrelated entry
// after unlink. Hold the handle from the first observation through use.
type fmPins []*os.File

func (pins *fmPins) entry(path string) (os.FileInfo, error) {
	f, err := fmOpenEntry(path)
	if err != nil {
		return nil, err
	}
	*pins = append(*pins, f)
	return f.Stat()
}

func (pins *fmPins) close() {
	for _, f := range *pins {
		f.Close()
	}
	*pins = nil
}

// A nil replace means no permission to overwrite, including when the user
// chose a version number. Any permission belongs to one particular entry.
type fmDestination struct {
	path    string
	parent  os.FileInfo
	replace os.FileInfo
	// The old entry goes to the trash, since no look can tell that nobody
	// wrote to it just now. A writeFile gives up the old contents whatever
	// they are, and sets discard.
	discard bool
	// kept gets the names of old entries that no trash could take.
	kept *[]string
}

func sameEntry(path string, expected os.FileInfo) bool {
	actual, err := fmLstat(path)
	return err == nil && expected != nil && os.SameFile(actual, expected)
}

func (d fmDestination) checkParent() error {
	info, err := fmStat(filepath.Dir(d.path))
	if err != nil {
		return err
	}
	if d.parent == nil || !os.SameFile(info, d.parent) {
		return errFmChanged
	}
	return nil
}

// install gives the entry at src the name d.path. An overwrite needs the
// permission in d. See fmPublication for what happens when another program
// changes the same names.
func (d fmDestination) install(ctx interface{ Err() error }, src string, source os.FileInfo) (fmOutcome, error) {
	return d.publish(ctx, src, source, false)
}

func (d fmDestination) publish(ctx interface{ Err() error }, src string, source os.FileInfo, staged bool) (fmOutcome, error) {
	p := &fmPublication{src: src, dst: d.path, chosen: source, old: d.replace, staged: staged, outcome: fmStayed,
		discard: d.discard, kept: d.kept, trash: fmTrashOld}
	// Closing nil does nothing.
	defer func() { p.from.Close(); p.dir.Close() }()
	err := d.commit(ctx, p)
	if err != nil && staged && p.outcome == fmStayed {
		err = p.clean(err)
	}
	return p.outcome, err
}

func (d fmDestination) commit(ctx interface{ Err() error }, p *fmPublication) (err error) {
	src, source := p.src, p.chosen
	if p.dir, err = os.OpenFile(filepath.Dir(d.path), fmDirectoryFlags, 0); err != nil {
		return err
	}
	parent, err := p.dir.Stat()
	if err != nil {
		return err
	}
	// Hold both identities until the end. An unlink cannot then free
	// either ID for reuse between a look and the call after it.
	if p.from, err = os.OpenFile(filepath.Dir(src), fmDirectoryFlags, 0); err != nil {
		return err
	}
	incoming, err := fmOpenEntry(src)
	if err != nil {
		return err
	}
	defer incoming.Close()
	actual, err := incoming.Stat()
	if err != nil {
		return err
	}
	var dst os.FileInfo
	if d.replace != nil {
		var pin *os.File
		pin, err = fmOpenEntry(d.path)
		if err == nil {
			defer pin.Close()
			dst, err = pin.Stat()
		}
	} else {
		dst, err = fmLstat(d.path)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	same := d.parent != nil && os.SameFile(parent, d.parent) && source != nil && os.SameFile(actual, source) &&
		(d.replace == nil || dst != nil && os.SameFile(dst, d.replace))
	if fmTestTrash != nil {
		p.trash = fmTestTrash
	}
	if job, ok := ctx.(*fmMutationContext); ok && job.publishing != nil {
		p.publishing = job.publishing
		job.publishing(p)
	}
	action := decideCommit(ctx.Err() != nil, same, dst != nil, d.replace != nil)
	run := p.run
	switch action {
	case fmStopCommit:
		return context.Canceled
	case fmWrongTarget:
		return errFmChanged
	case fmConflict:
		// On a file system that ignores case, Foo is in the way of foo.
		if !os.SameFile(source, dst) || filepath.Dir(src) != filepath.Dir(d.path) ||
			!strings.EqualFold(filepath.Base(src), filepath.Base(d.path)) {
			return &os.PathError{Op: "install", Path: d.path, Err: os.ErrExist}
		}
		run = p.changeCase
	case fmCreate:
	case fmReplace:
		if os.SameFile(source, dst) {
			return errors.New("source and destination are the same file. Choose a numbered name")
		}
		if dst.IsDir() || source.IsDir() {
			return errors.New("cannot replace a directory or replace a file with a directory. Choose a numbered name")
		}
	default:
		panic("unknown commit decision")
	}
	if err := fmStartMutation(ctx); err != nil {
		return err
	}
	return run()
}

// fmStartMutation is the last look at a cancellation. The calls after it
// run to their end, so Escape never leaves an entry halfway.
func fmStartMutation(ctx interface{ Err() error }) error {
	if job, ok := ctx.(*fmMutationContext); ok {
		job.started.Store(true)
	}
	return ctx.Err()
}

// fmOutcome tells where the entry is that an operation was to move. An error
// does not: one can come before the entry moved, after it, or from the look
// that was to find out. So whoever moves an entry returns both, and only
// fmStayed allows to act as if nothing happened.
//
// It is what a look at both names saw, and no conclusion about who did it:
// another program can move the entry too, or give it a second name.
type fmOutcome uint8

const (
	fmUnsure fmOutcome = iota // anything else, also what a path that forgets to say gets
	fmStayed                  // at its old name, and not at its new one. A copy of ours: also never was
	fmMoved                   // at its new name, and not at its old one
)

// A fmTrashFunc moves the entry at path to the trash, to be restored to
// original.
type fmTrashFunc func(ctx context.Context, path, original string, expected os.FileInfo) (fmOutcome, error)

var fmTestTrash fmTrashFunc // what tests overwrite must not fill the user's trash

// fmPublication puts one entry under its final name. Any other program can
// change either name between two calls, and no call says "only if it is
// still this entry". So a look never makes it safe to destroy an entry.
//
// The calls that move an entry swap two, or fail when the new name is taken.
// Then a look tells what was really moved. The old entry of an overwrite
// goes to the trash, with whatever anyone wrote to it. The calls that do
// remove a name are for our own copy, for the old contents of a writeFile,
// and for the second of two names of one entry, right after a look at the
// first. Another program can still replace that first name in between. It
// then replaces the entry in its new place, as it can after any rename.
//
// Any call can fail, also after it did its work, as when a network drive
// loses the reply. So after each call that can move the chosen entry, settle
// looks where it is, and what happens next follows from that. An error only
// serves to tell the user why.
//
// formal-ver/file-manager/Commit.tla has a step for each call, of the name
// given to do. TestFmCommitGraph checks that both do the same.
type fmPublication struct {
	from, dir   *os.File // the directories of src and dst, nil until opened
	src, dst    string
	chosen, old os.FileInfo // old is nil unless it may be overwritten
	staged      bool        // src is our own copy, under a random name
	linked      bool        // the chosen entry can have got a second name from us
	discard     bool        // see fmDestination
	kept        *[]string
	trash       fmTrashFunc

	held, spare string // what was taken from dst and src, while it is there

	// Only settle sets these. changeCase sets outcome too, since its two
	// names are one.
	outcome      fmOutcome
	atSrc, atDst os.FileInfo // nil without an entry

	answer         func(step string, look bool) (os.FileInfo, error) // tests answer in place of the system
	before         func(step string) error                           // tests act as another program here, or let the call fail
	after          func(step string, err error) error // tests see the reply of a call, and can lose it
	publishing     func(*fmPublication)               // of the job, for tests
	noSwap, noFlag bool                               // tests pretend that the system lacks these
	noPath         bool                               // and that it cannot tell where a directory is now
}

// do makes one call.
func (p *fmPublication) do(step string, call func() error) error {
	if p.answer != nil {
		_, err := p.answer(step, false)
		return err
	}
	if p.before != nil {
		if err := p.before(step); err != nil {
			return err
		}
	}
	err := call()
	if p.after != nil {
		err = p.after(step, err)
	}
	return err
}

func (p *fmPublication) see(step string, dir *os.File, path string) (info os.FileInfo, err error) {
	if p.answer != nil {
		return p.answer(step, true)
	}
	err = p.do(step, func() (err error) {
		info, err = fmLookAt(dir, path)
		return err
	})
	return info, err
}

// is tells whether the entry seen is the one wanted. The old entry must also
// have the contents that the user agreed to replace.
func (p *fmPublication) is(info, want os.FileInfo) bool {
	return os.SameFile(info, want) &&
		(want != p.old || info.Size() == want.Size() && info.ModTime().Equal(want.ModTime()))
}

// look returns nil if the entry wanted is at path, and errFmChanged if it is
// not. After any other error nobody knows.
func (p *fmPublication) look(step string, dir *os.File, path string, want os.FileInfo) error {
	info, err := p.see(step, dir, path)
	if errors.Is(err, os.ErrNotExist) || err == nil && !p.is(info, want) {
		return errFmChanged
	}
	return err
}

// settle looks where the chosen entry is, and returns nil if it moved. The
// names of the looks at dst say what the one at src saw, for the model.
func (p *fmPublication) settle(step string) (err error) {
	p.outcome, p.atSrc, p.atDst = fmUnsure, nil, nil
	if p.atSrc, err = p.see(step+"Src", p.from, p.src); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	still := os.SameFile(p.atSrc, p.chosen)
	next := "Other"
	if still {
		next = "Still"
	} else if p.atSrc == nil || p.is(p.atSrc, p.old) {
		next = "Gone"
	}
	if p.atDst, err = p.see(step+next, p.dir, p.dst); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	switch there := os.SameFile(p.atDst, p.chosen); {
	case there && !still:
		p.outcome = fmMoved
		return nil
	case still && !there && !(p.staged && p.linked):
		p.outcome = fmStayed
	}
	return errFmChanged
}

// twice tells whether settle saw the chosen entry at both names.
func (p *fmPublication) twice() bool {
	return os.SameFile(p.atSrc, p.chosen) && os.SameFile(p.atDst, p.chosen)
}

// shift makes a call that can move the chosen entry, unless the system lacks
// it, and settles. Without an error the entry moved. With one, see outcome.
func (p *fmPublication) shift(step string, call func() error) (has bool, err error) {
	if err = p.do(step, call); fmUnsupported(err) {
		return false, err
	}
	if seen := p.settle(step); p.outcome == fmMoved || err == nil {
		err = seen
	}
	return true, err
}

func (p *fmPublication) unlink(step string, dir *os.File, path string) error {
	return p.do(step, func() error { return fmUnlink(dir, path) })
}

func (p *fmPublication) run() error {
	if err := p.look("src1", p.from, p.src, p.chosen); err != nil {
		return err
	}
	if p.old == nil {
		return p.move()
	}
	if err := p.look("dst1", p.dir, p.dst, p.old); err != nil {
		return err
	}
	has, err := p.shift("swap", p.exchange)
	switch {
	case !has:
		return p.setAside()
	case p.outcome == fmMoved && p.atSrc != nil && !p.is(p.atSrc, p.old):
		// Not what we may replace. There is no way back: the new entry has a
		// public name now, and anyone can have written to it.
		return p.strange(errFmChanged)
	case p.outcome == fmMoved:
		return p.retire(p.old)
	}
	err = &os.LinkError{Op: "overwrite", Old: p.src, New: p.dst, Err: err}
	if p.unmoved(p.is(p.atDst, p.old)) {
		return err
	}
	return p.strange(err)
}

// unmoved tells whether it is certain that no entry moved. That the chosen
// one stayed is not enough: another program can have had a different one at
// its name for a moment. So the destination has to be as we left it too,
// unless nobody else uses the name of the source.
func (p *fmPublication) unmoved(asLeft bool) bool {
	return p.outcome == fmStayed && (p.staged || asLeft)
}

// setAside makes room for an overwrite where two entries cannot be swapped.
func (p *fmPublication) setAside() error {
	held := fmAsideName(p.dst)
	err := p.do("aside", func() error { return p.toRandomName(p.dir, p.dst, held) })
	step := "aside1"
	if err != nil {
		step = "asideErr"
	}
	info, seen := p.see(step, p.dir, held)
	if err != nil && errors.Is(seen, os.ErrNotExist) {
		return &os.LinkError{Op: "overwrite", Old: p.src, New: p.dst, Err: err}
	}
	p.held = held
	if seen != nil {
		return p.putBack(seen)
	}
	if !p.is(info, p.old) {
		return p.putBack(errFmChanged)
	}
	return p.move()
}

func (p *fmPublication) move() error {
	has, err := p.shift("move", func() error { return p.exclusive(p.from, p.src, p.dir, p.dst) })
	if !has {
		// Where no rename can promise that the new name is free, a hard link
		// can. Then the old name has to go, but only if the link is ours for
		// sure: another program can have made one too.
		p.linked = true
		if err = p.do("moveLink", func() (err error) {
			p.linked, err = fmLinkExclusive(p.from, p.src, p.dir, p.dst)
			return err
		}); err != nil {
			if p.settle("moveLink") == nil {
				err = nil
			}
		} else if err = p.settle("linked"); p.twice() {
			if err := p.retire(p.chosen); err != nil {
				return err
			}
			err = p.settle("unlinked")
		}
	}
	if p.outcome == fmMoved {
		return p.finish()
	}
	err = &os.LinkError{Op: "rename", Old: p.src, New: p.dst, Err: err}
	if p.outcome == fmStayed && !p.unmoved(p.atDst == nil) {
		return p.strange(err)
	}
	return p.putBack(err)
}

// retire takes away what is left at the source once the chosen entry is in
// place: the old one after a swap, or a second name of the chosen one.
func (p *fmPublication) retire(want os.FileInfo) error {
	if p.staged {
		if want == p.old && !p.discard {
			return p.toTrash("trashS", p.from, p.src)
		}
		if err := p.unlink("unlinkS", p.from, p.src); err != nil {
			return p.leftover(p.from, p.src, err)
		}
		return nil
	}
	// Anyone can put a file at a public name just before it is taken away.
	spare, step := fmAsideName(p.src), "retired"
	err := p.do("retire", func() error { return p.toRandomName(p.from, p.src, spare) })
	gone := errors.Is(err, os.ErrNotExist)
	if gone {
		step = "retireGone"
	} else if err != nil {
		step = "retireErr"
	}
	info, seen := p.see(step, p.from, spare)
	if err != nil && errors.Is(seen, os.ErrNotExist) {
		if gone {
			return nil
		}
		return p.leftover(p.from, p.src, err)
	}
	p.spare = spare
	switch {
	case seen != nil:
	case !os.SameFile(info, want):
		// It never had to do with this.
		if err := p.restore("putS", p.from, spare, p.src); err != nil {
			return p.leftover(p.from, spare, err)
		}
		p.spare = ""
		return nil
	case !p.is(info, want):
		seen = errors.New("another program wrote to it")
	case want == p.old:
		return p.toTrash("trashSpare", p.from, spare)
	default:
		return p.dropSpare()
	}
	if back := p.restore("backS", p.from, spare, p.src); back != nil {
		return p.leftover(p.from, spare, back)
	}
	return p.leftover(p.from, p.src, seen)
}

// dropSpare removes the second name of the chosen entry. If another program
// replaced the first, this is the only one.
func (p *fmPublication) dropSpare() error {
	if err := p.look("still", p.dir, p.dst, p.chosen); err != nil {
		if p.restore("backS", p.from, p.spare, p.src) == nil {
			p.spare = ""
		}
		return p.strange(err)
	}
	if err := p.unlink("dropSpare", p.from, p.spare); err != nil {
		return p.leftover(p.from, p.spare, err)
	}
	p.spare = ""
	return nil
}

// finish takes away the old entry that was set aside, if there is one.
func (p *fmPublication) finish() error {
	if p.held == "" {
		return nil
	}
	if !p.discard {
		return p.toTrash("trashHeld", p.dir, p.held)
	}
	if err := p.unlink("drop", p.dir, p.held); err != nil {
		return p.leftover(p.dir, p.held, err)
	}
	return nil
}

// toTrash moves the old entry from a random name to the trash. Where there
// is no trash it stays, and that is not a failure: a batch goes on.
func (p *fmPublication) toTrash(step string, dir *os.File, path string) error {
	ctx := &fmMutationContext{Context: context.Background(), publishing: p.publishing}
	old := fmStayed
	err := p.do(step, func() (err error) {
		// A trash takes paths, and remembers one.
		from, known := p.where(dir, path)
		original, same := p.where(p.dir, p.dst)
		if !known || !same {
			return errFmChanged
		}
		old, err = p.trash(ctx, from, original, p.old)
		return err
	})
	switch {
	case err == nil:
		return nil
	case old == fmMoved:
		return fmt.Errorf("installed the new entry. Look for the previous one in the trash (%w)", err)
	case p.kept == nil || old != fmStayed:
		return p.leftover(dir, path, err)
	}
	*p.kept = append(*p.kept, p.place(dir, path))
	return nil
}

// clean removes our own copy, which did not get its new name. The outcome is
// fmStayed, so nobody else can have used it.
func (p *fmPublication) clean(cause error) error {
	step := "clean"
	if p.held != "" {
		step = "cleanUp" // cause already says where to look
	}
	err := p.do(step, func() error {
		path, _ := p.where(p.from, p.src)
		return fmRemoveCopy(path, p.chosen)
	})
	if err != nil {
		return fmt.Errorf("%w. An unfinished copy may be left at %s (%v)", cause, p.place(p.from, p.src), err)
	}
	return cause
}

// where gives the path of an entry in a directory that we hold open. The
// directory can have been moved, and another one can have its path. It is
// not known if the system cannot tell, or if nothing answers.
func (p *fmPublication) where(dir *os.File, path string) (now string, known bool) {
	held, err := dir.Stat()
	if err != nil {
		return path, false
	}
	if sameDirectory(filepath.Dir(path), held) {
		return path, true
	}
	if parent := fmDirectoryPath(dir); !p.noPath && parent != "" && sameDirectory(parent, held) {
		return filepath.Join(parent, filepath.Base(path)), true
	}
	return path, false
}

func sameDirectory(path string, expected os.FileInfo) bool {
	info, err := fmStat(path)
	return err == nil && os.SameFile(info, expected)
}

// place is where for a message.
func (p *fmPublication) place(dir *os.File, path string) string {
	if now, known := p.where(dir, path); known {
		return now
	}
	return path + ", or that name in the directory that was there, if it was moved"
}

// putBack undoes setAside, if that happened, and says why the chosen entry
// did not get its new name, or that this is not known.
func (p *fmPublication) putBack(cause error) error {
	if p.held != "" {
		if err := p.restore("putD", p.dir, p.held, p.dst); err == nil {
			p.held = ""
		} else if p.outcome == fmStayed {
			return fmt.Errorf("%w. Look for the entry that was at %s at %s (%v)", cause, p.dst, p.place(p.dir, p.held), err)
		}
	}
	if p.outcome != fmStayed {
		return p.strange(cause)
	}
	return cause
}

// restore moves an entry from a random name back to a public one, if that is
// free.
func (p *fmPublication) restore(step string, dir *os.File, from, to string) error {
	err := p.do(step, func() error { return p.exclusive(dir, from, dir, to) })
	if !fmUnsupported(err) {
		return err
	}
	linked := false
	if err := p.do(step+"Link", func() (err error) {
		linked, err = fmLinkExclusive(dir, from, dir, to)
		return err
	}); err != nil || !linked {
		return err
	}
	if err := p.do(step+"Look", func() error {
		there, err := fmLookAt(dir, to)
		if err != nil {
			return err
		}
		if here, err := fmLookAt(dir, from); err != nil || !os.SameFile(here, there) {
			return errFmChanged
		}
		return nil
	}); err != nil {
		return err
	}
	return p.unlink(step+"Unlink", dir, from)
}

// exclusive gives an entry a name that has to be free.
func (p *fmPublication) exclusive(from *os.File, src string, dir *os.File, dst string) error {
	if p.noFlag {
		return errors.ErrUnsupported
	}
	return fmMoveExclusive(from, src, dir, dst)
}

func (p *fmPublication) exchange() error {
	if p.noSwap {
		return errors.ErrUnsupported
	}
	return fmExchange(p.from, p.src, p.dir, p.dst)
}

// toRandomName moves an entry within its directory to a name that is free
// because it was just made up. Nobody else uses that name, so after an error
// it is enough to look there.
func (p *fmPublication) toRandomName(dir *os.File, path, random string) error {
	err := fmMoveExclusive(dir, path, dir, random)
	if fmUnsupported(err) {
		err = fmRename(dir, path, dir, random)
	}
	return err
}

// changeCase renames Foo to foo where both are the same name. If they are
// two hard links after all, the second is in the way.
func (p *fmPublication) changeCase() error {
	random := fmAsideName(p.src)
	err := p.do("hide", func() error { return p.toRandomName(p.from, p.src, random) })
	info, failed := p.see("hidden", p.from, random)
	if err != nil && errors.Is(failed, os.ErrNotExist) {
		return &os.LinkError{Op: "rename", Old: p.src, New: p.dst, Err: err}
	}
	p.outcome = fmUnsure
	if failed == nil && !p.is(info, p.chosen) {
		failed = errFmChanged
	}
	if failed == nil {
		if err := p.restore("case", p.from, random, p.dst); err == nil {
			p.outcome = fmMoved
			return nil
		} else {
			failed = &os.LinkError{Op: "rename", Old: p.src, New: p.dst, Err: err}
		}
	}
	if err := p.restore("uncase", p.from, random, p.src); err != nil {
		return fmt.Errorf("%w. Look for the entry that was at %s at %s and %s (%v)", failed, p.src, p.place(p.from, random), p.place(p.dir, p.dst), err)
	}
	p.outcome = fmStayed
	return failed
}

// strange says where to look when another program changed the names while we
// did, or when a look failed. We remove nothing then, so the user can sort
// it out.
func (p *fmPublication) strange(cause error) error {
	places := p.place(p.from, p.src) + " and " + p.place(p.dir, p.dst)
	if p.spare != "" {
		places += " and " + p.place(p.from, p.spare)
	}
	if p.held != "" {
		places += ". The previous entry is at " + p.place(p.dir, p.held)
	}
	if errors.Is(cause, errFmChanged) {
		return errors.New("another program changed the same entries at the same moment, and may have replaced one. Check " + places)
	}
	return fmt.Errorf("it is not certain which entry has which name now (%w). Check %s", cause, places)
}

func (p *fmPublication) leftover(dir *os.File, path string, err error) error {
	message := fmt.Sprintf("installed the new entry, but an entry may be left at %s (%v)", p.place(dir, path), err)
	if p.held != "" && p.held != path {
		message += ". The previous entry is at " + p.place(p.dir, p.held)
	}
	return errors.New(message)
}

// fmAsideName makes a name beside path that shows what it was, since a kill
// or a failure can leave an entry there.
func fmAsideName(path string) string {
	base := []rune(filepath.Base(path))
	for len(string(base)) > 200 {
		base = base[:len(base)-1]
	}
	var random [8]byte
	rand.Read(random[:])
	return filepath.Join(filepath.Dir(path), fmt.Sprintf("%s.fm-old-%x", string(base), random))
}

// fmRemoveCopy removes a copy of ours that never had a public name, with all
// that is in it. Nothing else may use this.
func fmRemoveCopy(path string, copied os.FileInfo) error {
	if !sameEntry(path, copied) {
		return errFmChanged
	}
	if !copied.IsDir() {
		return os.Remove(path)
	}
	// Directories in it can have the permissions of the original already.
	filepath.WalkDir(path, func(path string, entry os.DirEntry, err error) error {
		if entry != nil && entry.IsDir() {
			os.Chmod(path, 0700)
		}
		return nil
	})
	return os.RemoveAll(path)
}

// fmUnfinished removes a copy that failed before publish, and returns why.
func fmUnfinished(path string, copied os.FileInfo, cause error) error {
	if err := fmRemoveCopy(path, copied); err != nil {
		return fmt.Errorf("%w. An unfinished copy may be left at %s (%v)", cause, path, err)
	}
	return cause
}

// Never truncate the old file while preparing its replacement. Clean up
// only our own temporary entry, even if the directory was replaced.
//
// A name with .fm-copy- only ever has our own unfinished copy, so anyone
// who finds one after a kill can delete it. publish can swap the old entry
// into the name of the copy, or give the copy a second name that others use,
// so a finished copy gets a name that says so first.
func (d fmDestination) stage(ctx interface{ Err() error }, mode os.FileMode, write func(*os.File) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := d.checkParent(); err != nil {
		return err
	}
	out, err := os.CreateTemp(filepath.Dir(d.path), ".fm-copy-*")
	if err != nil {
		return err
	}
	name := out.Name()
	info, err := out.Stat()
	if err != nil {
		out.Close()
		return fmt.Errorf("%w. An unfinished copy may be left at %s", err, name)
	}
	if err = write(out); err == nil {
		err = out.Chmod(mode.Perm())
	}
	if err == nil && d.discard {
		// Nothing else has the old contents once this is in place, so after a
		// power cut the new ones must not be missing. A copy still has its
		// source, and the old entry is in the trash: that is not worth a sync
		// of every file. Where the system cannot sync, the write still counts.
		if err = out.Sync(); fmUnsupported(err) {
			err = nil
		}
	}
	// Keep the staged ID live through the close (which can still report
	// a write failure) and the subsequent exclusive capture.
	var pins fmPins
	defer pins.close()
	if err == nil {
		var staged os.FileInfo
		staged, err = pins.entry(name)
		if err == nil && !os.SameFile(staged, info) {
			err = errFmChanged
		}
	}
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		aside := fmAsideName(d.path)
		// An error can come after the rename was done.
		if err = os.Rename(name, aside); err == nil || sameEntry(aside, info) {
			name = aside
		}
	}
	if err != nil {
		return fmUnfinished(name, info, err)
	}
	_, err = d.publish(ctx, name, info, true)
	return err
}
