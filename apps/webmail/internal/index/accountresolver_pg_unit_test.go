package index

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCanonicalMailbox_AcceptsCleanInput(t *testing.T) {
	cases := []struct{ in, want string }{
		{"alice@example.com", "alice@example.com"},
		{" Alice@Example.COM ", "alice@example.com"},
		{"a+tag@host.example.org", "a+tag@host.example.org"},
		{"alice@example.com.", "alice@example.com"},
	}
	for _, c := range cases {
		got, err := canonicalMailbox(c.in)
		require.NoErrorf(t, err, "input=%q", c.in)
		assert.Equal(t, c.want, got)
	}
}

func TestCanonicalMailbox_RejectsBadInput(t *testing.T) {
	bad := []string{
		"",
		" ",
		"no-at",
		"@example.com",
		"alice@",
		"alice@@example.com",
		"alice@exam ple.com",
		"alice/admin@example.com",
		"alice@example.com\n",
		"alice*master@example.com",
	}
	for _, in := range bad {
		_, err := canonicalMailbox(in)
		assert.Errorf(t, err, "expected rejection for %q", in)
	}
}

func TestSplitCanonical(t *testing.T) {
	l, d := splitCanonical("alice@example.com")
	assert.Equal(t, "alice", l)
	assert.Equal(t, "example.com", d)
}

func TestPGAccountResolver_RedactedLog(t *testing.T) {
	var buf bytes.Buffer
	handler := slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})
	r := &PGAccountResolver{logger: slog.New(handler)}
	r.logRedactedMiss("alice@example.com", "no email_accounts row")

	out := buf.String()
	assert.NotContains(t, out, "alice@", "log must not leak local-part")
	assert.Contains(t, out, "domain=example.com")
	assert.Contains(t, out, "local_sha256_prefix=", "must include hash prefix")
	// Sanity: the logged hash prefix matches the first 8 bytes of
	// SHA-256("alice").
	sum := sha256.Sum256([]byte("alice"))
	want := hex.EncodeToString(sum[:8])
	assert.Contains(t, out, "local_sha256_prefix="+want)
	assert.Contains(t, out, `reason="no email_accounts row"`)
}

func TestPGAccountResolver_ResolveByMailboxHitsDBEveryTime(t *testing.T) {
	accountID := uuid.New()
	tenantID := uuid.New()
	nodeID := uuid.New()
	db := &fakeAccountQueryer{rows: []pgx.Row{
		fakeAccountRow{values: []any{accountID, tenantID, nodeID, "active", "active", "active"}},
		fakeAccountRow{values: []any{accountID, tenantID, nodeID, "deleted", "active", "active"}},
	}}
	r := &PGAccountResolver{db: db, logger: discardAccountTestLogger()}

	got, err := r.ResolveByMailbox(context.Background(), "Alice@Example.COM")
	require.NoError(t, err)
	assert.Equal(t, accountID, got.AccountID)
	assert.Equal(t, nodeID, got.NodeID)
	assert.Equal(t, tenantID.String(), got.TenantID)

	_, err = r.ResolveByMailbox(context.Background(), "alice@example.com")
	require.ErrorIs(t, err, ErrAccountNotFound)
	require.Len(t, db.calls, 2, "resolver must not reuse stale account status")
	assert.Equal(t, []any{"alice", "example.com"}, db.calls[0].args)
	assert.Equal(t, []any{"alice", "example.com"}, db.calls[1].args)
}

