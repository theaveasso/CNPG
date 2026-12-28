// Package e2e starts every service, the way make run-all does, and uses them like a client.
package e2e

import (
	"testing"

	"github.com/theaveasso/cnpg/internal/platform/testkit"
)

var infra struct{ postgres, nats, redis, smtp, mail string }

func TestMain(m *testing.M) {
	testkit.Main(m, func(k *testkit.Kit) {
		infra.postgres = k.Postgres("wallet")
		infra.nats = k.NATS()
		infra.redis = k.Redis()
		infra.smtp, infra.mail = k.Mailpit()
	})
}
