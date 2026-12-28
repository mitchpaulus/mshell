package main

// What the file managers of all panes share: the clipboard and the
// bookmarks. One background process, the hub (FileManagerHub.go), holds
// them, and each file manager is connected to it. It is modelled in
// formal-ver/file-manager/PaneSync.tla.
//
// This file has the contents, the edits, how both are sent, and the pane's
// side of the connection.

import (
	"bufio"
	"encoding/binary"
	"errors"
	"io"
	"maps"
	"net"
	"slices"
	"strings"
	"sync"
	"time"
)

// fmContents is what is shared. The zero value is empty.
type fmContents struct {
	clipboard clipboardLists
	bookmarks map[byte]string
}

type shareEditKind byte

const (
	shareEditCut      shareEditKind = iota + 1 // add paths to the cut list
	shareEditCopy                           // add paths to the copy list
	shareEditUncut                          // take paths out of the cut list
	shareEditClear                          // empty the clipboard
	shareEditBookmark                       // set the bookmark key to paths[0]
)

// shareEdit is a change to the contents. Making it twice is making it once.
type shareEdit struct {
	kind  shareEditKind
	key   byte
	paths []string
}

func (e shareEdit) valid() bool {
	if e.kind == shareEditBookmark {
		return isBookmarkChar(e.key) && len(e.paths) == 1
	}
	return e.kind >= shareEditCut && e.kind <= shareEditClear
}

func (c *fmContents) apply(e shareEdit) {
	switch e.kind {
	case shareEditCut:
		for _, p := range e.paths {
			c.clipboard.add("cut", p)
		}
	case shareEditCopy:
		for _, p := range e.paths {
			c.clipboard.add("copy", p)
		}
	case shareEditUncut:
		for _, p := range e.paths {
			c.clipboard.cut.remove(p)
		}
	case shareEditClear:
		c.clipboard = clipboardLists{}
	case shareEditBookmark:
		if c.bookmarks == nil {
			c.bookmarks = map[byte]string{}
		}
		c.bookmarks[e.key] = e.paths[0]
	}
}

// ----- What is sent -----
//
// A frame is its length in four bytes and then its data. A pane sends one
// frame for each edit. The hub answers with frames of: how many edits of
// this connection it has handled, why the last one failed or "", and the
// contents.

// maxShareFrame is far more than any clipboard, and guards against reading
// a length out of something else.
const maxShareFrame = 1 << 28

var errShareFrame = errors.New("the file manager hub sent something else than expected")

func appendString(b []byte, s string) []byte {
	return append(binary.AppendUvarint(b, uint64(len(s))), s...)
}

func appendStrings(b []byte, list []string) []byte {
	b = binary.AppendUvarint(b, uint64(len(list)))
	for _, s := range list {
		b = appendString(b, s)
	}
	return b
}

// shareReader takes values off the front of a frame. After a value that is
// not there, bad is set and the rest are zero.
type shareReader struct {
	b   []byte
	bad bool
}

func (r *shareReader) number() uint64 {
	v, n := binary.Uvarint(r.b)
	if n <= 0 {
		r.b, r.bad = nil, true
		return 0
	}
	r.b = r.b[n:]
	return v
}

func (r *shareReader) byte() byte {
	if len(r.b) == 0 {
		r.bad = true
		return 0
	}
	c := r.b[0]
	r.b = r.b[1:]
	return c
}

func (r *shareReader) string() string {
	n := r.number()
	if n > uint64(len(r.b)) {
		r.b, r.bad = nil, true
		return ""
	}
	s := string(r.b[:n])
	r.b = r.b[n:]
	return s
}

func (r *shareReader) strings() []string {
	var list []string
	for n := r.number(); n > 0 && !r.bad; n-- {
		list = append(list, r.string())
	}
	return list
}

func encodeEdit(e shareEdit) []byte {
	return appendStrings([]byte{byte(e.kind), e.key}, e.paths)
}

func decodeEdit(b []byte) (shareEdit, error) {
	r := shareReader{b: b}
	e := shareEdit{kind: shareEditKind(r.byte()), key: r.byte(), paths: r.strings()}
	if r.bad || len(r.b) > 0 || !e.valid() {
		return shareEdit{}, errShareFrame
	}
	return e, nil
}

func encodeContents(c *fmContents) []byte {
	cut, copied := c.clipboard.lists()
	b := appendStrings(appendStrings(nil, cut), copied)
	b = binary.AppendUvarint(b, uint64(len(c.bookmarks)))
	for _, key := range slices.Sorted(maps.Keys(c.bookmarks)) {
		b = appendString(append(b, key), c.bookmarks[key])
	}
	return b
}

