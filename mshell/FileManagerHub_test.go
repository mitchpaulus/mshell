package main

import (
	"context"
	"fmt"
	"math/rand"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestMain lets the test program be the hub process that a test starts, or
// a file manager that gets killed.
func TestMain(m *testing.M) {
	if len(os.Args) == 3 && os.Args[1] == hubArgument {
		os.Exit(RunFileManagerHub(os.Args[2]))
	}
	if plan := os.Getenv("FM_TEST_KILL"); plan != "" {
		if runtime.GOOS != "linux" {
			fmTestTrash = func(_ context.Context, path, _ string, _ os.FileInfo) (fmOutcome, error) {
				return fmMoved, os.Rename(path, filepath.Join(os.Getenv("FM_TEST_DIR"), "data", "trashed"))
			}
		}
		fmKillChild(plan, os.Getenv("FM_TEST_DIR"))
		return
	}
	// Nothing that a test overwrites goes to the trash of whoever runs it.
	fmTestTrash = func(_ context.Context, path, _ string, _ os.FileInfo) (fmOutcome, error) { return fmMoved, os.Remove(path) }
	os.Exit(m.Run())
}

// sharePane is the sharing part of a file manager.
type sharePane struct {
	t *testing.T
	fmShare
	problems []string
}

func startSharePane(t *testing.T, dir string) *sharePane {
	p := &sharePane{t: t}
	p.link = startShareLink(func() (net.Conn, error) { return joinHub(dir) })
	return p
}

// wait takes news until ok accepts the contents.
func (p *sharePane) wait(what string, ok func(c *fmContents) bool) {
	p.t.Helper()
	timeout := time.After(10 * time.Second)
	for !p.told || !ok(&p.contents) {
		select {
		case <-p.link.news:
			if err := p.take(); err != nil {
				p.problems = append(p.problems, err.Error())
			}
		case <-timeout:
			p.t.Fatalf("no %s; have %q, problems %q", what, clipboardText(&p.contents)+bookmarksText(&p.contents), p.problems)
		}
	}
}

// leave closes the pane, once all its edits are confirmed.
func (p *sharePane) leave() {
	p.t.Helper()
	if !p.close() {
		p.t.Error("edits were not saved")
	}
	<-p.link.done
}

func copies(paths ...string) shareEdit { return shareEdit{kind: shareEditCopy, paths: paths} }

func holds(paths ...string) func(*fmContents) bool {
	return func(c *fmContents) bool {
		for _, p := range paths {
			if !c.clipboard.copy.has(p) {
				return false
			}
		}
		return true
	}
}

// waitHubEnd waits until no hub uses the files in dir.
func waitHubEnd(t *testing.T, dir string) {
	t.Helper()
	holdHubLock(t, dir)()
}

// holdHubLock takes the files in dir from the hubs, as a hub does that
// listens where no pane of this version looks.
func holdHubLock(t *testing.T, dir string) (unlock func()) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	unlock, err := lockFileContext(ctx, filepath.Join(dir, "fm-hub.lock"))
	if err != nil {
		t.Fatal("the hub did not end:", err)
	}
	return unlock
}

