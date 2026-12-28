package wallet

import "testing"

func FuzzDecodeCursor(f *testing.F) {
	for _, seed := range []string{"", encodeCursor(1), encodeCursor(1_234_567), encodeCursor(-1), "not a cursor"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, cursor string) {
		id, err := decodeCursor(cursor)
		if err != nil || cursor == "" {
			return
		}
		if id <= 0 || encodeCursor(id) != cursor {
			t.Errorf("decodeCursor(%q) = %d, but %d is written as %q", cursor, id, id, encodeCursor(id))
		}
	})
}