func (r *shareReader) contents() fmContents {
	cut := r.strings()
	c := fmContents{clipboard: *newClipboardLists(cut, r.strings())}
	for n := r.number(); n > 0 && !r.bad; n-- {
		key := r.byte()
		c.apply(shareEdit{shareEditBookmark, key, []string{r.string()}})
	}
	return c
}

// writeShareFrame sends the parts as one frame.
func writeShareFrame(w io.Writer, parts ...[]byte) error {
	size := 0
	for _, p := range parts {
		size += len(p)
	}
	frame := binary.BigEndian.AppendUint32(make([]byte, 0, 4+size), uint32(size))
	for _, p := range parts {
		frame = append(frame, p...)
	}
	_, err := w.Write(frame)
	return err
}

func readShareFrame(r io.Reader) ([]byte, error) {
	var size [4]byte
	if _, err := io.ReadFull(r, size[:]); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(size[:])
	if n > maxShareFrame {
		return nil, errShareFrame
	}
	b := make([]byte, n)
	_, err := io.ReadFull(r, b)
	return b, err
}

// ----- The pane's side -----

// fmShare is what the UI loop has of the shared contents.
type fmShare struct {
	// contents are what the hub told last, with the edits made here that it
	// has not confirmed.
	contents fmContents
	link     *shareLink // nil when nothing is shared, as in tests
	// told is set once the hub told the contents.
	told bool
}

// shareLink keeps a file manager connected to the hub, in goroutines of its
// own. The UI loop never waits for it, except where it says so.
type shareLink struct {
	join func() (net.Conn, error)
	// news gets a report when latest or problem changed. It holds one.
	news chan struct{}
	// wake gets a report when there is an edit to send. It holds one.
	wake chan struct{}
	quit chan struct{} // closed when the file manager ends
	done chan struct{} // closed when the link has ended

	mu     sync.Mutex
	latest *fmContents // told by the hub and not taken yet, or nil
	// problem is what went wrong and was not taken yet, or nil.
	problem error
	// A rejected edit leaves pending, but must still count at shutdown,
	// even if the UI took the error or a later edit succeeded.
	saveFailed bool
	// failed is set while there is no hub to connect to.
	failed  bool
	pending []shareEdit // the edits the hub has not confirmed
	// sent is how many of pending were sent on this connection, and
	// confirmed how many edits of it the hub confirmed.
	sent, confirmed int
}

// startShareLink connects to the hub that join finds.
func startShareLink(join func() (net.Conn, error)) *shareLink {
	l := &shareLink{join: join, news: make(chan struct{}, 1), wake: make(chan struct{}, 1),
		quit: make(chan struct{}), done: make(chan struct{})}
	go l.run()
	return l
}

func signalOnce(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

// run stays connected to a hub until the file manager ends.
func (l *shareLink) run() {
	defer close(l.done)
	// useless is how many hubs in a row went away within a second, without
	// confirming an edit.
	useless := 0
	for {
		conn, err := l.join()
		if err == nil {
			l.mu.Lock()
			l.failed = false
			l.mu.Unlock()
			start := time.Now()
			l.use(conn)
			l.mu.Lock()
			useless++
			if l.confirmed > 0 || time.Since(start) >= time.Second {
				useless = 0
			}
			l.mu.Unlock()
			select {
			case <-l.quit:
				return
			default:
			}
			// A hub can stop just when a pane connects, so the next one is
			// joined at once.
			if useless < 3 {
				continue
			}
			err = errors.New("the process that shares them between panes keeps stopping")
		}
		l.mu.Lock()
		l.failed, l.problem = true, err
		l.mu.Unlock()
		signalOnce(l.news)
		// Nothing polls: the next edit tries again.
		select {
		case <-l.wake:
		case <-l.quit:
			return
		}
	}
}

// use sends edits and takes what the hub tells, until the connection or the
// file manager ends.
func (l *shareLink) use(conn net.Conn) {
	l.mu.Lock()
	l.sent, l.confirmed = 0, 0
	l.mu.Unlock()
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		// This also ends a write that the hub does not take.
		defer conn.Close()
		in := bufio.NewReader(conn)
		for {
			frame, err := readShareFrame(in)
			if err != nil || !l.receive(frame) {
				return
			}
		}
	}()
	sending := make(chan struct{})
	go func() {
		defer close(sending)
		for {
			l.mu.Lock()
			edits := slices.Clone(l.pending[l.sent:])
			l.sent = len(l.pending)
			l.mu.Unlock()
			for _, e := range edits {
				if writeShareFrame(conn, encodeEdit(e)) != nil {
					conn.Close()
					return
				}
			}
			select {
			case <-l.wake:
			case <-gone:
				return
			case <-l.quit:
				return
			}
		}
	}()
	select {
	case <-gone:
	case <-l.quit:
		conn.Close()
	}
	<-gone
	<-sending
}

