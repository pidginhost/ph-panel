package account_test

import (
	"testing"

	"github.com/pidginhost/ph-panel/core/internal/integration"
)

func TestLiveServicesReachable(t *testing.T) {
	integration.RequireLiveServices(t)
}
