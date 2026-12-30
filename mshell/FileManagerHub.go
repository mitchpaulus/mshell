package main

// The hub: a background process that holds the clipboard and the bookmarks
// for the file managers of all panes (FileManagerShare.go). The first pane
// starts it, and it ends after the last one left. Only the hub uses the
// files, which are there so that the contents outlive it.

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/fnv"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// hubArgument is the first argument of msh that makes it a hub. The second
// is the directory of the files. It is not for users.
const hubArgument = "__fm-hub"

// hubProtocol is the version of what is sent. Change it with the frames, or
// panes of different versions of msh misunderstand each other.
const hubProtocol = 2

const (
	hubStartTimeout = 5 * time.Second  // for a hub to say that it listens
	// hubLockTimeout is how long a new hub waits for the last one to let go
	// of the files. It is shorter than hubStartTimeout, to leave time to say
	// that it did not.
	hubLockTimeout = 2 * time.Second
	hubFirstPane    = 10 * time.Second // for the first pane to connect
	// hubLinger is how long the hub stays after the last pane left. A pane
	// that connects just as it stops must join again, and gives up when that
	// keeps happening, as it did when panes came and went quickly.
	hubLinger = 100 * time.Millisecond
	hubReady        = "ready"
)

// errHubHeld is for a hub that uses the files but that this pane cannot
// reach, since it listens elsewhere: hubSocketPath has the version of the
// protocol and the computer. Two hubs would overwrite each other's files.
var errHubHeld = errors.New("held by panes of another msh version or computer. Quit them.")

// hubSocketPath is where the hub for the files in dir listens. The name has
// the computer's, since a home directory can be shared between computers
// and a socket cannot.
func hubSocketPath(dir string) (string, error) {
	host, _ := os.Hostname()
	h := fnv.New32a()
	h.Write([]byte(host))
	path := filepath.Join(dir, fmt.Sprintf("fm-hub-%d-%08x.sock", hubProtocol, h.Sum32()))
	// Leave room for the terminating NUL even on macOS (104 bytes).
	if len(path) < 104 {
		return path, nil
	}
	// Only the socket moves. Keep the locks beside the data, and give
	// different history directories different names in the private directory.
	short, err := shortHubDir()
	if err != nil {
		return "", err
	}
	id := sha256.Sum256([]byte(path))
	return filepath.Join(short, fmt.Sprintf("%x", id[:16])), nil
}

// ----- Joining -----

// joinHub connects to the hub for the files in dir, and starts it if there
// is none. A lock makes this one step, so two panes do not both start one.
func joinHub(dir string) (net.Conn, error) {
	return joinHubContext(context.Background(), dir)
}

func joinHubContext(ctx context.Context, dir string) (net.Conn, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	unlock, err := lockFileContext(ctx, filepath.Join(dir, "fm-join.lock"))
	if err != nil {
		return nil, err
	}
	defer unlock()
	socket, err := hubSocketPath(dir)
	if err != nil {
		return nil, err
	}
	dial := net.Dialer{Timeout: time.Second}
	if conn, err := dial.DialContext(ctx, "unix", socket); err == nil {
		return conn, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := startHub(ctx, dir); err == errHubHeld {
		return nil, err // short, so that the status line shows what to do
	} else if err != nil {
		return nil, fmt.Errorf("cannot start the process that shares them between panes: %w", err)
	}
	return dial.DialContext(ctx, "unix", socket)
}

// startHub starts a hub process, and waits until it listens. One that does
// not get that far is not left behind.
func startHub(ctx context.Context, dir string) error {
	exe, err := hubExecutable()
	if err != nil {
		return err
	}
	out, hubOut, err := os.Pipe()
	if err != nil {
		return err
	}
	defer out.Close()
	command := func() *exec.Cmd {
		return &exec.Cmd{Path: exe, Args: []string{"msh", hubArgument, dir}, Dir: dir, Stdout: hubOut}
	}
	hub, err := startDetached(command)
	hubOut.Close()
	if err != nil {
		return err
	}
	go hub.Wait()
	answer := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(out).ReadString('\n')
		answer <- strings.TrimSpace(line)
	}()
	select {
	case line := <-answer:
		switch line {
		case hubReady:
			return nil
		case "":
			return errors.New("it stopped")
		case errHubHeld.Error():
			return errHubHeld
		}
		return errors.New(line)
	case <-ctx.Done():
		hub.Process.Kill()
		return ctx.Err()
	case <-time.After(hubStartTimeout):
		hub.Process.Kill()
		return errors.New("it does not answer")
	}
}

// ----- The process -----

// RunFileManagerHub is the hub process. It tells the pane that started it
// on standard output that it is ready, or what is wrong.
func RunFileManagerHub(dir string) int {
	listener, contents, unlock, err := openHub(dir)
	if err != nil {
		fmt.Fprintln(os.Stdout, firstLine(err.Error()))
		return 1
	}
	fmt.Fprintln(os.Stdout, hubReady)
	os.Stdout.Close()
	defer unlock()
	newHub(dir, contents).serve(listener)
	return 0
}