// receive takes a frame of the hub. It reports false if it is not one.
func (l *shareLink) receive(frame []byte) bool {
	r := shareReader{b: frame}
	handled, problem, contents := int(r.number()), r.string(), r.contents()
	l.mu.Lock()
	defer l.mu.Unlock()
	n := handled - l.confirmed
	if r.bad || n < 0 || n > l.sent {
		return false
	}
	l.pending = slices.Delete(l.pending, 0, n)
	l.sent -= n
	l.confirmed = handled
	l.latest = &contents
	if problem != "" {
		l.saveFailed = true
		l.problem = errors.New(problem)
	}
	signalOnce(l.news)
	return true
}

// edit changes the contents here at once, and has the hub change them for
// every pane.
func (s *fmShare) edit(e shareEdit) {
	s.contents.apply(e)
	if s.link == nil {
		return
	}
	s.link.mu.Lock()
	s.link.pending = append(s.link.pending, e)
	s.link.mu.Unlock()
	signalOnce(s.link.wake)
}

func (l *shareLink) hasFailed() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.failed
}

// newsChan gets a report when there is something to take.
func (s *fmShare) newsChan() <-chan struct{} {
	if s.link == nil {
		return nil
	}
	return s.link.news
}

// take takes what the hub told last, and any problem.
func (s *fmShare) take() error {
	l := s.link
	l.mu.Lock()
	defer l.mu.Unlock()
	problem := l.problem
	l.problem = nil
	if l.latest != nil {
		s.contents, l.latest, s.told = *l.latest, nil, true
		for _, e := range l.pending {
			s.contents.apply(e)
		}
	}
	return problem
}

// close waits for all answers, even after a rejection. It reports whether
// every edit was saved in time.
func (s *fmShare) close() bool {
	l := s.link
	if l == nil {
		return true
	}
	timeout := time.After(2 * time.Second)
	saved := true
	select {
	case <-l.news: // an old report
	default:
	}
	signalOnce(l.wake) // if there was no hub, this tries once more
	for tried := false; saved; {
		l.mu.Lock()
		left, failed, rejected := len(l.pending), l.failed, l.saveFailed
		l.mu.Unlock()
		if left == 0 {
			saved = !rejected
			break
		}
		if failed && tried {
			saved = false
			break
		}
		select {
		case <-l.news:
			tried = true
		case <-timeout:
			saved = false
		}
	}
	close(l.quit)
	return saved
}

// ----- What the file manager does with it -----

// startSharing connects the file manager to the other panes.
func (fm *FileManager) startSharing() {
	fm.share.link = startShareLink(func() (net.Conn, error) {
		dir, err := GetHistoryDir()
		if err != nil {
			return nil, err
		}
		return joinHub(dir)
	})
}

// takeShare takes what the hub told, and says what went wrong.
func (fm *FileManager) takeShare() {
	if err := fm.share.take(); err != nil && fm.statusMsg == "" {
		fm.statusMsg = "Clipboard and bookmarks: " + firstLine(err.Error())
	}
}

// awaitShare waits until the hub has told the contents, for an op that uses
// them right after the file manager started. That takes milliseconds, and
// after a second the op goes on without.
func (fm *FileManager) awaitShare() {
	if fm.share.link == nil {
		return
	}
	timeout := time.After(time.Second)
	for !fm.share.told && !fm.share.link.hasFailed() {
		select {
		case <-fm.share.link.news:
			fm.takeShare()
		case <-timeout:
			return
		}
	}
}

// clipboardPaths leaves out the paths that the clipboard cannot hold: its
// file has a path on each line.
func (fm *FileManager) clipboardPaths(paths []string) []string {
	fit := slices.DeleteFunc(slices.Clone(paths), func(p string) bool { return strings.Contains(p, "\n") })
	if len(fit) < len(paths) {
		fm.statusMsg = "The clipboard cannot hold a name with a line break."
	}
	return fit
}