func fileText(t *testing.T, dir, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestShareEncoding(t *testing.T) {
	c := &fmContents{}
	for _, e := range []shareEdit{
		{kind: shareEditCut, paths: []string{"/a", "/b c", "/ü\n"}}, copies("/b c", "/d"),
		{kind: shareEditUncut, paths: []string{"/a"}},
		{kind: shareEditBookmark, key: 'a', paths: []string{"/x"}}, {kind: shareEditBookmark, key: 'Z', paths: []string{""}},
	} {
		again, err := decodeEdit(encodeEdit(e))
		if err != nil || !reflect.DeepEqual(again, e) {
			t.Fatalf("%+v came back as %+v, %v", e, again, err)
		}
		c.apply(again)
		r := shareReader{b: encodeContents(c)}
		got := r.contents()
		if r.bad || len(r.b) > 0 || clipboardText(&got) != clipboardText(c) || !reflect.DeepEqual(got.bookmarks, c.bookmarks) {
			t.Fatalf("contents came back as %+v", got)
		}
	}
	// Anything else is refused, without using much memory.
	rng := rand.New(rand.NewSource(1))
	whole := encodeEdit(copies("/some/path", "/another"))
	for range 20000 {
		b := append([]byte{}, whole[:rng.Intn(len(whole)+1)]...)
		for range rng.Intn(4) {
			if len(b) > 0 {
				b[rng.Intn(len(b))] = byte(rng.Intn(256))
			}
		}
		decodeEdit(b)
		(&shareReader{b: b}).contents()
	}
	if _, err := decodeEdit(whole[:len(whole)-1]); err == nil {
		t.Fatal("a short edit was taken")
	}
}

// Panes that start together, and come and go, lose no edit.
func TestHubManyPanes(t *testing.T) {
	dir := t.TempDir()
	const panes, rounds = 6, 5
	var want []string
	for i := range panes {
		for r := range rounds {
			want = append(want, fmt.Sprintf("/%d-%d", i, r))
		}
	}
	var all sync.WaitGroup
	for i := range panes {
		all.Add(1)
		go func() {
			defer all.Done()
			for r := range rounds {
				p := startSharePane(t, dir)
				p.edit(copies(fmt.Sprintf("/%d-%d", i, r)))
				if !p.close() {
					t.Errorf("pane %d round %d: not saved", i, r)
				}
				<-p.link.done
			}
		}()
	}
	all.Wait()
	last := startSharePane(t, dir)
	last.wait("every edit", holds(want...))
	last.leave()
	waitHubEnd(t, dir)
}

// A pane that does not read holds up no other.
func TestHubStuckPane(t *testing.T) {
	dir := t.TempDir()
	a := startSharePane(t, dir)
	a.wait("first contents", holds())
	stuck, err := joinHub(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer stuck.Close()
	big := strings.Repeat("x", 1000)
	b := startSharePane(t, dir)
	for i := range 30 {
		paths := make([]string, 100)
		for j := range paths {
			paths[j] = fmt.Sprintf("/%s%d-%d", big, i, j)
		}
		a.edit(copies(paths...))
	}
	b.wait("everything", func(c *fmContents) bool { return c.clipboard.copy.len() == 3000 })
	a.leave()
	b.leave()
	stuck.Close()
	waitHubEnd(t, dir)
}

// An edit that cannot be saved is not made, and the pane is told why.
func TestHubCannotSave(t *testing.T) {
	dir := t.TempDir()
	a := startSharePane(t, dir)
	a.edit(copies("/kept"))
	b := startSharePane(t, dir)
	b.wait("copy", holds("/kept"))
	// A directory cannot be replaced by the clipboard file.
	block := filepath.Join(dir, clipboardFileName)
	if err := os.Remove(block); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(block, 0755); err != nil {
		t.Fatal(err)
	}
	b.edit(copies("/lost"))
	b.wait("contents without the edit", func(c *fmContents) bool { return len(b.problems) > 0 && !holds("/lost")(c) && holds("/kept")(c) })
	if !strings.Contains(b.problems[0], "cannot save") {
		t.Errorf("problem %q", b.problems[0])
	}
	// Quit immediately, without taking the failed answer in the UI.
	c := startSharePane(t, dir)
	c.edit(copies("/last"))
	if c.close() {
		t.Error("a rejected final edit counted as saved")
	}
	<-c.link.done
	os.Remove(block)
	b.edit(copies("/works"))
	if b.close() {
		t.Error("a later edit hid the earlier rejection at shutdown")
	}
	<-b.link.done
	a.wait("later copy", func(c *fmContents) bool { return holds("/kept", "/works")(c) && !holds("/lost")(c) })
	a.leave()
	waitHubEnd(t, dir)
	if left, _ := filepath.Glob(filepath.Join(dir, "*.new")); len(left) != 0 {
		t.Errorf("failed save left %v", left)
	}
}

// The writer may still have the initial snapshot queued when several
// edits arrive. Its one reply must agree with every edit it acknowledges.
func TestHubCoalescedAnswer(t *testing.T) {
	here, there := net.Pipe()
	defer there.Close()
	p := &hubPane{conn: here, wake: make(chan struct{}, 1)}
	h := newHub(t.TempDir(), &fmContents{})
	h.panes[p] = true
	p.tell(h.encoded, false, "")
	h.apply(p, copies("/first"))
	p.tell(h.encoded, true, "cannot save")
	h.apply(p, copies("/last"))
	stopped := make(chan struct{})
	defer close(stopped)
	go p.write(stopped)
	there.SetReadDeadline(time.Now().Add(2 * time.Second))
	frame, err := readShareFrame(there)
	if err != nil {
		t.Fatal(err)
	}
	r := shareReader{b: frame}
	n, problem, state := r.number(), r.string(), r.contents()
	if r.bad || n != 3 || problem != "cannot save" || !holds("/first", "/last")(&state) {
		t.Fatalf("handled %d, problem %q, clipboard %q", n, problem, clipboardText(&state))
	}
}

// Each edit overwrites one bookmark with its sequence number. The writer
// can skip intermediate replies, but every reply it sends must match.
func TestHubConcurrentAnswers(t *testing.T) {
	here, there := net.Pipe()
	defer there.Close()
	p := &hubPane{conn: here, wake: make(chan struct{}, 1)}
	stopped := make(chan struct{})
	defer close(stopped)
	go p.write(stopped)
	const edits = 4096
	go func() {
		c := fmContents{bookmarks: map[byte]string{}}
		for i := 1; i <= edits; i++ {
			c.bookmarks['a'] = fmt.Sprint(i)
			p.tell(encodeContents(&c), true, "")
		}
	}()
	there.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		frame, err := readShareFrame(there)
		if err != nil {
			t.Fatal(err)
		}
		r := shareReader{b: frame}
		n, problem, state := r.number(), r.string(), r.contents()
		if r.bad || problem != "" || state.bookmarks['a'] != fmt.Sprint(n) {
			t.Fatalf("acknowledged %d with bookmark %q, problem %q", n, state.bookmarks['a'], problem)
		}
		if n == edits {
			return
		}
	}
}

func TestHubLongHistoryPath(t *testing.T) {
	root := t.TempDir()
	open := func(name string) {
		dir := filepath.Join(root, strings.Repeat(name, 110))
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		p := startSharePane(t, dir)
		t.Cleanup(func() {
			p.leave()
			waitHubEnd(t, dir)
		})
		other := startSharePane(t, dir)
		defer other.leave()
		p.edit(copies(name))
		other.wait("copy", holds(name))
		if got := fileText(t, dir, clipboardFileName); got != "copy\t"+name+"\n" {
			t.Fatalf("clipboard %q", got)
		}
	}
	open("a")
	open("b")
}

// Without a hub a file manager works on its own, says why, and tries again
// with the next edit.
func TestHubCannotStart(t *testing.T) {
	dir := t.TempDir()
	// Not a file, so the hub must not replace it.
	block := filepath.Join(dir, bookmarksFileName)
	if err := os.Mkdir(block, 0755); err != nil {
		t.Fatal(err)
	}
	a := startSharePane(t, dir)
	select {
	case <-a.link.news:
	case <-time.After(10 * time.Second):
		t.Fatal("no news")
	}
	if err := a.take(); err == nil || !strings.Contains(err.Error(), bookmarksFileName) {
		t.Fatalf("problem %v", err)
	}
	a.edit(copies("/x"))
	if !holds("/x")(&a.contents) {
		t.Fatal("the edit is not shown")
	}
	<-a.link.news
	os.Remove(block)
	a.edit(copies("/y"))
	a.wait("both edits", holds("/x", "/y"))
	a.leave()
	waitHubEnd(t, dir)
	if got := fileText(t, dir, clipboardFileName); got != "copy\t/x\ncopy\t/y\n" {
		t.Errorf("clipboard file %q", got)
	}

	if err := os.Mkdir(block, 0755); err != nil {
		os.Remove(block)
		os.Mkdir(block, 0755)
	}
	b := startSharePane(t, dir)
	b.edit(copies("/z"))
	if b.close() {
		t.Error("an edit nobody saved counts as saved")
	}
}

// While a hub of another version has the files, a pane says so. The next
// edit after that hub ended shares both.
func TestHubHeld(t *testing.T) {
	dir := t.TempDir()
	unlock := holdHubLock(t, dir)
	a := startSharePane(t, dir)
	a.edit(copies("/x"))
	select {
	case <-a.link.news:
	case <-time.After(10 * time.Second):
		t.Fatal("no news")
	}
	if err := a.take(); err != errHubHeld {
		t.Errorf("problem %v", err)
	}
	unlock()
	a.edit(copies("/y"))
	a.wait("both edits", holds("/x", "/y"))
	a.leave()
	waitHubEnd(t, dir)
}

// Hubs that keep going away are given up on until the next edit: at once,
// or when they get an edit.
func TestHubGoesAway(t *testing.T) {
	for _, tells := range []bool{false, true} {
		var joins atomic.Int32
		p := &sharePane{t: t}
		p.link = startShareLink(func() (net.Conn, error) {
			joins.Add(1)
			here, there := net.Pipe()
			go func() {
				defer there.Close()
				if tells {
					writeShareFrame(there, []byte{0, 0}, encodeContents(&fmContents{}))
					readShareFrame(there)
				}
			}()
			return here, nil
		})
		for range 2 {
			before := joins.Load()
			p.edit(copies("/x"))
			for end := time.Now().Add(5 * time.Second); !p.link.hasFailed() || joins.Load() == before; {
				if time.Now().After(end) {
					t.Fatal("does not give up")
				}
				time.Sleep(time.Millisecond)
			}
			time.Sleep(20 * time.Millisecond)
			if n := joins.Load(); n > before+7 {
				t.Fatalf("tells %v: %d joins after %d", tells, n, before)
			}
			if err := p.take(); err == nil || !holds("/x")(&p.contents) {
				t.Fatalf("tells %v: problem %v, contents %q", tells, err, clipboardText(&p.contents))
			}
		}
		if p.close() {
			t.Error("an edit nobody saved counts as saved")
		}
		<-p.link.done
	}
}

// The bookmarks file has a directory on each line, so one with a line break
// would come back as other bookmarks.
func TestBookmarkLineBreak(t *testing.T) {
	fm := &FileManager{rows: 20, cols: 80, currentDir: "/x\nb /etc"}
	feedInput(fm, "ma")
	if len(fm.share.contents.bookmarks) != 0 || fm.statusMsg == "" {
		t.Fatalf("bookmarks %q, message %q", fm.share.contents.bookmarks, fm.statusMsg)
	}
}

func TestReplaceFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "file")
	if err := os.WriteFile(path+".new", []byte("unrelated"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"first", "", "third"} {
		if err := replaceFile(path, text); err != nil {
			t.Fatal(err)
		}
		if got := fileText(t, dir, "file"); got != text {
			t.Fatalf("%q, want %q", got, text)
		}
	}
	os.Chmod(path, 0644)
	link := filepath.Join(dir, "link")
	if err := os.Symlink(path, link); err != nil {
		t.Skip("no links:", err)
	}
	if err := replaceFile(link, "through"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(link)
	if err != nil || info.Mode()&os.ModeSymlink == 0 || fileText(t, dir, "file") != "through" {
		t.Fatalf("the link was replaced: %v, %v", info, err)
	}
	if got := fileText(t, dir, "file.new"); got != "unrelated" {
		t.Errorf("overwrote another file with %q", got)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".fm-*.new")); len(left) > 0 {
		t.Errorf("left %v", left)
	}
}

