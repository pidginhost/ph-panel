package repo

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"

	"github.com/pidginhost/ph-panel/core/internal/crypto"
	"github.com/pidginhost/ph-panel/core/internal/models"
)

var (
	ErrCSMSecretsNotFound   = errors.New("csm agent secrets not found")
	ErrCSMHostnameAmbiguous = errors.New("csm hostname matches multiple nodes")
	// ErrCSMVerdictReplay is a verdict request whose nonce the panel has
	// already answered for the node.
	ErrCSMVerdictReplay     = errors.New("csm verdict nonce already answered")
	errCSMSecretInsertRaced = errors.New("csm agent secret insert raced")
)

// CSMRepo owns the panel-side state for CSM integration. Secret values are
// encrypted at rest next to their SHA-256 hashes.
type CSMRepo struct {
	db      *sql.DB
	keyring *crypto.Keyring
}

func NewCSMRepo(db *sql.DB, keyring *crypto.Keyring) *CSMRepo {
	return &CSMRepo{db: db, keyring: keyring}
}

// SQL column list, not embedded credentials. Names contain
// "token"/"hmac" so gosec G101 fires; the values are encrypted bytes
// stored in the database, not literal secrets.
const csmSecretSelect = `node_id, webhook_hmac_enc, verdict_hmac_enc, created_at, updated_at` // #nosec G101 -- SQL column list, not a credential

func (r *CSMRepo) EnsureAgentSecrets(ctx context.Context, nodeID uuid.UUID) (*models.CSMAgentSecrets, error) {
	existing, err := r.findAgentSecrets(ctx, nodeID, true)
	if err == nil {
		return existing, nil
	}
	if !errors.Is(err, ErrCSMSecretsNotFound) {
		return nil, err
	}

	fresh, err := generateCSMSecrets(nodeID)
	if err != nil {
		return nil, err
	}
	if err := r.createAgentSecrets(ctx, fresh); err != nil {
		if errors.Is(err, errCSMSecretInsertRaced) {
			return r.findAgentSecrets(ctx, nodeID, true)
		}
		return nil, err
	}
	return fresh, nil
}

func (r *CSMRepo) UpsertAgentSecrets(ctx context.Context, s *models.CSMAgentSecrets) error {
	if s == nil {
		return errors.New("repo: nil CSMAgentSecrets")
	}
	if s.NodeID == uuid.Nil {
		return errors.New("repo: CSMAgentSecrets.NodeID is required")
	}
	webhookHash, webhookEnc, err := r.encryptSecret("webhook_hmac", s.WebhookHMAC)
	if err != nil {
		return err
	}
	verdictHash, verdictEnc, err := r.encryptSecret("verdict_hmac", s.VerdictHMAC)
	if err != nil {
		return err
	}

	err = r.db.QueryRowContext(ctx,
		`INSERT INTO csm_agent_secrets
			(node_id, webhook_hmac_hash, webhook_hmac_enc, verdict_hmac_hash, verdict_hmac_enc)
		 VALUES ($1, $2, $3, $4, $5)
		 ON CONFLICT (node_id) DO UPDATE SET
			webhook_hmac_hash = EXCLUDED.webhook_hmac_hash,
			webhook_hmac_enc = EXCLUDED.webhook_hmac_enc,
			verdict_hmac_hash = EXCLUDED.verdict_hmac_hash,
			verdict_hmac_enc = EXCLUDED.verdict_hmac_enc,
			updated_at = NOW()
		 RETURNING created_at, updated_at`,
		s.NodeID, webhookHash, webhookEnc, verdictHash, verdictEnc,
	).Scan(&s.CreatedAt, &s.UpdatedAt)
	if err != nil {
		return fmt.Errorf("upsert csm secrets: %w", err)
	}
	return nil
}

