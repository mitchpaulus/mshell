package main

import (
	"errors"
	"fmt"
	"math/rand"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestMain lets the test program be the hub process that a test starts.
func TestMain(m *testing.M) {
	if len(os.Args) == 3 && os.Args[1] == hubArgument {
		os.Exit(RunFileManagerHub(os.Args[2]))
	}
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
	free := make(chan struct{})
	go func() {
		defer close(free)
		if unlock, err := lockFile(filepath.Join(dir, "fm-hub.lock")); err == nil {
			unlock()
		}
	}()
	select {
	case <-free:
	case <-time.After(10 * time.Second):
		t.Fatal("the hub did not end")
	}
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
		{shareEditBookmark, 'a', []string{"/x"}}, {shareEditBookmark, 'Z', []string{""}},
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

// What one pane does, the others see, and it outlives them.
func TestHubShares(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, bookmarksFileName), []byte("a /before\n"), 0644)
	a, b := startSharePane(t, dir), startSharePane(t, dir)
	for _, p := range []*sharePane{a, b} {
		p.wait("bookmark of before", func(c *fmContents) bool { return c.bookmarks['a'] == "/before" })
	}
	a.edit(copies("/x", "/y"))
	b.wait("copy", holds("/x", "/y"))
	b.edit(shareEdit{kind: shareEditCut, paths: []string{"/y", "/z"}})
	b.edit(shareEdit{shareEditBookmark, 'B', []string{"/marked"}})
	a.wait("cut and bookmark", func(c *fmContents) bool {
		return clipboardText(c) == "cut\t/y\ncut\t/z\ncopy\t/x\n" && c.bookmarks['B'] == "/marked"
	})
	a.leave()
	b.edit(shareEdit{kind: shareEditUncut, paths: []string{"/y"}})
	b.leave()
	waitHubEnd(t, dir)
	if got := fileText(t, dir, clipboardFileName); got != "cut\t/z\ncopy\t/x\n" {
		t.Errorf("clipboard file %q", got)
	}
	if got := fileText(t, dir, bookmarksFileName); got != "a /before\nB /marked\n" {
		t.Errorf("bookmarks file %q", got)
	}
	if _, err := os.Lstat(hubSocketPath(dir)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the socket is left: %v", err)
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
	// In the way of the file that replaces the clipboard's.
	block := filepath.Join(dir, clipboardFileName+".new")
	if err := os.Mkdir(block, 0755); err != nil {
		t.Fatal(err)
	}
	b.edit(copies("/lost"))
	b.wait("contents without the edit", func(c *fmContents) bool { return len(b.problems) > 0 && !holds("/lost")(c) && holds("/kept")(c) })
	if !strings.Contains(b.problems[0], "cannot save") {
		t.Errorf("problem %q", b.problems[0])
	}
	os.Remove(block)
	b.edit(copies("/works"))
	a.wait("later copy", func(c *fmContents) bool { return holds("/kept", "/works")(c) && !holds("/lost")(c) })
	a.leave()
	b.leave()
	waitHubEnd(t, dir)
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

func TestReplaceFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "file")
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
	if left, _ := filepath.Glob(filepath.Join(dir, "*.new")); len(left) > 0 {
		t.Errorf("left %v", left)
	}
}
