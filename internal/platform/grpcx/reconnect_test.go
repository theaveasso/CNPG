package grpcx

import (
	"context"
	"errors"
	"net"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

func TestReconnectKeepsTrying(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		var tries []time.Time
		conn, err := grpc.NewClient("passthrough:///wallet", Reconnect(),
			grpc.WithTransportCredentials(insecure.NewCredentials()),
			grpc.WithDefaultServiceConfig(`{"loadBalancingConfig": [{"round_robin": {}}]}`),
			grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) {
				mu.Lock()
				defer mu.Unlock()
				tries = append(tries, time.Now())
				return nil, errors.New("down")
			}))
		if err != nil {
			t.Fatal(err)
		}
		conn.Connect()
		time.Sleep(10 * time.Minute)
		conn.Close()

		mu.Lock()
		defer mu.Unlock()
		if len(tries) < 200 {
			t.Errorf("%d tries in 10 minutes, want at least 200", len(tries))
		}
		for i := 1; i < len(tries); i++ {
			if wait := tries[i].Sub(tries[i-1]); wait > 3*time.Second {
				t.Errorf("waited %s before try %d, want at most 3s", wait, i+1)
			}
		}
	})
}
