package reload

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
)

func newFiles(t *testing.T) (*Files[string], func(first, second string)) {
	t.Helper()
	dir := t.TempDir()
	paths := []string{filepath.Join(dir, "a"), filepath.Join(dir, "b")}
	write := func(first, second string) {
		t.Helper()
		for i, s := range []string{first, second} {
			if err := os.WriteFile(paths[i], []byte(s), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	write("1", "1")
	f, err := New(func(c [][]byte) (string, error) {
		if len(c[0]) == 0 || string(c[0]) != string(c[1]) {
			return "", errors.New("empty, or they don't match")
		}
		return string(c[0]), nil
	}, paths...)
	if err != nil {
		t.Fatal(err)
	}
	return f, write
}

func TestFiles(t *testing.T) {
	t.Parallel()
	f, write := newFiles(t)
	steps := []struct {
		name          string
		first, second string
		due           bool
		want          string
	}{
		{"not read again yet", "2", "2", false, "1"},
		{"changed", "2", "2", true, "2"},
		{"half written", "3", "2", true, "2"},
		{"finished", "3", "3", true, "3"},
	}
	for _, tt := range steps {
		write(tt.first, tt.second)
		if tt.due {
			f.next.Store(0)
		}
		if got := f.Get(); got != tt.want {
			t.Errorf("%s: got %q, want %q", tt.name, got, tt.want)
		}
	}

	if err := os.Remove(f.paths[0]); err != nil {
		t.Fatal(err)
	}
	f.next.Store(0)
	if got := f.Get(); got != "3" {
		t.Errorf("a missing file: got %q, want the last good one", got)
	}
}

func TestNobodyGetsTheOldValueLate(t *testing.T) {
	t.Parallel()
	f, write := newFiles(t)
	for i := range 50 {
		want := strconv.Itoa(i + 2)
		write(want, want)
		f.next.Store(0)
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				if got := f.Get(); got != want {
					t.Errorf("got %q, want %q", got, want)
				}
			})
		}
		wg.Wait()
	}
}

func TestNewRefusesBrokenFiles(t *testing.T) {
	t.Parallel()
	bad := func([][]byte) (string, error) { return "", errors.New("bad") }
	if _, err := New(bad); err == nil {
		t.Error("broken: no error")
	}
	if _, err := New(bad, filepath.Join(t.TempDir(), "missing")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing: err = %v", err)
	}
}

func TestGetConcurrently(t *testing.T) {
	t.Parallel()
	f, write := newFiles(t)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 200 {
				f.next.Store(0)
				if v := f.Get(); v != "1" && v != "2" {
					t.Errorf("got %q", v)
				}
			}
		})
	}
	write("2", "2")
	wg.Wait()
}
