package natsx_test

import (
	"testing"

	"github.com/theaveasso/cnpg/internal/platform/testkit"
)

var natsURL string

func TestMain(m *testing.M) {
	testkit.Main(m, func(k *testkit.Kit) {
		natsURL = k.NATS()
	})
}