func TestHubWriterEndsWithPane(t *testing.T) {
	h := newHub(t.TempDir(), &fmContents{})
	here, there := net.Pipe()
	defer there.Close()
	p := &hubPane{conn: here, left: make(chan struct{}), wake: make(chan struct{}, 1)}
	done := make(chan struct{})
	defer close(h.stopped)
	go func() { p.write(h.stopped); close(done) }()
	go h.read(p)
	<-h.events
	p.tell(h.encoded, false, "")
	if _, err := readShareFrame(there); err != nil {
		t.Fatal(err)
	}
	there.Close()
	if !(<-h.events).left {
		t.Fatal("pane did not leave")
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("idle writer waited for the whole hub to stop")
	}
}

func TestShareStalledJoin(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	s := fmShare{link: startShareLink(func() (net.Conn, error) {
		close(started)
		<-release
		return nil, os.ErrClosed
	})}
	<-started
	if !s.close() {
		t.Fatal("no changes to save")
	}
	select {
	case <-s.link.done:
	case <-time.After(time.Second):
		t.Fatal("closing waited for the join")
	}
}

func TestShareBoundedQueue(t *testing.T) {
	s := fmShare{link: &shareLink{wake: make(chan struct{}, 1)}}
	for range maxPendingEdits {
		if !s.edit(copies("a")) {
			t.Fatal("queue filled early")
		}
	}
	if s.edit(copies("b")) || holds("b")(&s.contents) {
		t.Fatal("unqueueable edit appeared locally")
	}
}

