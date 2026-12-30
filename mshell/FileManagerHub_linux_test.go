package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// hubProcesses finds the hubs for the files in dir.
func hubProcesses(dir string) (pids []int) {
	found, _ := filepath.Glob("/proc/[0-9]*/cmdline")
	for _, path := range found {
		data, _ := os.ReadFile(path)
		args := strings.Split(string(data), "\x00")
		if len(args) >= 3 && args[1] == hubArgument && args[2] == dir {
			var pid int
			fmt.Sscanf(path, "/proc/%d/", &pid)
			pids = append(pids, pid)
		}
	}
	return pids
}

// Hubs that are killed at any moment lose no edit, and the panes go on with
// the next hub. The end of the terminal a hub was started from does not end
// it, and it keeps no directory of a pane in use.
func TestHubKilled(t *testing.T) {
	dir := t.TempDir()
	a, b := startSharePane(t, dir), startSharePane(t, dir)
	var want []string
	kills := 0
	for i := range 40 {
		path := fmt.Sprintf("/%d", i)
		want = append(want, path)
		if i%2 == 0 {
			a.edit(copies(path))
		} else {
			b.edit(copies(path))
		}
		time.Sleep(time.Duration(i%7) * time.Millisecond)
		// Killed once a second at most, as each pane's link allows.
		if i%20 == 10 {
			for _, pid := range hubProcesses(dir) {
				syscall.Kill(pid, syscall.SIGKILL)
				kills++
			}
		}
	}
	if kills == 0 {
		t.Fatal("no hub to kill")
	}
	a.wait("every edit", holds(want...))
	b.wait("every edit", holds(want...))
	pids := hubProcesses(dir)
	if len(pids) != 1 {
		t.Fatalf("hubs %v", pids)
	}
	if sid, err := unix.Getsid(pids[0]); err != nil || sid != pids[0] {
		t.Errorf("session %d of process %d, %v", sid, pids[0], err)
	}
	if cwd, _ := os.Readlink(fmt.Sprintf("/proc/%d/cwd", pids[0])); cwd != dir {
		t.Errorf("working directory %q", cwd)
	}
	a.leave()
	b.leave()
	waitHubEnd(t, dir)
	if got := len(strings.Split(fileText(t, dir, clipboardFileName), "\n")) - 1; got != len(want) {
		t.Errorf("%d lines in the file, want %d", got, len(want))
	}
}


// A pane that quits while its hub waits for the files takes the hub along.
func TestHubJoinCancelled(t *testing.T) {
	dir := t.TempDir()
	defer holdHubLock(t, dir)()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	joined := make(chan error, 1)
	go func() {
		_, err := joinHubContext(ctx, dir)
		joined <- err
	}()
	// Less than hubLockTimeout, after which the hub ends by itself.
	end := time.Now().Add(hubLockTimeout / 2)
	for len(hubProcesses(dir)) == 0 {
		if time.Now().After(end) {
			t.Fatal("no hub started")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	if err := <-joined; !errors.Is(err, context.Canceled) {
		t.Errorf("joined with %v", err)
	}
	for len(hubProcesses(dir)) > 0 {
		if time.Now().After(end) {
			t.Fatal("the hub was left behind")
		}
		time.Sleep(time.Millisecond)
	}
}
