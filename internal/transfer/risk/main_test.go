package risk

import (
	"testing"

	"github.com/theaveasso/cnpg/internal/platform/testkit"
)

var redisURL string

func TestMain(m *testing.M) {
	testkit.Main(m, func(k *testkit.Kit) {
		redisURL = k.Redis()
	})
}