// An established but silent peer must time out both before the initial
// snapshot and after accepting an edit. A timed-out edit stays pending.
func TestShareReplyTimeout(t *testing.T) {
	for _, edit := range []bool{false, true} {
		here, peer := net.Pipe()
		defer peer.Close()
		l := &shareLink{wake: make(chan struct{}, 1), quit: make(chan struct{}), news: make(chan struct{}, 1)}
		defer close(l.quit)
		result := make(chan bool, 1)
		go func() { result <- l.use(here, 150*time.Millisecond) }()
		if edit {
			peer.SetDeadline(time.Now().Add(time.Second))
			if err := writeShareFrame(peer, []byte{0, 0}, encodeContents(&fmContents{})); err != nil {
				t.Fatal(err)
			}
			select {
			case <-l.news:
			case <-time.After(time.Second):
				t.Fatal("missing first snapshot")
			}
			s := fmShare{link: l}
			s.edit(copies("/a"))
			if _, err := readShareFrame(peer); err != nil {
				t.Fatal(err)
			}
		}
		select {
		case stalled := <-result:
			if !stalled || edit && len(l.pending) != 1 {
				t.Fatalf("stalled=%t, pending=%d", stalled, len(l.pending))
			}
		case <-time.After(2 * time.Second):
			t.Fatal("silent peer blocked the link")
		}
	}
}