func TestPGAccountResolver_ResolveByMailboxPermanentMisses(t *testing.T) {
	accountID := uuid.New()
	tenantID := uuid.New()
	nodeID := uuid.New()
	tests := []struct {
		name string
		row  pgx.Row
	}{
		{
			name: "no row",
			row:  fakeAccountRow{err: pgx.ErrNoRows},
		},
		{
			name: "nil node",
			row:  fakeAccountRow{values: []any{accountID, tenantID, nil, "active", "active", "active"}},
		},
		{
			name: "deleted email account",
			row:  fakeAccountRow{values: []any{accountID, tenantID, nodeID, "deleted", "active", "active"}},
		},
		{
			name: "deleted domain",
			row:  fakeAccountRow{values: []any{accountID, tenantID, nodeID, "active", "deleted", "active"}},
		},
		{
			name: "suspended hosting account",
			row:  fakeAccountRow{values: []any{accountID, tenantID, nodeID, "active", "active", "suspended"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db := &fakeAccountQueryer{rows: []pgx.Row{tt.row}}
			r := &PGAccountResolver{db: db, logger: discardAccountTestLogger()}

			_, err := r.ResolveByMailbox(context.Background(), "alice@example.com")
			require.ErrorIs(t, err, ErrAccountNotFound)
			require.Len(t, db.calls, 1)
		})
	}
}

func TestPGAccountResolver_ResolveByMailboxCanceledContextBypassesDB(t *testing.T) {
	db := &fakeAccountQueryer{}
	r := &PGAccountResolver{db: db, logger: discardAccountTestLogger()}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := r.ResolveByMailbox(ctx, "alice@example.com")
	require.ErrorIs(t, err, context.Canceled)
	assert.Empty(t, db.calls)
}

func TestPGAccountLookup_LoadByAccountID(t *testing.T) {
	accountID := uuid.New()
	tenantID := uuid.New()
	nodeID := uuid.New()
	db := &fakeAccountQueryer{rows: []pgx.Row{
		fakeAccountRow{values: []any{tenantID, nodeID, "alice", "example.com", "active", "active", "active"}},
	}}
	lookup := &PGAccountLookup{db: db, logger: discardAccountTestLogger()}

	got, err := lookup.LoadByAccountID(context.Background(), accountID)
	require.NoError(t, err)
	assert.Equal(t, AccountAddress{
		AccountID: accountID,
		NodeID:    nodeID,
		TenantID:  tenantID.String(),
		Mailbox:   "alice@example.com",
	}, got)
	require.Len(t, db.calls, 1)
	assert.Equal(t, []any{accountID}, db.calls[0].args)
}

func TestPGAccountLookup_LoadByAccountIDPermanentMisses(t *testing.T) {
	accountID := uuid.New()
	tenantID := uuid.New()
	nodeID := uuid.New()
	tests := []struct {
		name string
		row  pgx.Row
	}{
		{
			name: "no row",
			row:  fakeAccountRow{err: pgx.ErrNoRows},
		},
		{
			name: "nil node",
			row:  fakeAccountRow{values: []any{tenantID, nil, "alice", "example.com", "active", "active", "active"}},
		},
		{
			name: "deleted email account",
			row:  fakeAccountRow{values: []any{tenantID, nodeID, "alice", "example.com", "deleted", "active", "active"}},
		},
		{
			name: "deleted domain",
			row:  fakeAccountRow{values: []any{tenantID, nodeID, "alice", "example.com", "active", "deleted", "active"}},
		},
		{
			name: "suspended hosting account",
			row:  fakeAccountRow{values: []any{tenantID, nodeID, "alice", "example.com", "active", "active", "suspended"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db := &fakeAccountQueryer{rows: []pgx.Row{tt.row}}
			lookup := &PGAccountLookup{db: db, logger: discardAccountTestLogger()}

			_, err := lookup.LoadByAccountID(context.Background(), accountID)
			require.ErrorIs(t, err, ErrAccountNotFound)
			require.Len(t, db.calls, 1)
		})
	}
}

func TestNewPGAccountResolver_RejectsNilPool(t *testing.T) {
	_, err := NewPGAccountResolver(nil)
	assert.Error(t, err)
}

func TestNewPGAccountLookup_RejectsNilPool(t *testing.T) {
	_, err := NewPGAccountLookup(nil)
	assert.Error(t, err)
}

type fakeAccountQuery struct {
	args []any
}

type fakeAccountQueryer struct {
	rows  []pgx.Row
	calls []fakeAccountQuery
}

func (f *fakeAccountQueryer) QueryRow(_ context.Context, _ string, args ...any) pgx.Row {
	f.calls = append(f.calls, fakeAccountQuery{args: append([]any(nil), args...)})
	if len(f.rows) == 0 {
		return fakeAccountRow{err: pgx.ErrNoRows}
	}
	row := f.rows[0]
	f.rows = f.rows[1:]
	return row
}

type fakeAccountRow struct {
	values []any
	err    error
}

func (r fakeAccountRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) != len(r.values) {
		return fmt.Errorf("fake scan destination count %d does not match values %d", len(dest), len(r.values))
	}
	for i, v := range r.values {
		switch d := dest[i].(type) {
		case *uuid.UUID:
			id, ok := v.(uuid.UUID)
			if !ok {
				return fmt.Errorf("fake scan value %d has type %T, want uuid.UUID", i, v)
			}
			*d = id
		case **uuid.UUID:
			if v == nil {
				*d = nil
				continue
			}
			switch id := v.(type) {
			case uuid.UUID:
				copied := id
				*d = &copied
			case *uuid.UUID:
				*d = id
			default:
				return fmt.Errorf("fake scan value %d has type %T, want uuid.UUID or *uuid.UUID", i, v)
			}
		case *string:
			s, ok := v.(string)
			if !ok {
				return fmt.Errorf("fake scan value %d has type %T, want string", i, v)
			}
			*d = s
		default:
			return fmt.Errorf("fake scan destination %d has unsupported type %T", i, dest[i])
		}
	}
	return nil
}

func discardAccountTestLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}
