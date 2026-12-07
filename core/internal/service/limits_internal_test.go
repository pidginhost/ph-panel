package service

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

func TestLimitFor(t *testing.T) {
	two, zero := 2, 0
	plan := &models.Plan{MaxDomains: 5, MaxParkedDomains: 4, MaxDatabases: 3, MaxDatabaseUsers: 7}

	assert.Equal(t, 5, limitFor(&models.Account{}, plan, "max_domains"), "plan value without override")
	assert.Equal(t, 2, limitFor(&models.Account{OverrideMaxDomains: &two}, plan, "max_domains"), "override wins")
	assert.Equal(t, 0, limitFor(&models.Account{OverrideMaxDatabases: &zero}, plan, "max_databases"), "a zero override lifts the plan limit")
	assert.Equal(t, 4, limitFor(&models.Account{OverrideMaxDomains: &two}, plan, "max_parked_domains"), "the domain override does not cover parked domains")
	assert.Equal(t, 7, limitFor(&models.Account{}, plan, "max_database_users"))
	assert.Equal(t, 0, limitFor(&models.Account{}, nil, "max_domains"), "no plan means unlimited")
	assert.Equal(t, 2, limitFor(&models.Account{OverrideMaxDomains: &two}, nil, "max_domains"), "override applies without a plan")
}

func TestLimitErrorMessage(t *testing.T) {
	// Tenants and existing clients match on this wording.
	err := &LimitError{Resource: "email forwarder", Count: 3, Limit: 3}
	assert.Equal(t, "email forwarder limit reached (3/3)", err.Error())
}
