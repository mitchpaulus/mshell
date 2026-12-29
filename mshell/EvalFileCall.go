package main

import (
	"context"
	"errors"
	"os"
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

// Keep open, write and close together. On cancellation the worker remains
// responsible for the file, even when open has not yet returned.
func evalWriteFile(cancel *evalCancel, path string, data []byte, appendMode bool) (string, error) {
	return evalFileCall(cancel, func(path string) (string, error) {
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
		if cancel != nil && cancel.requested.Load() {
			file.Close()
			return "writing to", context.Canceled
		}
		_, err = file.Write(data)
		closeErr := file.Close()
		if err != nil {
			return "writing to", err
		}
		return "closing", closeErr
	}, path)
}
