package wallet

import (
	"context"
	"fmt"
	"time"
)

const (
	BalancesJob = "balances"

	writersPoll    = 20 * time.Millisecond
	writersTimeout = time.Minute
)

type BalanceSnapshots struct {
	Accounts    int64 `json:"accounts"`
	LastEntryID int64 `json:"last_entry_id"`
}

// SnapshotBalances saves what every account's entries add up to, so a balance only has to read
// the ones after that. It locks nothing that a payment needs.
func (s *Store) SnapshotBalances(ctx context.Context) (BalanceSnapshots, error) {
	last, err := s.settledEntries(ctx)
	if err != nil {
		return BalanceSnapshots{}, fmt.Errorf("snapshot balances: %w", err)
	}
	n, err := s.q.SnapshotBalances(ctx, last)
	if err != nil {
		return BalanceSnapshots{}, fmt.Errorf("snapshot balances: %w", err)
	}
	return BalanceSnapshots{Accounts: n, LastEntryID: last}, nil
}

// settledEntries returns an entry that no entry can still appear before. IDs are given out
// before their transactions commit, so entry 7 can be there while entry 5 isn't yet, and a
// snapshot up to 7 would miss it for ever. Whoever has an ID below the last one we see is
// already writing, so it is enough to wait for the transactions that are open right now.
func (s *Store) settledEntries(ctx context.Context) (int64, error) {
	last, err := s.q.LastEntry(ctx)
	if err != nil {
		return 0, fmt.Errorf("last entry: %w", err)
	}
	newest, err := s.q.NextTransactionID(ctx)
	if err != nil {
		return 0, fmt.Errorf("next transaction: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, writersTimeout)
	defer cancel()
	for {
		finished, err := s.q.AllFinishedBefore(ctx, newest)
		if err != nil {
			return 0, fmt.Errorf("wait for open transactions: %w", err)
		}
		if finished {
			return last, nil
		}
		select {
		case <-ctx.Done():
			return 0, fmt.Errorf("wait for open transactions: %w", ctx.Err())
		case <-time.After(writersPoll):
		}
	}
}

// RunBalanceSnapshots is SnapshotBalances as a job.
func (s *Store) RunBalanceSnapshots(ctx context.Context) (any, error) {
	return s.SnapshotBalances(ctx)
}
