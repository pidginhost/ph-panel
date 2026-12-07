package repo_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestDomainIPRuleRepoFindByIDMissing(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	rules := repo.NewDomainIPRuleRepo(db)
	got, err := rules.FindByID(t.Context(), uuid.New())
	require.NoError(t, err)
	assert.Nil(t, got)
}
