package gateway

import (
	"testing"

	"github.com/theaveasso/cnpg/internal/platform/testkit"
)

var walletURL, transferURL, redisURL string

func TestMain(m *testing.M) {
	testkit.Main(m, func(k *testkit.Kit) {
		walletURL = k.Postgres("wallet")
		transferURL = k.Postgres("transfer")
		redisURL = k.Redis()
	})
}