func (r *CSMRepo) createAgentSecrets(ctx context.Context, s *models.CSMAgentSecrets) error {
	webhookHash, webhookEnc, err := r.encryptSecret("webhook_hmac", s.WebhookHMAC)
	if err != nil {
		return err
	}
	verdictHash, verdictEnc, err := r.encryptSecret("verdict_hmac", s.VerdictHMAC)
	if err != nil {
		return err
	}

	err = r.db.QueryRowContext(ctx,
		`INSERT INTO csm_agent_secrets
			(node_id, webhook_hmac_hash, webhook_hmac_enc, verdict_hmac_hash, verdict_hmac_enc)
		 VALUES ($1, $2, $3, $4, $5)
		 ON CONFLICT (node_id) DO NOTHING
		 RETURNING created_at, updated_at`,
		s.NodeID, webhookHash, webhookEnc, verdictHash, verdictEnc,
	).Scan(&s.CreatedAt, &s.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return errCSMSecretInsertRaced
	}
	if err != nil {
		return fmt.Errorf("create csm secrets: %w", err)
	}
	return nil
}

// FindAgentSecrets returns the secrets a node signs CSM requests with. A
// revoked node has none, so it can no longer report findings or ask for
// verdicts.
func (r *CSMRepo) FindAgentSecrets(ctx context.Context, nodeID uuid.UUID) (*models.CSMAgentSecrets, error) {
	return r.findAgentSecrets(ctx, nodeID, false)
}

func (r *CSMRepo) findAgentSecrets(ctx context.Context, nodeID uuid.UUID, includeRevoked bool) (*models.CSMAgentSecrets, error) {
	if nodeID == uuid.Nil {
		return nil, ErrCSMSecretsNotFound
	}
	// #nosec G202 -- prefixColumns operates only on the hardcoded csmSecretSelect string literal; no user input flows into the SQL.
	row := r.db.QueryRowContext(ctx,
		`SELECT `+prefixColumns("s", csmSecretSelect)+`
		 FROM csm_agent_secrets s
		 JOIN nodes n ON n.id = s.node_id
		 WHERE s.node_id = $1 AND ($2 OR n.revoked_at IS NULL)`, nodeID, includeRevoked)
	s, err := r.scanSecrets(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrCSMSecretsNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("find csm secrets: %w", err)
	}
	return s, nil
}