// openHub reads the files and listens for panes. It holds a lock until
// unlock is called or the process ends, so that only one hub uses the files,
// whatever happened to the socket.
func openHub(dir string) (listener net.Listener, contents *fmContents, unlock func(), err error) {
	ctx, cancel := context.WithTimeout(context.Background(), hubLockTimeout)
	defer cancel()
	release, err := lockFileContext(ctx, filepath.Join(dir, "fm-hub.lock"))
	if errors.Is(err, context.DeadlineExceeded) {
		return nil, nil, nil, errHubHeld
	}
	if err != nil {
		return nil, nil, nil, err
	}
	defer func() {
		if err != nil {
			release()
		}
	}()
	if contents, err = loadContents(dir); err != nil {
		return nil, nil, nil, err
	}
	socket, err := hubSocketPath(dir)
	if err != nil {
		return nil, nil, nil, err
	}
	// One left by a hub that crashed.
	if err = os.Remove(socket); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil, err
	}
	listener, err = net.Listen("unix", socket)
	return listener, contents, release, err
}

// hub is the state of the hub process. Only serve uses it.
type hub struct {
	dir      string
	contents *fmContents
	encoded  []byte // contents, as sent
	panes    map[*hubPane]bool
	events   chan hubEvent
	stopped  chan struct{}
}

// hubPane is the hub's side of a connection.
type hubPane struct {
	conn net.Conn
	left chan struct{}
	wake chan struct{} // holds one report that there is something to send

	mu      sync.Mutex
	encoded []byte // the newest contents, or nil when they were sent
	handled uint64 // how many of the pane's edits were handled
	problem string // why the last edit failed, if it was not sent yet
}

// hubEvent is what a connection's reader passes to serve: a new pane, an
// edit, or a pane that left.
type hubEvent struct {
	pane *hubPane
	edit *shareEdit
	left bool
}

func newHub(dir string, contents *fmContents) *hub {
	return &hub{dir: dir, contents: contents, encoded: encodeContents(contents),
		panes: map[*hubPane]bool{}, events: make(chan hubEvent), stopped: make(chan struct{})}
}

// serve handles the panes until the last one leaves. Edits are made one at a
// time, and each is saved before any pane is told.
func (h *hub) serve(listener net.Listener) {
	defer close(h.stopped)
	defer listener.Close()
	go h.accept(listener)
	unused := time.After(hubFirstPane)
	for {
		select {
		case <-unused:
			if unused = nil; len(h.panes) == 0 {
				return
			}
		case e := <-h.events:
			switch {
			case e.left:
				if delete(h.panes, e.pane); len(h.panes) == 0 {
					unused = time.After(hubLinger)
				}
			case e.edit != nil:
				h.apply(e.pane, *e.edit)
			default:
				h.panes[e.pane] = true
				e.pane.tell(h.encoded, false, "")
			}
		}
	}
}

func (h *hub) accept(listener net.Listener) {
	for {
		conn, err := listener.Accept()
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			// Such as too many open files.
			time.Sleep(100 * time.Millisecond)
			continue
		}
		p := &hubPane{conn: conn, left: make(chan struct{}), wake: make(chan struct{}, 1)}
		go p.write(h.stopped)
		go h.read(p)
	}
}

func (h *hub) send(e hubEvent) {
	select {
	case h.events <- e:
	case <-h.stopped:
	}
}

// read passes on a pane's edits until its connection ends.
func (h *hub) read(p *hubPane) {
	h.send(hubEvent{pane: p})
	in := bufio.NewReader(p.conn)
	for {
		frame, err := readShareFrame(in)
		if err != nil {
			break
		}
		edit, err := decodeEdit(frame)
		if err != nil {
			break
		}
		h.send(hubEvent{pane: p, edit: &edit})
	}
	p.conn.Close()
	close(p.left)
	h.send(hubEvent{pane: p, left: true})
}

// apply makes an edit, saves it, and tells every pane. An edit that cannot
// be saved is not made, and its pane is told why.
func (h *hub) apply(from *hubPane, e shareEdit) {
	h.contents.apply(e)
	if err := saveContents(h.dir, h.contents, e.kind); err != nil {
		contents := (&shareReader{b: h.encoded}).contents()
		h.contents = &contents
		from.tell(h.encoded, true, "cannot save: " + err.Error())
		return
	}
	h.encoded = encodeContents(h.contents)
	for p := range h.panes {
		p.tell(h.encoded, p == from, "")
	}
}

