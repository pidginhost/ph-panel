package account

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

type wafAccountLookupStub struct {
	account *models.Account
	err     error
}

func (s wafAccountLookupStub) FindByID(context.Context, uuid.UUID) (*models.Account, error) {
	return s.account, s.err
}

type wafHealthLookupStub struct {
	health *models.NodeHealth
	err    error
}

func (s wafHealthLookupStub) Get(context.Context, uuid.UUID) (*models.NodeHealth, error) {
	return s.health, s.err
}

func TestCapabilityAvailableForAccountFailsClosed(t *testing.T) {
	nodeID := uuid.New()
	lookupErr := errors.New("lookup failed")
	now := time.Date(2026, time.September, 1, 12, 0, 0, 0, time.UTC)
	staleAfter := 30 * time.Second
	tests := []struct {
		name     string
		accounts wafAccountLookupStub
		health   wafHealthLookupStub
		want     bool
	}{
		{
			name:     "capability reported",
			accounts: wafAccountLookupStub{account: &models.Account{NodeID: &nodeID}},
			health: wafHealthLookupStub{health: &models.NodeHealth{
				ReceivedAt:   now.Add(-staleAfter / 2),
				Capabilities: []string{capabilityWAF},
			}},
			want: true,
		},
		{name: "account lookup error", accounts: wafAccountLookupStub{err: lookupErr}},
		{name: "account missing"},
		{name: "account not placed", accounts: wafAccountLookupStub{account: &models.Account{}}},
		{
			name:     "health lookup error",
			accounts: wafAccountLookupStub{account: &models.Account{NodeID: &nodeID}},
			health:   wafHealthLookupStub{err: lookupErr},
		},
		{
			name:     "health row missing",
			accounts: wafAccountLookupStub{account: &models.Account{NodeID: &nodeID}},
		},
		{
			name:     "health timestamp missing",
			accounts: wafAccountLookupStub{account: &models.Account{NodeID: &nodeID}},
			health: wafHealthLookupStub{health: &models.NodeHealth{
				Capabilities: []string{capabilityWAF},
			}},
		},
		{
			name:     "health row stale",
			accounts: wafAccountLookupStub{account: &models.Account{NodeID: &nodeID}},
			health: wafHealthLookupStub{health: &models.NodeHealth{
				ReceivedAt:   now.Add(-staleAfter - time.Second),
				Capabilities: []string{capabilityWAF},
			}},
		},
		{
			name:     "capability not reported",
			accounts: wafAccountLookupStub{account: &models.Account{NodeID: &nodeID}},
			health: wafHealthLookupStub{health: &models.NodeHealth{
				ReceivedAt: now,
			}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, capabilityAvailableForAccount(
				t.Context(), uuid.New(), capabilityWAF, now, staleAfter, tt.accounts, tt.health,
			))
		})
	}
}
