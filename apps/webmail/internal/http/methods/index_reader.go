// Recipient/lookup + Contact/query route to the agent-projection
// indexes. The handlers take an IndexReader collaborator that
// production wires to *index.PGStore, which fronts the
// webmail_recipient_index and webmail_contact_index tables.
package methods

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// IndexReaderRecipientHit mirrors index.RecipientHit so the methods
// package keeps its dependency surface package-local rather than
// pulling git.../internal/index into every test that exercises a
// handler. The wiring layer (cmd/server) adapts *index.PGStore into
// an IndexReader.
type IndexReaderRecipientHit struct {
	EmailLower  string
	DisplayName string
	HitCount    int64
	LastSeenAt  time.Time
}

// IndexReaderContactHit mirrors index.ContactHit for the same
// reason. EmailsLower is the projected JSONB array; the handler
// does not synthesise additional addresses, so an empty slice is
// the right zero value.
type IndexReaderContactHit struct {
	AddressbookSlug string
	ResourceName    string
	UID             string
	ETag            string
	FormattedName   string
	PrimaryEmail    string
	EmailsLower     []string
	UpdatedAt       time.Time
}

// IndexReader is the agent-locality read surface the composer's
// Recipient/lookup + Contact/query handlers call into. The methods
// must be safe for concurrent calls; production wires a single
// *index.PGStore (pgxpool-backed) shared across handlers.
//
// Both methods return an empty slice on no-match. Returning a
// non-nil error stops the RPC and surfaces an internal Problem; the
// agent-locality path never falls back to the panel repo on error
// because the index is authoritative for the composer view (resync
// is the recovery path, not a silent degrade).
type IndexReader interface {
	RecipientLookup(ctx context.Context, accountID uuid.UUID, query string, limit int) ([]IndexReaderRecipientHit, error)
	ContactQuery(ctx context.Context, accountID uuid.UUID, query string, limit int) ([]IndexReaderContactHit, error)
}

// StorageLocality is the /api/info storage_locality wire value the
// SPA still consumes while its DAV and compose code finishes the
// agent-only rewire.
type StorageLocality string

const (
	// StorageLocalityPanel is retained only as a wire value for old
	// frontend branches and tests; production webmail now reports
	// StorageLocalityAgent unconditionally.
	StorageLocalityPanel StorageLocality = "panel"
	// StorageLocalityAgent is the only production locality after the
	// panel-locality stores were retired.
	StorageLocalityAgent StorageLocality = "agent"
)
