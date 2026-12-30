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
	"context"
	"crypto/rand"
	"encoding/hex"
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
	cutIDs map[string]string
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
	ids   []string // parallel to paths for cuts and their retirement
}

func (e shareEdit) id(i int) string {
	if len(e.ids) == 0 {
		return "" // clipboard from before versioned cuts
	}
	return e.ids[i]
}

func (c *fmContents) idsFor(paths []string) []string {
	ids := make([]string, len(paths))
	for i, p := range paths {
		ids[i] = c.cutIDs[p]
	}
	return ids
}

func (e shareEdit) valid() bool {
	if len(e.ids) != 0 {
		if len(e.ids) != len(e.paths) || (e.kind != shareEditCut && e.kind != shareEditUncut) {
			return false
		}
		for _, id := range e.ids {
			if id != "" {
				if _, err := hex.DecodeString(id); err != nil || len(id) != 32 {
					return false
				}
			}
		}
	}
	if e.kind == shareEditBookmark {
		return isBookmarkChar(e.key) && len(e.paths) == 1
	}
	return e.kind >= shareEditCut && e.kind <= shareEditClear
}

func (c *fmContents) apply(e shareEdit) {
	switch e.kind {
	case shareEditCut:
		if c.cutIDs == nil {
			c.cutIDs = make(map[string]string)
		}
		for i, p := range e.paths {
			c.clipboard.add("cut", p)
			c.cutIDs[p] = e.id(i)
		}
	case shareEditCopy:
		for _, p := range e.paths {
			c.clipboard.add("copy", p)
			delete(c.cutIDs, p)
		}
	case shareEditUncut:
		for i, p := range e.paths {
			if retireCut(c.cutIDs[p], e.id(i)) {
				c.clipboard.cut.remove(p)
				delete(c.cutIDs, p)
			}
		}
	case shareEditClear:
		c.clipboard = clipboardLists{}
		c.cutIDs = nil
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
	return appendStrings(appendStrings([]byte{byte(e.kind), e.key}, e.paths), e.ids)
}

func decodeEdit(b []byte) (shareEdit, error) {
	r := shareReader{b: b}
	e := shareEdit{kind: shareEditKind(r.byte()), key: r.byte(), paths: r.strings(), ids: r.strings()}
	if r.bad || len(r.b) > 0 || !e.valid() {
		return shareEdit{}, errShareFrame
	}
	return e, nil
}

func encodeContents(c *fmContents) []byte {
	cut, copied := c.clipboard.lists()
	b := appendStrings(appendStrings(nil, cut), copied)
	b = appendStrings(b, c.idsFor(cut))
	b = binary.AppendUvarint(b, uint64(len(c.bookmarks)))
	for _, key := range slices.Sorted(maps.Keys(c.bookmarks)) {
		b = appendString(append(b, key), c.bookmarks[key])
	}
	return b
}

func (r *shareReader) contents() fmContents {
	cut := r.strings()
	copied, ids := r.strings(), r.strings()
	c := fmContents{}
	e := shareEdit{kind: shareEditCut, paths: cut, ids: ids}
	if len(ids) != len(cut) || !e.valid() {
		r.bad = true
		return c
	}
	c.apply(e)
	c.apply(shareEdit{kind: shareEditCopy, paths: copied})
	for n := r.number(); n > 0 && !r.bad; n-- {
		key := r.byte()
		c.apply(shareEdit{kind: shareEditBookmark, key: key, paths: []string{r.string()}})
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
	join func(context.Context) (net.Conn, error)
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
	pendingBytes int
	pending []shareEdit // the edits the hub has not confirmed
	// sent is how many of pending were sent on this connection, and
	// confirmed how many edits of it the hub confirmed.
	sent, confirmed int
	received bool
}

// startShareLink connects to the hub that join finds.
func startShareLink(join func() (net.Conn, error)) *shareLink {
	return startShareLinkContext(func(context.Context) (net.Conn, error) { return join() })
}

func startShareLinkContext(join func(context.Context) (net.Conn, error)) *shareLink {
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

// Even the directory lookup or opening a lock file can get stuck inside
// the kernel. A late connection is closed by its creator, never handed to
// another session. Bound those outstanding calls across built-in sessions.
var joiningHubs = make(chan struct{}, 8)

func (l *shareLink) connect() (net.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), hubStartTimeout+time.Second)
	defer cancel()
	select {
	case joiningHubs <- struct{}{}:
	case <-l.quit:
		return nil, context.Canceled
	case <-ctx.Done():
		return nil, errors.New("too many hub connections still waiting")
	}
	type result struct {
		conn net.Conn
		err  error
	}
	joined := make(chan result)
	go func() {
		defer func() { <-joiningHubs }()
		conn, err := l.join(ctx)
		select {
		case joined <- result{conn, err}:
		case <-ctx.Done():
			if conn != nil {
				conn.Close()
			}
		}
	}()
	select {
	case r := <-joined:
		return r.conn, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-l.quit:
		return nil, context.Canceled
	}
}

// run stays connected to a hub until the file manager ends.
func (l *shareLink) run() {
	defer close(l.done)
	// useless is how many hubs in a row went away within a second, without
	// confirming an edit.
	useless := 0
	for {
		select {
		case <-l.quit:
			return
		default:
		}
		conn, err := l.connect()
		if err == nil {
			l.mu.Lock()
			l.failed = false
			l.mu.Unlock()
			start := time.Now()
			stalled := l.use(conn, hubReplyTimeout)
			l.mu.Lock()
			useless++
			if !stalled && (l.confirmed > 0 || time.Since(start) >= time.Second) {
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

const hubReplyTimeout = 5 * time.Second

// use sends edits and takes what the hub tells, until the connection or the
// file manager ends. It reports whether the hub stopped making progress.
func (l *shareLink) use(conn net.Conn, timeout time.Duration) bool {
	l.mu.Lock()
	l.sent, l.confirmed, l.received = 0, 0, false
	l.mu.Unlock()
	// Idle connections have no deadline. Start one for the first snapshot
	// and again for outstanding edits. Other panes sending updates cannot
	// indefinitely extend the deadline for our own edit.
	progress := make(chan struct{}, 1)
	first := true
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
			signalOnce(progress)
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
			if len(edits) != 0 {
				signalOnce(progress)
			}
			for _, e := range edits {
				conn.SetWriteDeadline(time.Now().Add(timeout))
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
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	waiting, confirmed := true, 0
	for {
		select {
		case <-progress:
			l.mu.Lock()
			initial, count, outstanding := !l.received, l.confirmed, l.sent != 0
			l.mu.Unlock()
			if !initial && !outstanding {
				timer.Stop()
				waiting = false
			} else if !waiting || count != confirmed || first != initial {
				timer.Reset(timeout)
				waiting = true
			}
			first, confirmed = initial, count
			continue
		case <-gone:
		case <-l.quit:
			conn.Close()
		case <-timer.C:
			conn.Close()
			<-gone
			<-sending
			return true
		}
		<-gone
		<-sending
		return false
	}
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
	l.received = true
	for _, e := range l.pending[:n] {
		l.pendingBytes -= e.cost()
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

// Bound memory and the work of replaying local edits over a new snapshot
// when a connection is not making progress.
const maxPendingEdits = 1024
const maxPendingBytes = 16 << 20

func (e shareEdit) cost() int {
	size := 32
	for _, path := range e.paths {
		size += 16 + len(path)
	}
	for _, id := range e.ids {
		size += 16 + len(id)
	}
	return size
}

func (s *fmShare) edit(e shareEdit) bool {
	if e.kind == shareEditCut && len(e.ids) == 0 {
		var nonce [16]byte
		rand.Read(nonce[:])
		id := hex.EncodeToString(nonce[:])
		e.ids = make([]string, len(e.paths))
		for i := range e.ids {
			e.ids[i] = id
		}
	}
	if l := s.link; l != nil {
		size := e.cost()
		l.mu.Lock()
		if len(l.pending) >= maxPendingEdits || size > maxPendingBytes-l.pendingBytes {
			l.mu.Unlock()
			return false
		}
		l.pending = append(l.pending, e)
		l.pendingBytes += size
		l.mu.Unlock()
		signalOnce(l.wake)
	}
	s.contents.apply(e)
	return true
}

func (fm *FileManager) editShare(e shareEdit) {
	if !fm.share.edit(e) {
		fm.fail("Clipboard and bookmarks: too many unsaved changes. Edit skipped.")
	}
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
	problem := l.problem
	l.problem = nil
	if l.latest != nil {
		s.contents, l.latest, s.told = *l.latest, nil, true
		pending := slices.Clone(l.pending)
		l.mu.Unlock()
		for _, e := range pending {
			s.contents.apply(e)
		}
	} else {
		l.mu.Unlock()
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
	fm.share.link = startShareLinkContext(func(ctx context.Context) (net.Conn, error) {
		dir, err := GetHistoryDir()
		if err != nil {
			return nil, err
		}
		return joinHubContext(ctx, dir)
	})
}

// takeShare takes what the hub told, and says what went wrong.
func (fm *FileManager) takeShare() {
	if err := fm.share.take(); err != nil && fm.statusMsg == "" {
		fm.statusMsg = "Clipboard and bookmarks: " + firstLine(err.Error())
	}
}

// Use a ready snapshot, including local edits. Never wait on the socket
// in a key handler and never defer a paste to run unexpectedly later.
func (fm *FileManager) shareReady() bool {
	if fm.share.link == nil {
		return true
	}
	select {
	case <-fm.share.newsChan():
		fm.takeShare()
	default:
	}
	if fm.share.told || fm.share.link.hasFailed() || len(fm.share.contents.bookmarks) > 0 ||
		fm.share.contents.clipboard.cut.len()+fm.share.contents.clipboard.copy.len() > 0 {
		return true
	}
	fm.statusMsg = "Clipboard and bookmarks are still loading. Try again."
	return false
}

// clipboardPaths leaves out the paths that the clipboard cannot hold: its
// file has a path on each line.
func (fm *FileManager) clipboardPaths(paths []string) []string {
	fit := slices.DeleteFunc(slices.Clone(paths), func(p string) bool { return strings.Contains(p, "\n") })
	if len(fit) < len(paths) {
		fm.fail("The clipboard cannot hold a name with a line break.")
	}
	return fit
}