// Stop precisely after the save and before the acknowledgement. Reopen
// from disk on each connection and let the actual pane code resend.
func TestHubLostAcknowledgement(t *testing.T) {
	dir := t.TempDir()
	link := &shareLink{wake: make(chan struct{}, 1), news: make(chan struct{}, 1), quit: make(chan struct{})}
	pane := fmShare{link: link}
	pane.edit(copies("/first"))
	for attempt := range 2 {
		contents, err := loadContents(dir)
		if err != nil {
			t.Fatal(err)
		}
		if attempt == 1 && !holds("/first")(contents) {
			t.Fatal("saved edit missing at restart")
		}
		here, peer := net.Pipe()
		defer peer.Close()
		peer.SetDeadline(time.Now().Add(5 * time.Second))
		done := make(chan struct{})
		go func() {
			defer close(done)
			link.use(here, 5*time.Second)
		}()
		b, err := readShareFrame(peer)
		if err != nil {
			t.Fatal(err)
		}
		edit, err := decodeEdit(b)
		if err != nil || !reflect.DeepEqual(edit, copies("/first")) {
			t.Fatalf("attempt %d: %+v, %v", attempt, edit, err)
		}
		h := newHub(dir, contents)
		p := &hubPane{conn: peer, wake: make(chan struct{}, 1)}
		h.panes[p] = true
		h.apply(p, edit)
		if attempt == 0 {
			peer.Close() // discard the queued reply
			<-done
			if len(link.pending) != 1 {
				t.Fatal("an unconfirmed edit was retired")
			}
		} else {
			go p.write(h.stopped)
			if !pane.close() {
				t.Fatal("resent edit was not confirmed")
			}
			close(h.stopped)
			<-done
		}
	}
	if got := fileText(t, dir, clipboardFileName); got != "copy\t/first\n" {
		t.Fatalf("after acknowledged restart: %q", got)
	}
}
