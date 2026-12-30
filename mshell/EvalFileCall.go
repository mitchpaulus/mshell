package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
)

// A cancelled binding must give the shell its evaluator back. Only a file
// call with its own argument and result may outlive it. Bound the number
// of workers even if a network mount never comes back.
var evalFileSlots = make(chan struct{}, 16)

func evalFileCall[T any](cancel *evalCancel, call func(string) (T, error), path string) (T, error) {
	if cancel == nil || !cancel.interruptIO {
		return call(path)
	}
	var zero T
	if err := cancel.Err(); err != nil {
		return zero, err
	}
	select {
	case evalFileSlots <- struct{}{}:
	default:
		return zero, errors.New("too many file calls are still waiting")
	}
	done := make(chan struct{})
	var value T
	var err error
	go func() {
		defer close(done)
		defer func() { <-evalFileSlots }()
		value, err = call(path)
	}()
	select {
	case <-done:
		return value, err
	case <-cancel.done:
		return zero, context.Canceled
	}
}

func (c *evalCancel) Err() error {
	if c != nil && c.requested.Load() {
		return context.Canceled
	}
	return nil
}

// Only interruptible file manager quotations use staged replacement.
// Ordinary scripts retain writeFile's in-place and stream semantics.
func bindingWrite(c *evalCancel, path string, data []byte, appendMode bool) error {
	if err := c.Err(); err != nil {
		return err
	}
	// Split without cleaning. In link/../file the OS resolves the link
	// before walking up a directory. Abs or Dir on the original path
	// would first erase link/.. and could select an unrelated file.
	dir, name := filepath.Split(path)
	if name == "" || name == "." || name == ".." {
		return errors.New("a cancellable write requires a file name")
	}
	if dir == "" {
		dir = "."
	}
	original, err := fmStat(dir)
	if err != nil {
		return err
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	abs, err := filepath.Abs(filepath.Join(resolved, name))
	if err != nil {
		return err
	}
	parent, err := fmStat(filepath.Dir(abs))
	if err != nil || !os.SameFile(original, parent) {
		return errFmChanged
	}
	var pins fmPins
	defer pins.close()
	info, err := pins.entry(abs)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if info != nil && info.Mode()&os.ModeSymlink != 0 {
		target, err := filepath.EvalSymlinks(abs)
		if err != nil {
			return err
		}
		abs = target
		info, err = pins.entry(abs)
		if err != nil {
			return err
		}
		parent, err = fmStat(filepath.Dir(abs))
		if err != nil {
			return err
		}
		actual, err := fmStat(path)
		if err != nil || !os.SameFile(info, actual) || info.Mode()&os.ModeSymlink != 0 {
			return errFmChanged
		}
	}
	mode := os.FileMode(0600)
	if info != nil {
		if !info.Mode().IsRegular() {
			return errors.New("a cancellable write requires a regular file")
		}
		// Check write access without truncating. Existing appends commit
		// with one O_APPEND write so concurrent appends are preserved.
		f, err := os.OpenFile(abs, os.O_WRONLY|os.O_APPEND, 0)
		if err != nil {
			return err
		}
		actual, err := f.Stat()
		if err == nil && !os.SameFile(info, actual) {
			err = errFmChanged
		}
		if err == nil {
			err = c.Err()
		}
		if err == nil && appendMode {
			_, err = f.Write(data)
		}
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
		if err != nil || appendMode {
			return err
		}
		mode = info.Mode()
	}
	dest := fmDestination{path: abs, parent: parent, replace: info, discard: true}
	return dest.stage(c, mode, func(out *os.File) error {
		_, err := out.Write(data)
		return err
	})
}

// Keep open, write and close together. On cancellation the worker remains
// responsible for the file, even when open has not yet returned.
func evalWriteFile(cancel *evalCancel, path string, data []byte, appendMode bool) (string, error) {
	if err := cancel.Err(); err != nil {
		return "writing to", err
	}
	return evalFileCall(cancel, func(path string) (string, error) {
		if cancel != nil && cancel.interruptIO {
			return "writing to", bindingWrite(cancel, path, data, appendMode)
		}
		var file *os.File
		var err error
		if appendMode {
			file, err = os.OpenFile(path, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0644)
		} else {
			file, err = os.Create(path)
		}
		if err != nil {
			return "opening", err
		}
		if err := cancel.Err(); err != nil {
			file.Close()
			return "writing to", err
		}
		_, err = file.Write(data)
		closeErr := file.Close()
		if err != nil {
			return "writing to", err
		}
		return "closing", closeErr
	}, path)
}