// tell publishes a snapshot and its acknowledgement together. Otherwise a
// writer already awake can acknowledge an edit with the previous snapshot.
// Keep a rejection until sent, even if a later snapshot replaces this one.
func (p *hubPane) tell(encoded []byte, answer bool, problem string) {
	p.mu.Lock()
	p.encoded = encoded
	if answer {
		p.handled++
	}
	if problem != "" {
		p.problem = problem
	}
	p.mu.Unlock()
	signalOnce(p.wake)
}

// write sends the pane what it is told.
func (p *hubPane) write(stopped chan struct{}) {
	defer p.conn.Close()
	for {
		select {
		case <-stopped:
			return
		case <-p.left:
			return
		case <-p.wake:
		}
		p.mu.Lock()
		encoded := p.encoded
		head := appendString(binary.AppendUvarint(nil, p.handled), p.problem)
		p.encoded, p.problem = nil, ""
		p.mu.Unlock()
		p.conn.SetWriteDeadline(time.Now().Add(hubReplyTimeout))
		if encoded != nil && writeShareFrame(p.conn, head, encoded) != nil {
			return
		}
	}
}

// ----- The files -----

const (
	clipboardFileName = "fm_clipboard"
	bookmarksFileName = "fm_bookmarks"
)

// loadContents reads the files in dir. One that is not there is empty. If
// one cannot be read, the hub must not start, or it would replace it.
func loadContents(dir string) (*fmContents, error) {
	clipboard, err := os.ReadFile(filepath.Join(dir, clipboardFileName))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	bookmarks, err := os.ReadFile(filepath.Join(dir, bookmarksFileName))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	contents := &fmContents{}
	parseClipboard(contents, string(clipboard))
	parseBookmarks(contents, string(bookmarks))
	return contents, nil
}

// parseClipboard adds the paths of the clipboard's file: lines of cut or
// copy, a tab, and a path. Other lines are left out.
func parseClipboard(c *fmContents, text string) {
	for line := range strings.SplitSeq(text, "\n") {
		op, path, _ := strings.Cut(line, "\t")
		if path == "" {
			continue
		}
		if id, tagged := strings.CutPrefix(op, "cut:"); tagged {
			e := shareEdit{kind: shareEditCut, paths: []string{path}, ids: []string{id}}
			if e.valid() {
				c.apply(e)
			}
		} else if op == "cut" || op == "copy" {
			c.clipboard.add(op, path)
			delete(c.cutIDs, path)
		}
	}
}

func clipboardText(c *fmContents) string {
	var sb strings.Builder
	cut, copied := c.clipboard.lists()
	for _, p := range cut {
		sb.WriteString("cut")
		if id := c.cutIDs[p]; id != "" {
			sb.WriteString(":" + id)
		}
		sb.WriteString("\t" + p + "\n")
	}
	for _, p := range copied {
		sb.WriteString("copy\t" + p + "\n")
	}
	return sb.String()
}

// parseBookmarks adds the bookmarks of their file: lines of a key, a space,
// and a directory.
func parseBookmarks(c *fmContents, text string) {
	for line := range strings.SplitSeq(text, "\n") {
		if len(line) >= 3 && line[1] == ' ' && isBookmarkChar(line[0]) {
			c.apply(shareEdit{kind: shareEditBookmark, key: line[0], paths: []string{line[2:]}})
		}
	}
}

func bookmarksText(c *fmContents) string {
	var sb strings.Builder
	for _, key := range bookmarkKeys {
		if dir, ok := c.bookmarks[byte(key)]; ok {
			sb.WriteString(string(key) + " " + dir + "\n")
		}
	}
	return sb.String()
}

// saveContents writes the file that an edit of this kind changes.
func saveContents(dir string, c *fmContents, kind shareEditKind) error {
	if kind == shareEditBookmark {
		return replaceFile(filepath.Join(dir, bookmarksFileName), bookmarksText(c))
	}
	return replaceFile(filepath.Join(dir, clipboardFileName), clipboardText(c))
}

// replaceFile replaces what a file holds in one step, so that a crash
// leaves the old text or the new. If the file is a link, what it links to is
// replaced.
func replaceFile(path string, text string) error {
	mode := fs.FileMode(0600)
	if target, err := filepath.EvalSymlinks(path); err == nil {
		path = target
	}
	if info, err := os.Stat(path); err == nil {
		mode = info.Mode().Perm()
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".fm-*.new")
	if err != nil {
		return err
	}
	next := file.Name()
	_, err = file.WriteString(text)
	if err == nil {
		err = file.Chmod(mode)
	}
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(next)
		return err
	}
	err = os.Rename(next, path)
	// On Windows a rename fails while another program, such as a virus
	// scanner, has the file open. They do not keep it open for long.
	for wait := 20 * time.Millisecond; err != nil && renameMayWork(err) && wait < 400*time.Millisecond; wait *= 2 {
		time.Sleep(wait)
		err = os.Rename(next, path)
	}
	if err != nil {
		os.Remove(next)
	}
	return err
}
