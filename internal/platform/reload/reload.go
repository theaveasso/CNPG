// Package reload reads files that change while a service runs, like certificates and keys.
package reload

import (
	"bytes"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// Interval is how often files are read again, at most. A changed file is in use by the
// first Get after that.
const Interval = 2 * time.Second

// Files is a value made from one or more files.
type Files[T any] struct {
	paths   []string
	parse   func(contents [][]byte) (T, error)
	current atomic.Pointer[T]
	next    atomic.Int64 // when to read the files again

	mu   sync.Mutex
	seen [][]byte // what parse saw last, good or bad
}

// New reads the files in paths, and fails if parse does.
func New[T any](parse func(contents [][]byte) (T, error), paths ...string) (*Files[T], error) {
	f := &Files[T]{paths: paths, parse: parse}
	contents, err := f.read()
	if err != nil {
		return nil, err
	}
	v, err := parse(contents)
	if err != nil {
		return nil, err
	}
	f.seen = contents
	f.current.Store(&v)
	f.next.Store(time.Now().Add(Interval).UnixNano())
	return f, nil
}

// Get returns the value of the files as they are now. While they are missing or broken, for
// example because someone is still writing them, it is the last good one.
func (f *Files[T]) Get() T {
	if f.due() {
		// Everyone waits: after a quiet time, what is in memory can be very old.
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.due() {
			f.refresh()
			f.next.Store(time.Now().Add(Interval).UnixNano())
		}
	}
	return *f.current.Load()
}

func (f *Files[T]) due() bool {
	return time.Now().UnixNano() >= f.next.Load()
}

func (f *Files[T]) refresh() {
	contents, err := f.read()
	if err != nil {
		slog.Warn("can't read a file again, using what it had before", "err", err)
		return
	}
	if slices.EqualFunc(contents, f.seen, bytes.Equal) {
		return
	}
	f.seen = contents
	v, err := f.parse(contents)
	if err != nil {
		slog.Warn("a changed file is not usable yet, using what it had before", "files", f.paths, "err", err)
		return
	}
	f.current.Store(&v)
	slog.Info("files changed, using the new ones", "files", f.paths)
}

func (f *Files[T]) read() ([][]byte, error) {
	contents := make([][]byte, len(f.paths))
	for i, path := range f.paths {
		var err error
		if contents[i], err = os.ReadFile(path); err != nil {
			return nil, fmt.Errorf("read file: %w", err)
		}
	}
	return contents, nil
}
