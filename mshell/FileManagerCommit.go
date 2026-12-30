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
func (d fmDestination) install(ctx interface{ Err() error }, src string, source os.FileInfo) error {
	return d.publish(ctx, src, source, false)
}

func (d fmDestination) publish(ctx interface{ Err() error }, src string, source os.FileInfo, staged bool) error {
	dir, err := os.OpenFile(filepath.Dir(d.path), fmDirectoryFlags, 0)
	if err != nil {
		return err
	}
	defer dir.Close()
	parent, err := dir.Stat()
	if err != nil {
		return err
	}
	// Hold both identities until the end. An unlink cannot then free
	// either ID for reuse between a look and the call after it.
	from, err := os.OpenFile(filepath.Dir(src), fmDirectoryFlags, 0)
	if err != nil {
		return err
	}
	defer from.Close()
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
	p := &fmPublication{from: from, dir: dir, src: src, dst: d.path, chosen: source, old: d.replace, staged: staged,
		discard: d.discard, kept: d.kept, trash: fmTrashOld}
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

// fmInstalled is a warning: the entry has its new name, so a cut of it is
// done, but something else needs a look.
type fmInstalled struct{ message string }

func (e *fmInstalled) Error() string { return "installed the new entry, but " + e.message }

// fmMisplaced is a failure that left an entry under another name, or may
// have. The message has every place to look. After any other failure all
// entries are where they were.
type fmMisplaced struct{ error }

func (e *fmMisplaced) Unwrap() error { return e.error }

// A fmTrashFunc moves the entry at path to the trash, to be restored to
// original.
type fmTrashFunc func(ctx context.Context, path, original string, expected os.FileInfo) error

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
// formal-ver/file-manager/Commit.tla has a step for each call, of the name
// given to do. TestFmCommitGraph checks that both do the same.
type fmPublication struct {
	from, dir   *os.File // the directories of src and dst
	src, dst    string
	chosen, old os.FileInfo // old is nil unless it may be overwritten
	staged      bool        // src is our own copy, under a random name
	discard     bool        // see fmDestination
	kept        *[]string
	trash       fmTrashFunc

	held, spare string // what was taken from dst and src, while it is there

	before         func(step string) error // tests act as another program here, or let the call fail
	publishing     func(*fmPublication)    // of the job, for tests
	noSwap, noFlag bool                    // tests pretend that the system lacks these
}

// do makes one call.
func (p *fmPublication) do(step string, call func() error) error {
	if p.before != nil {
		if err := p.before(step); err != nil {
			return err
		}
	}
	return call()
}

// see returns the entry at path, and whether it is the one wanted. The old
// entry must also have the contents that the user agreed to replace.
func (p *fmPublication) see(step string, dir *os.File, path string, want os.FileInfo) (info os.FileInfo, same bool, err error) {
	err = p.do(step, func() (err error) {
		info, err = fmLookAt(dir, path)
		return err
	})
	same = err == nil && os.SameFile(info, want) &&
		(want != p.old || info.Size() == want.Size() && info.ModTime().Equal(want.ModTime()))
	return info, same, err
}

func (p *fmPublication) look(step string, dir *os.File, path string, want os.FileInfo) bool {
	_, same, _ := p.see(step, dir, path, want)
	return same
}

func (p *fmPublication) unlink(step string, dir *os.File, path string) error {
	return p.do(step, func() error { return fmUnlink(dir, path) })
}

func (p *fmPublication) run() error {
	if !p.look("src1", p.from, p.src, p.chosen) {
		return errFmChanged
	}
	if p.old == nil {
		return p.move()
	}
	if !p.look("dst1", p.dir, p.dst, p.old) {
		return errFmChanged
	}
	if err := p.swap("swap"); fmUnsupported(err) {
		return p.setAside()
	} else if err != nil {
		return &os.LinkError{Op: "overwrite", Old: p.src, New: p.dst, Err: err}
	}
	if !p.look("src2", p.from, p.src, p.old) {
		// Take back only what is ours. After more changes, leave it all.
		// Even then either name can have changed again just before.
		if p.look("dst3", p.dir, p.dst, p.chosen) {
			p.swap("unswap")
		}
		return p.strange()
	}
	if !p.look("dst2", p.dir, p.dst, p.chosen) {
		return p.strange()
	}
	return p.retire(p.old)
}

// setAside makes room for an overwrite where two entries cannot be swapped.
func (p *fmPublication) setAside() error {
	held := fmAsideName(p.dst)
	if err := p.do("aside", func() error { return p.toRandomName(p.dir, p.dst, held) }); err != nil {
		return &os.LinkError{Op: "overwrite", Old: p.src, New: p.dst, Err: err}
	}
	p.held = held
	if !p.look("aside1", p.dir, held, p.old) {
		return p.putBack(errFmChanged)
	}
	return p.move()
}

func (p *fmPublication) move() error {
	linked, err := p.place("move", p.from, p.src, p.dir, p.dst)
	if err != nil {
		return p.putBack(&os.LinkError{Op: "rename", Old: p.src, New: p.dst, Err: err})
	}
	if linked {
		if !p.look("linked", p.dir, p.dst, p.chosen) {
			return p.strange()
		}
		return p.retire(p.chosen)
	}
	if !p.look("dstF", p.dir, p.dst, p.chosen) {
		return p.strange()
	}
	return p.finish()
}

// retire takes away what is left at the source once the chosen entry is in
// place: the old one after a swap, or a second name of the chosen one.
func (p *fmPublication) retire(want os.FileInfo) error {
	if p.staged {
		if want == p.old && !p.discard {
			return p.toTrash("trashS", p.src)
		}
		if err := p.unlink("unlinkS", p.from, p.src); err != nil {
			return p.leftover(p.src, err)
		}
		return p.finish()
	}
	// Anyone can put a file at a public name just before it is taken away.
	spare := fmAsideName(p.src)
	if err := p.do("retire", func() error { return p.toRandomName(p.from, p.src, spare) }); errors.Is(err, os.ErrNotExist) {
		return p.finish()
	} else if err != nil {
		return p.leftover(p.src, err)
	}
	p.spare = spare
	info, same, err := p.see("retired", p.from, spare, want)
	switch {
	case same && want == p.old:
		return p.toTrash("trashSpare", spare)
	case same:
		return p.dropSpare()
	case err == nil && !os.SameFile(info, want):
		// It never had to do with this.
		if err := p.restore("putS", p.from, spare, p.src); err != nil {
			return p.leftover(spare, err)
		}
		p.spare = ""
		return p.finish()
	}
	if err == nil {
		err = errors.New("another program wrote to it")
	}
	if back := p.restore("backS", p.from, spare, p.src); back != nil {
		return p.leftover(spare, back)
	}
	return p.leftover(p.src, err)
}

// dropSpare removes the second name of the chosen entry. If another program
// replaced the first, this is the only one.
func (p *fmPublication) dropSpare() error {
	if !p.look("still", p.dir, p.dst, p.chosen) {
		if p.restore("backS", p.from, p.spare, p.src) == nil {
			p.spare = ""
		}
		return p.strange()
	}
	if err := p.unlink("dropSpare", p.from, p.spare); err != nil {
		return p.leftover(p.spare, err)
	}
	p.spare = ""
	// As after a rename, say so if it is not there anymore.
	if !p.look("dropped", p.dir, p.dst, p.chosen) {
		return p.strange()
	}
	return p.finish()
}

// finish takes away the old entry that was set aside, if there is one.
func (p *fmPublication) finish() error {
	if p.held == "" {
		return nil
	}
	if !p.discard {
		return p.toTrash("trashHeld", p.held)
	}
	if err := p.unlink("drop", p.dir, p.held); err != nil {
		return p.leftover(p.held, err)
	}
	return nil
}

// toTrash moves the old entry from a random name to the trash. Where there
// is no trash it stays, and that is not a failure: a batch goes on.
func (p *fmPublication) toTrash(step, path string) error {
	ctx := &fmMutationContext{Context: context.Background(), publishing: p.publishing}
	err := p.do(step, func() error { return p.trash(ctx, path, p.dst, p.old) })
	var installed *fmInstalled
	var misplaced *fmMisplaced
	if err == nil {
		return nil
	} else if p.kept == nil || errors.As(err, &installed) || errors.As(err, &misplaced) {
		return p.leftover(path, err)
	}
	*p.kept = append(*p.kept, path)
	return nil
}

// putBack undoes setAside, if that happened, and returns cause.
func (p *fmPublication) putBack(cause error) error {
	if p.held == "" {
		return cause
	}
	if err := p.restore("putD", p.dir, p.held, p.dst); err != nil {
		return &fmMisplaced{fmt.Errorf("%w. The entry that was at %s is now at %s (%v)", cause, p.dst, p.held, err)}
	}
	return cause
}

// restore moves an entry from a random name back to a public one.
func (p *fmPublication) restore(step string, dir *os.File, from, to string) error {
	linked, err := p.place(step, dir, from, dir, to)
	if err != nil || !linked {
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

// place gives an entry a name that has to be free. Where no rename can
// promise that, a hard link can, and then the entry has both names.
func (p *fmPublication) place(step string, from *os.File, src string, dir *os.File, dst string) (linked bool, err error) {
	err = p.do(step, func() error {
		if p.noFlag {
			return errors.ErrUnsupported
		}
		return fmMoveExclusive(from, src, dir, dst)
	})
	if !fmUnsupported(err) {
		return false, err
	}
	err = p.do(step+"Link", func() (err error) {
		linked, err = fmLinkExclusive(from, src, dir, dst)
		return err
	})
	return linked, err
}

func (p *fmPublication) swap(step string) error {
	return p.do(step, func() error {
		if p.noSwap {
			return errors.ErrUnsupported
		}
		return fmExchange(p.from, p.src, p.dir, p.dst)
	})
}

// toRandomName moves an entry within its directory to a name that is free
// because it was just made up.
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
	if err := p.toRandomName(p.from, p.src, random); err != nil {
		return &os.LinkError{Op: "rename", Old: p.src, New: p.dst, Err: err}
	}
	err := errFmChanged
	if p.look("case", p.from, random, p.chosen) {
		if err = p.restore("case", p.from, random, p.dst); err == nil {
			return nil
		}
		err = &os.LinkError{Op: "rename", Old: p.src, New: p.dst, Err: err}
	}
	if back := p.restore("case", p.from, random, p.src); back != nil {
		return &fmMisplaced{fmt.Errorf("%w. The entry that was at %s is now at %s (%v)", err, p.src, random, back)}
	}
	return err
}

// strange says that another program changed the names while we did. We
// remove nothing then, so the user can sort it out.
func (p *fmPublication) strange() error {
	places := p.src + " and " + p.dst
	if p.spare != "" {
		places += " and " + p.spare
	}
	if p.held != "" {
		places += ". The previous entry is at " + p.held
	}
	return &fmMisplaced{errors.New("another program changed the same entries at the same moment, and may have replaced one. Check " + places)}
}

func (p *fmPublication) leftover(path string, err error) error {
	message := fmt.Sprintf("an entry was left at %s (%v)", path, err)
	if p.held != "" && p.held != path {
		message += ". The previous entry is at " + p.held
	}
	return &fmInstalled{message}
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

// Never truncate the old file while preparing its replacement. Clean up
// only our own temporary entry, even if the directory was replaced.
//
// A name with .fm-copy- only ever has our own unfinished copy, so anyone
// who finds one after a kill can delete it. An overwrite can swap the old
// entry into the name of the copy, so the copy gets one that says so first.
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
		os.Remove(name)
		return err
	}
	if err = write(out); err == nil {
		err = out.Chmod(mode.Perm())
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
	if err == nil && d.replace != nil {
		aside := fmAsideName(d.path)
		if err = os.Rename(name, aside); err == nil {
			name = aside
		}
	}
	if err == nil {
		err = d.publish(ctx, name, info, true)
	}
	if err != nil && sameEntry(name, info) {
		os.Remove(name)
	}
	return err
}
