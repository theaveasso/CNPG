package postgres_test

import (
	"testing"

	"github.com/theaveasso/cnpg/internal/platform/testkit"
)

var postgresURL string

func TestMain(m *testing.M) {
	testkit.Main(m, func(k *testkit.Kit) {
		postgresURL = k.Postgres("wallet")
	})
}
