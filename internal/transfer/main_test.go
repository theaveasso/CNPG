package transfer

import (
	"testing"

	"github.com/theaveasso/cnpg/internal/platform/testkit"
)

var postgresURL, redisURL string

func TestMain(m *testing.M) {
	testkit.Main(m, func(k *testkit.Kit) {
		postgresURL = k.Postgres("transfer")
		redisURL = k.Redis()
	})
}
