package money

import "testing"

func TestMaxAmount(t *testing.T) {
	t.Parallel()
	tests := []struct {
		currency string
		want     int64
	}{
		{"USD", 100_000_000},
		{"KHR", 400_000_000_000},
		{"EUR", 100_000_000},
		{"", 100_000_000},
	}
	for _, tt := range tests {
		t.Run(tt.currency, func(t *testing.T) {
			t.Parallel()
			if got := MaxAmount(tt.currency); got != tt.want {
				t.Errorf("got %d, want %d", got, tt.want)
			}
		})
	}
}
