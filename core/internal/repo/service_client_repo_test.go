package repo_test

import (
	"crypto/sha256"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestServiceCredentialValidation(t *testing.T) {
	r := repo.NewServiceClientRepo(nil)
	for _, list := range [][]string{nil, {""}, {"bad"}, {"0.0.0.0/0"}, {"::/0"}, {"::ffff:0.0.0.0/96"}, {"192.0.2.1", "invalid"}} {
		_, secret, err := r.IssueCredential(t.Context(), uuid.New(), list, nil)
		require.ErrorIs(t, err, repo.ErrInvalidServiceCredential)
		require.Empty(t, secret)
	}
	past := time.Now().Add(-time.Hour)
	_, _, err := r.IssueCredential(t.Context(), uuid.New(), []string{"192.0.2.1"}, &past)
	require.ErrorIs(t, err, repo.ErrInvalidServiceCredential)
}

func TestServiceCredentialRotation(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	name := "svc-" + uuid.NewString()
	clientID := uuid.New()
	_, err := db.Exec(`
		WITH u AS (
		    INSERT INTO users (username, email, password_hash, role)
		    VALUES ($1::text, $1 || '@example.invalid', 'x', 'reseller') RETURNING id
		), p AS (
		    INSERT INTO plans (name, kind) VALUES ($1, 'static') RETURNING id
		)
		INSERT INTO service_clients (id, name, reseller_id, plan_id)
		SELECT $2, $1, u.id, p.id FROM u, p`, name, clientID)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := db.Exec("DELETE FROM service_clients WHERE id=$1", clientID)
		require.NoError(t, err)
		_, err = db.Exec("DELETE FROM plans WHERE name=$1", name)
		require.NoError(t, err)
		_, err = db.Exec("DELETE FROM users WHERE username=$1", name)
		require.NoError(t, err)
	})
	r := repo.NewServiceClientRepo(db)
	ctx := t.Context()
	networks := []string{"192.0.2.1", "2001:db8:1::1/64"}
	exp := time.Now().UTC().Truncate(time.Second).Add(time.Hour)
	c, secret, err := r.IssueCredential(ctx, clientID, networks, &exp)
	require.NoError(t, err)
	require.Regexp(t, "^phsv_[A-Za-z0-9_-]{43}$", secret)
	require.Equal(t, secret[len(secret)-4:], c.LastFour)
	require.Equal(t, []string{"192.0.2.1/32", "2001:db8:1::/64"}, []string(c.AllowedCIDRs))
	b, err := json.Marshal(c)
	require.NoError(t, err)
	require.NotContains(t, string(b), secret)
	require.NotContains(t, string(b), "hash")
	hash := sha256.Sum256([]byte(secret))
	client, stored, err := r.FindCredential(ctx, hash)
	require.NoError(t, err)
	require.NotNil(t, client)
	require.NotNil(t, stored)
	require.Equal(t, clientID, client.ID)
	require.Equal(t, 20, client.RemovalsPerHour)
	require.Equal(t, 100, client.SiteRemovalsPerHour)
	require.Equal(t, c.ID, stored.ID)
	require.NotNil(t, stored.ExpiresAt)
	require.True(t, exp.Equal(*stored.ExpiresAt))
	require.Nil(t, stored.LastUsedAt)
	require.NoError(t, r.MarkCredentialUsed(ctx, c.ID))
	_, stored, err = r.FindCredential(ctx, hash)
	require.NoError(t, err)
	require.NotNil(t, stored)
	require.NotNil(t, stored.LastUsedAt)
	_, missing, err := r.FindCredential(ctx, sha256.Sum256([]byte(strings.Repeat("x", 48))))
	require.NoError(t, err)
	require.Nil(t, missing)

	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range cap(errs) {
		wg.Go(func() {
			_, _, err := r.IssueCredential(ctx, clientID, networks, nil)
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	minted := 0
	for err := range errs {
		if err == nil {
			minted++
			continue
		}
		require.ErrorIs(t, err, repo.ErrTooManyCredentials)
	}
	require.Equal(t, 1, minted)
	_, err = db.Exec("UPDATE service_credentials SET revoked_at=NOW() WHERE id=$1", c.ID)
	require.NoError(t, err)
	_, stored, err = r.FindCredential(ctx, hash)
	require.NoError(t, err)
	require.NotNil(t, stored)
	require.NotNil(t, stored.RevokedAt)
	replacement, _, err := r.IssueCredential(ctx, clientID, networks, nil)
	require.NoError(t, err)
	_, err = db.Exec("UPDATE service_credentials SET expires_at=NOW() WHERE id=$1", replacement.ID)
	require.NoError(t, err)
	_, _, err = r.IssueCredential(ctx, clientID, networks, nil)
	require.NoError(t, err)

	_, err = db.Exec("UPDATE service_clients SET paused=TRUE WHERE id=$1", clientID)
	require.NoError(t, err)
	client, _, err = r.FindCredential(ctx, hash)
	require.NoError(t, err)
	require.NotNil(t, client)
	require.True(t, client.Paused)
	_, err = db.Exec("UPDATE users SET status='suspended' WHERE id=$1", client.ResellerID)
	require.NoError(t, err)
	client, stored, err = r.FindCredential(ctx, hash)
	require.NoError(t, err)
	require.Nil(t, client)
	require.Nil(t, stored)
}
