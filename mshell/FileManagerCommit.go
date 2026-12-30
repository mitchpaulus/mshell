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
// permission in d. Another program never loses a file to this: see
// fmPublication for the calls it makes.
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
	p := &fmPublication{from: from, dir: dir, src: src, dst: d.path, chosen: source, old: d.replace, staged: staged}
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
	if job, ok := ctx.(*fmMutationContext); ok && job.publishing != nil {
		job.publishing(p)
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

// fmPublication puts one entry under its final name. Any other program can
// change either name between two calls, and no call says "only if it is
// still this entry". So every call here is one that cannot destroy an entry:
// it swaps two, or fails when the new name is taken. Then a look tells what
// was really moved. Only the old entry the user agreed to overwrite is ever
// removed, after it was seen under a random name that nobody else uses.
//
// formal-ver/file-manager/Commit.tla has a step for each call, of the name
// given to at. TestFmCommitGraph checks that both do the same.
type fmPublication struct {
	from, dir   *os.File // the directories of src and dst
	src, dst    string
	chosen, old os.FileInfo // old is nil unless it may be overwritten
	staged      bool        // src is our own copy, under a random name

	held, spare string // what was taken from dst and src, while it is there

	before         func(step string) // tests act as another program here
	noSwap, noFlag bool              // tests pretend that the system lacks these
}

func (p *fmPublication) at(step string) {
	if p.before != nil {
		p.before(step)
	}
}

// look tells whether path is the entry wanted. The old entry must also have
// the contents that the user agreed to lose.
func (p *fmPublication) look(step string, dir *os.File, path string, want os.FileInfo) bool {
	p.at(step)
	info, err := fmLookAt(dir, path)
	return err == nil && os.SameFile(info, want) &&
		(want != p.old || info.Size() == want.Size() && info.ModTime().Equal(want.ModTime()))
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
	p.at("aside")
	if err := p.toRandomName(p.dir, p.dst, held); err != nil {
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

// retire removes what is left at the source once the chosen entry is in
// place: the old one after a swap, or a second name of the chosen one.
func (p *fmPublication) retire(want os.FileInfo) error {
	if p.staged {
		p.at("unlinkS")
		if err := fmUnlink(p.from, p.src); err != nil {
			return p.leftover(p.src, err)
		}
		return p.finish()
	}
	// Anyone can put a file at a public name just before it is removed.
	spare := fmAsideName(p.src)
	p.at("retire")
	if err := p.toRandomName(p.from, p.src, spare); errors.Is(err, os.ErrNotExist) {
		return p.finish()
	} else if err != nil {
		return p.leftover(p.src, err)
	}
	p.spare = spare
	if p.look("retired", p.from, spare, want) {
		p.at("dropSpare")
		if err := fmUnlink(p.from, spare); err != nil {
			return p.leftover(spare, err)
		}
	} else if err := p.restore("putS", p.from, spare, p.src); err != nil {
		return p.leftover(spare, err)
	}
	p.spare = ""
	return p.finish()
}

// finish removes the old entry that was set aside, if there is one.
func (p *fmPublication) finish() error {
	if p.held == "" {
		return nil
	}
	p.at("drop")
	if err := fmUnlink(p.dir, p.held); err != nil {
		return p.leftover(p.held, err)
	}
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

func (p *fmPublication) restore(step string, dir *os.File, from, to string) error {
	linked, err := p.place(step, dir, from, dir, to)
	if err == nil && linked {
		p.at(step + "Unlink")
		err = fmUnlink(dir, from)
	}
	return err
}

// place gives an entry a name that has to be free. Where no rename can
// promise that, a hard link can, and then the entry has both names.
func (p *fmPublication) place(step string, from *os.File, src string, dir *os.File, dst string) (linked bool, err error) {
	p.at(step)
	if err = error(errors.ErrUnsupported); !p.noFlag {
		err = fmMoveExclusive(from, src, dir, dst)
	}
	if !fmUnsupported(err) {
		return false, err
	}
	p.at(step + "Link")
	return fmLinkExclusive(from, src, dir, dst)
}

func (p *fmPublication) swap(step string) error {
	p.at(step)
	if p.noSwap {
		return errors.ErrUnsupported
	}
	return fmExchange(p.from, p.src, p.dir, p.dst)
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

// strange says that another program changed the names while we did. Nothing
// is removed then, so the user can sort it out.
func (p *fmPublication) strange() error {
	places := p.src + " and " + p.dst
	if p.held != "" {
		places += ". The previous entry is at " + p.held
	}
	return &fmMisplaced{errors.New("another program changed the same entries at the same moment. Nothing was removed. Check " + places)}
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
	info, err := out.Stat()
	if err != nil {
		out.Close()
		os.Remove(out.Name())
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
		staged, err = pins.entry(out.Name())
		if err == nil && !os.SameFile(staged, info) {
			err = errFmChanged
		}
	}
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = d.publish(ctx, out.Name(), info, true)
	}
	if err != nil && sameEntry(out.Name(), info) {
		os.Remove(out.Name())
	}
	return err
}