func (r *CSMRepo) FindAgentSecretsByHostname(ctx context.Context, hostname string) (*models.CSMAgentSecrets, error) {
	hostname = strings.TrimSpace(hostname)
	if hostname == "" {
		return nil, ErrCSMSecretsNotFound
	}
	// #nosec G202 -- prefixColumns operates only on the hardcoded csmSecretSelect string literal; no user input flows into the SQL.
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+prefixColumns("s", csmSecretSelect)+`
		 FROM csm_agent_secrets s
		 JOIN nodes n ON n.id = s.node_id
		 WHERE LOWER(n.hostname) = LOWER($1) AND n.revoked_at IS NULL
		 ORDER BY n.updated_at DESC
		 LIMIT 2`, hostname)
	if err != nil {
		return nil, fmt.Errorf("find csm secrets by hostname: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	var found []*models.CSMAgentSecrets
	for rows.Next() {
		s, err := r.scanSecrets(rows)
		if err != nil {
			return nil, fmt.Errorf("scan csm secrets by hostname: %w", err)
		}
		found = append(found, s)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	switch len(found) {
	case 0:
		return nil, ErrCSMSecretsNotFound
	case 1:
		return found[0], nil
	default:
		return nil, ErrCSMHostnameAmbiguous
	}
}

// ResolveFindingAccount returns the live account on nodeID that a CSM
// finding names, or nil when none does. A hosting username wins, in the
// order given; a domain or subdomain name (lowercase, no trailing dot) is
// the fallback. Accounts on other nodes never match, since the same
// username or domain there is not the tenant this node reported on.
func (r *CSMRepo) ResolveFindingAccount(ctx context.Context, nodeID uuid.UUID, usernames []string, domain string) (*uuid.UUID, error) {
	if usernames == nil {
		usernames = []string{}
	}
	var id uuid.UUID
	err := r.db.QueryRowContext(ctx,
		`SELECT id FROM (
		     SELECT a.id, array_position($2::text[], u.username::text) AS rank
		       FROM accounts a
		       JOIN users u ON u.id = a.user_id
		      WHERE a.node_id = $1 AND a.status <> 'deleted'
		        AND u.username = ANY($2::text[])
		     UNION ALL
		     SELECT a.id, cardinality($2::text[]) + 1
		       FROM domains d
		       JOIN accounts a ON a.id = d.account_id
		      WHERE a.node_id = $1 AND a.status <> 'deleted' AND d.status <> 'deleted'
		        AND lower(d.name) = $3
		     UNION ALL
		     SELECT a.id, cardinality($2::text[]) + 1
		       FROM subdomains s
		       JOIN domains d ON d.id = s.domain_id
		       JOIN accounts a ON a.id = s.account_id
		      WHERE a.node_id = $1 AND a.status <> 'deleted'
		        AND s.status <> 'deleted' AND d.status <> 'deleted'
		        AND lower(s.prefix || '.' || d.name) = $3
		 ) candidates
		 ORDER BY rank, id
		 LIMIT 1`,
		nodeID, pq.Array(usernames), domain,
	).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("resolve csm finding account: %w", err)
	}
	return &id, nil
}

func (r *CSMRepo) UpsertFinding(ctx context.Context, f *models.CSMFinding) (bool, error) {
	if f == nil {
		return false, errors.New("repo: nil CSMFinding")
	}
	if f.NodeID == uuid.Nil {
		return false, errors.New("repo: CSMFinding.NodeID is required")
	}
	if f.RemoteFindingID == "" {
		return false, errors.New("repo: CSMFinding.RemoteFindingID is required")
	}
	if f.Check == "" {
		f.Check = "unknown"
	}
	if f.Payload == nil {
		f.Payload = json.RawMessage("{}")
	}
	if f.OccurredAt.IsZero() {
		f.OccurredAt = time.Now().UTC()
	}

	// A repeat keeps the row's first sighting and takes everything else,
	// attribution included, from the newest one. Lock and recheck account
	// ownership because a move or deletion can race the handler's lookup.
	// FOR SHARE on the node also orders the write against revocation;
	// the foreign key's weaker lock does not block revoked_at updates.
	var inserted bool
	err := r.db.QueryRowContext(ctx,
		`WITH trusted_node AS (
			SELECT id FROM nodes WHERE id = $1 AND revoked_at IS NULL FOR SHARE
		 )
		 INSERT INTO csm_findings
			(node_id, remote_finding_id, hostname, check_name, severity, message, details,
			 source_ip, tenant_id, domain, mailbox, payload, occurred_at, attacker, account_id)
		 SELECT trusted_node.id, $2, $3, $4, $5, $6, $7, NULLIF($8, ''), NULLIF($9, ''), NULLIF($10, ''), NULLIF($11, ''), $12, $13,
		         NULLIF($14, ''), (SELECT id FROM accounts
		             WHERE id = $15 AND node_id = $1 AND status <> 'deleted' FOR SHARE)
		 FROM trusted_node
		 ON CONFLICT (node_id, remote_finding_id) DO UPDATE SET
			hostname = EXCLUDED.hostname,
			check_name = EXCLUDED.check_name,
			severity = EXCLUDED.severity,
			message = EXCLUDED.message,
			details = EXCLUDED.details,
			source_ip = EXCLUDED.source_ip,
			tenant_id = EXCLUDED.tenant_id,
			domain = EXCLUDED.domain,
			mailbox = EXCLUDED.mailbox,
			payload = EXCLUDED.payload,
			attacker = EXCLUDED.attacker,
			account_id = EXCLUDED.account_id,
			last_seen_at = NOW(),
			occurrences = csm_findings.occurrences + 1
		 RETURNING id, first_seen_at, last_seen_at, occurrences, (xmax = 0) AS inserted, account_id`,
		f.NodeID, f.RemoteFindingID, f.Hostname, f.Check, f.Severity, f.Message, f.Details,
		f.SourceIP, f.TenantID, f.Domain, f.Mailbox, []byte(f.Payload), f.OccurredAt,
		f.Attacker, f.AccountID,
	).Scan(&f.ID, &f.FirstSeenAt, &f.LastSeenAt, &f.Occurrences, &inserted, &f.AccountID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrCSMSecretsNotFound
	}
	if err != nil {
		return false, fmt.Errorf("upsert csm finding: %w", err)
	}
	return inserted, nil
}

// csmFindingViewSelect reads a finding with its node and account names.
const csmFindingViewSelect = `SELECT f.id, f.node_id, f.remote_finding_id, f.hostname, f.check_name, f.severity,
       f.message, f.details, COALESCE(f.source_ip, ''), COALESCE(f.attacker, ''),
       COALESCE(f.tenant_id, ''), f.account_id, COALESCE(f.domain, ''), COALESCE(f.mailbox, ''),
       f.payload, f.occurred_at, f.first_seen_at, f.last_seen_at, f.occurrences,
       COALESCE(n.hostname, ''), COALESCE(u.username, '')
  FROM csm_findings f
  JOIN nodes n ON n.id = f.node_id
  LEFT JOIN accounts a ON a.id = f.account_id
  LEFT JOIN users u ON u.id = a.user_id`

func scanCSMFindingView(row interface{ Scan(...any) error }) (models.CSMFindingView, error) {
	var (
		v       models.CSMFindingView
		payload []byte
	)
	err := row.Scan(&v.ID, &v.NodeID, &v.RemoteFindingID, &v.Hostname, &v.Check, &v.Severity,
		&v.Message, &v.Details, &v.SourceIP, &v.Attacker,
		&v.TenantID, &v.AccountID, &v.Domain, &v.Mailbox,
		&payload, &v.OccurredAt, &v.FirstSeenAt, &v.LastSeenAt, &v.Occurrences,
		&v.NodeHostname, &v.AccountUsername)
	v.Payload = payload
	return v, err
}

// ActiveFindings returns the findings at or above minSeverity that CSM
// reported at or after since. The csm_finding alert rule reads it.
func (r *CSMRepo) ActiveFindings(ctx context.Context, since time.Time, minSeverity int) ([]models.CSMFindingView, error) {
	rows, err := r.db.QueryContext(ctx,
		csmFindingViewSelect+` WHERE f.last_seen_at >= $1 AND f.severity >= $2 ORDER BY f.last_seen_at DESC`,
		since, minSeverity)
	if err != nil {
		return nil, fmt.Errorf("list active csm findings: %w", err)
	}
	defer rows.Close() //nolint:errcheck
	var out []models.CSMFindingView
	for rows.Next() {
		v, err := scanCSMFindingView(rows)
		if err != nil {
			return nil, fmt.Errorf("scan csm finding: %w", err)
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// CSMFindingFilter narrows the admin findings list. Zero values do not
// filter. Limit and Offset are taken as given; the caller bounds them.
type CSMFindingFilter struct {
	NodeID      uuid.UUID
	AccountID   uuid.UUID
	MinSeverity int
	Check       string
	Attacker    string
	Since       time.Time
	Limit       int
	Offset      int
}

// ListFindings returns one page of findings, most recently reported first,
// and how many match in all.
func (r *CSMRepo) ListFindings(ctx context.Context, f CSMFindingFilter) ([]models.CSMFindingView, int, error) {
	var (
		where []string
		args  []any
	)
	add := func(cond string, v any) {
		args = append(args, v)
		where = append(where, fmt.Sprintf(cond, len(args)))
	}
	if f.NodeID != uuid.Nil {
		add("f.node_id = $%d", f.NodeID)
	}
	if f.AccountID != uuid.Nil {
		add("f.account_id = $%d", f.AccountID)
	}
	if f.MinSeverity > 0 {
		add("f.severity >= $%d", f.MinSeverity)
	}
	if f.Check != "" {
		add("f.check_name = $%d", f.Check)
	}
	if f.Attacker != "" {
		add("f.attacker = $%d", f.Attacker)
	}
	if !f.Since.IsZero() {
		add("f.last_seen_at >= $%d", f.Since)
	}
	clause := ""
	if len(where) > 0 {
		clause = " WHERE " + strings.Join(where, " AND ")
	}

	var total int
	countQ := `SELECT COUNT(*) FROM csm_findings f` + clause // #nosec G202 -- clause holds fixed conditions with positional placeholders
	if err := r.db.QueryRowContext(ctx, countQ, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count csm findings: %w", err)
	}
	args = append(args, f.Limit, f.Offset)
	q := csmFindingViewSelect + clause + // #nosec G202 -- clause holds fixed conditions with positional placeholders
		fmt.Sprintf(` ORDER BY f.last_seen_at DESC, f.id LIMIT $%d OFFSET $%d`, len(args)-1, len(args))
	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("list csm findings: %w", err)
	}
	defer rows.Close() //nolint:errcheck
	out := []models.CSMFindingView{}
	for rows.Next() {
		v, err := scanCSMFindingView(rows)
		if err != nil {
			return nil, 0, fmt.Errorf("scan csm finding: %w", err)
		}
		out = append(out, v)
	}
	return out, total, rows.Err()
}

// ListAttackers groups the findings reported since a cutoff by attacker:
// the fleet view of CSM's correlation contract. Attackers seen on more
// nodes come first, then the most recent.
func (r *CSMRepo) ListAttackers(ctx context.Context, since time.Time, limit, offset int) ([]models.CSMAttacker, int, error) {
	var total int
	if err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(DISTINCT attacker) FROM csm_findings
		  WHERE attacker IS NOT NULL AND last_seen_at >= $1`, since).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count csm attackers: %w", err)
	}
	rows, err := r.db.QueryContext(ctx,
		`SELECT attacker, COUNT(DISTINCT node_id), COUNT(*), SUM(occurrences), MAX(severity),
		        MIN(first_seen_at), MAX(last_seen_at),
		        array_agg(DISTINCT check_name ORDER BY check_name)
		   FROM csm_findings
		  WHERE attacker IS NOT NULL AND last_seen_at >= $1
		  GROUP BY attacker
		  ORDER BY COUNT(DISTINCT node_id) DESC, MAX(last_seen_at) DESC, attacker
		  LIMIT $2 OFFSET $3`, since, limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("list csm attackers: %w", err)
	}
	defer rows.Close() //nolint:errcheck
	out := []models.CSMAttacker{}
	for rows.Next() {
		var a models.CSMAttacker
		if err := rows.Scan(&a.Attacker, &a.NodeCount, &a.Findings, &a.Occurrences, &a.MaxSeverity,
			&a.FirstSeen, &a.LastSeen, pq.Array(&a.Checks)); err != nil {
			return nil, 0, fmt.Errorf("scan csm attacker: %w", err)
		}
		out = append(out, a)
	}
	return out, total, rows.Err()
}

// ListVerdicts returns one page of verdict callbacks, newest first, for one
// node or, with uuid.Nil, for the fleet, and how many match in all.
func (r *CSMRepo) ListVerdicts(ctx context.Context, nodeID uuid.UUID, limit, offset int) ([]models.CSMVerdictView, int, error) {
	var total int
	if err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM csm_verdicts WHERE $1::uuid IS NULL OR node_id = $1`,
		uuid.NullUUID{UUID: nodeID, Valid: nodeID != uuid.Nil}).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count csm verdicts: %w", err)
	}
	rows, err := r.db.QueryContext(ctx,
		`SELECT v.id, v.node_id, host(v.ip), v.reason, COALESCE(v.severity, ''), COALESCE(v.source, ''),
		        v.verdict, COALESCE(v.tenant_id, ''), COALESCE(v.note, ''), COALESCE(v.nonce, ''),
		        v.payload, v.created_at, COALESCE(n.hostname, '')
		   FROM csm_verdicts v
		   JOIN nodes n ON n.id = v.node_id
		  WHERE $1::uuid IS NULL OR v.node_id = $1
		  ORDER BY v.created_at DESC, v.id
		  LIMIT $2 OFFSET $3`,
		uuid.NullUUID{UUID: nodeID, Valid: nodeID != uuid.Nil}, limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("list csm verdicts: %w", err)
	}
	defer rows.Close() //nolint:errcheck
	out := []models.CSMVerdictView{}
	for rows.Next() {
		var (
			v       models.CSMVerdictView
			payload []byte
		)
		if err := rows.Scan(&v.ID, &v.NodeID, &v.IP, &v.Reason, &v.Severity, &v.Source,
			&v.Verdict, &v.TenantID, &v.Note, &v.Nonce, &payload, &v.CreatedAt, &v.NodeHostname); err != nil {
			return nil, 0, fmt.Errorf("scan csm verdict: %w", err)
		}
		v.Payload = payload
		out = append(out, v)
	}
	return out, total, rows.Err()
}

func (r *CSMRepo) InsertVerdict(ctx context.Context, v *models.CSMVerdict) error {
	if v == nil {
		return errors.New("repo: nil CSMVerdict")
	}
	if v.NodeID == uuid.Nil {
		return errors.New("repo: CSMVerdict.NodeID is required")
	}
	if v.IP == "" || v.Reason == "" || v.Verdict == "" {
		return errors.New("repo: CSMVerdict IP, Reason, and Verdict are required")
	}
	if v.Payload == nil {
		v.Payload = json.RawMessage("{}")
	}
	// Keep revocation from committing between the trust check and write.
	err := r.db.QueryRowContext(ctx,
		`WITH trusted_node AS (
			SELECT id FROM nodes WHERE id = $1 AND revoked_at IS NULL FOR SHARE
		 )
		 INSERT INTO csm_verdicts
			(node_id, ip, reason, severity, source, verdict, tenant_id, note, nonce, payload)
		 SELECT trusted_node.id, $2::inet, $3, NULLIF($4, ''), NULLIF($5, ''), $6, NULLIF($7, ''), NULLIF($8, ''), NULLIF($9, ''), $10
		 FROM trusted_node
		 RETURNING id, created_at`,
		v.NodeID, v.IP, v.Reason, v.Severity, v.Source, v.Verdict, v.TenantID, v.Note, v.Nonce, []byte(v.Payload),
	).Scan(&v.ID, &v.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrCSMSecretsNotFound
	}
	var pgErr *pq.Error
	if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.Constraint == "csm_verdicts_node_nonce_idx" {
		return ErrCSMVerdictReplay
	}
	if err != nil {
		return fmt.Errorf("insert csm verdict: %w", err)
	}
	return nil
}

// FleetNodeByAddress returns the name of the node whose address is addr,
// when that node has enrolled and is still trusted (not revoked). Addresses
// compare parsed, so spelling and IPv4-mapped forms do not matter. A stored
// address that does not parse matches nothing.
func (r *CSMRepo) FleetNodeByAddress(ctx context.Context, addr netip.Addr) (string, bool, error) {
	// ponytail: scans every node per call; fine for fleets of hundreds, store
	// ip_address as INET with an index if fleets reach many thousands.
	rows, err := r.db.QueryContext(ctx,
		`SELECT name, ip_address FROM nodes
		 WHERE bootstrapped_at IS NOT NULL AND revoked_at IS NULL AND COALESCE(ip_address, '') <> ''`)
	if err != nil {
		return "", false, fmt.Errorf("list fleet node addresses: %w", err)
	}
	defer rows.Close() //nolint:errcheck
	want := addr.Unmap().WithZone("")
	for rows.Next() {
		var name, raw string
		if err := rows.Scan(&name, &raw); err != nil {
			return "", false, fmt.Errorf("scan fleet node address: %w", err)
		}
		if got, err := netip.ParseAddr(strings.TrimSpace(raw)); err == nil && got.Unmap().WithZone("") == want {
			return name, true, nil
		}
	}
	return "", false, rows.Err()
}

// csmPruneBatch bounds each retention DELETE, so a first prune over a
// large backlog never holds one long transaction on the ingest tables.
const csmPruneBatch = 5000

// PruneBefore deletes findings CSM last reported before cutoff and verdicts
// received before it, in batches. It returns how many of each went.
func (r *CSMRepo) PruneBefore(ctx context.Context, cutoff time.Time) (int64, int64, error) {
	// Recheck the cutoff on the target row after acquiring its lock: an
	// ingest may refresh a selected finding while the DELETE is waiting.
	findings, err := r.deleteInBatches(ctx,
		`DELETE FROM csm_findings WHERE last_seen_at < $1 AND id IN (
		     SELECT id FROM csm_findings WHERE last_seen_at < $1 LIMIT $2)`, cutoff)
	if err != nil {
		return findings, 0, fmt.Errorf("prune csm findings: %w", err)
	}
	verdicts, err := r.deleteInBatches(ctx,
		`DELETE FROM csm_verdicts WHERE id IN (
		     SELECT id FROM csm_verdicts WHERE created_at < $1 LIMIT $2)`, cutoff)
	if err != nil {
		return findings, verdicts, fmt.Errorf("prune csm verdicts: %w", err)
	}
	return findings, verdicts, nil
}

func (r *CSMRepo) deleteInBatches(ctx context.Context, query string, cutoff time.Time) (int64, error) {
	var total int64
	for {
		res, err := r.db.ExecContext(ctx, query, cutoff, csmPruneBatch)
		if err != nil {
			return total, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return total, err
		}
		total += n
		if n < csmPruneBatch {
			return total, nil
		}
	}
}

func (r *CSMRepo) scanSecrets(row interface {
	Scan(...interface{}) error
}) (*models.CSMAgentSecrets, error) {
	var (
		s          models.CSMAgentSecrets
		webhookEnc []byte
		verdictEnc []byte
	)
	if err := row.Scan(&s.NodeID, &webhookEnc, &verdictEnc, &s.CreatedAt, &s.UpdatedAt); err != nil {
		return nil, err
	}
	var err error
	if s.WebhookHMAC, err = r.decryptSecret("webhook_hmac", webhookEnc); err != nil {
		return nil, err
	}
	if s.VerdictHMAC, err = r.decryptSecret("verdict_hmac", verdictEnc); err != nil {
		return nil, err
	}
	return &s, nil
}

func (r *CSMRepo) encryptSecret(field, value string) ([]byte, []byte, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil, nil, fmt.Errorf("repo: %s is required", field)
	}
	hash := sha256.Sum256([]byte(value))
	enc, err := r.keyring.Encrypt([]byte(value))
	if err != nil {
		return nil, nil, fmt.Errorf("encrypt csm %s: %w", field, err)
	}
	return hash[:], enc, nil
}

func (r *CSMRepo) decryptSecret(field string, enc []byte) (string, error) {
	plain, err := r.keyring.Decrypt(enc)
	if err != nil {
		return "", fmt.Errorf("decrypt csm %s: %w", field, err)
	}
	return string(plain), nil
}

func generateCSMSecrets(nodeID uuid.UUID) (*models.CSMAgentSecrets, error) {
	webhook, err := randomHexSecret()
	if err != nil {
		return nil, err
	}
	verdict, err := randomHexSecret()
	if err != nil {
		return nil, err
	}
	return &models.CSMAgentSecrets{
		NodeID:      nodeID,
		WebhookHMAC: webhook,
		VerdictHMAC: verdict,
	}, nil
}

func randomHexSecret() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate csm secret: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

func prefixColumns(prefix, columns string) string {
	parts := strings.Split(columns, ",")
	for i, p := range parts {
		parts[i] = prefix + "." + strings.TrimSpace(p)
	}
	return strings.Join(parts, ", ")
}
