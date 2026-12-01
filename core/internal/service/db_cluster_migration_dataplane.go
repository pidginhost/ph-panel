package service

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sort"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/lib/pq"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"

	"github.com/pidginhost/phpanel/core/internal/dbclusterhealth"
	"github.com/pidginhost/phpanel/core/internal/models"
)

// migrationAgentDialer returns a per-call agent client for a node. Satisfied by
// *ApplyChangePusher.
type migrationAgentDialer interface {
	FilesClient(ctx context.Context, nodeID uuid.UUID) (*FilesClient, error)
}

// patroniPoller reports member statuses from a Patroni REST endpoint. Satisfied
// by *dbclusterhealth.PatroniClient.
type patroniPoller interface {
	Poll(ctx context.Context, restURL string) ([]dbclusterhealth.MemberStatus, error)
}

// clusterMemberLister lists a cluster's members. Satisfied by *repo.DbClusterRepo.
type clusterMemberLister interface {
	ListMembers(ctx context.Context, clusterID uuid.UUID) ([]models.DbClusterMember, error)
}

const (
	migrationImportChunkBytes = 1 << 20 // 1 MiB per stream frame
	migrationDumpMaxBytes     = 64 << 20
	migrationSealKeyBytes     = 32
)

// DbClusterMigrationDataPlane implements the five injected interfaces of
// DbClusterMigrationService against live agents: it streams dumps from the
// source node, seals/relays credentials under a per-migration key the panel
// mints (and never decrypts in-path), resolves the cluster leader live via
// Patroni, and drives the credential-carrying create/import RPCs on the leader.
type DbClusterMigrationDataPlane struct {
	dialer   migrationAgentDialer
	clusters clusterMemberLister
	patroni  patroniPoller
	logger   *slog.Logger
	// newKey mints a per-migration AES-256 key. Overridable in tests.
	newKey       func() ([]byte, error)
	dumpMaxBytes int
}

func NewDbClusterMigrationDataPlane(
	dialer migrationAgentDialer,
	clusters clusterMemberLister,
	patroni patroniPoller,
	logger *slog.Logger,
) *DbClusterMigrationDataPlane {
	if logger == nil {
		logger = slog.Default()
	}
	return &DbClusterMigrationDataPlane{
		dialer:   dialer,
		clusters: clusters,
		patroni:  patroni,
		logger:   logger,
		newKey:   mintMigrationKey,
	}
}

func mintMigrationKey() ([]byte, error) {
	key := make([]byte, migrationSealKeyBytes)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	return key, nil
}

func (d *DbClusterMigrationDataPlane) dumpLimit() int {
	if d.dumpMaxBytes > 0 {
		return d.dumpMaxBytes
	}
	return migrationDumpMaxBytes
}

func (d *DbClusterMigrationDataPlane) checkDumpSize(stage, database string, size int) error {
	limit := d.dumpLimit()
	if limit > 0 && size > limit {
		return fmt.Errorf("%s %s: dump exceeded %d bytes", stage, database, limit)
	}
	return nil
}

func (d *DbClusterMigrationDataPlane) canAppendDumpChunk(stage, database string, current, next int) error {
	limit := d.dumpLimit()
	if limit > 0 && next > limit-current {
		return fmt.Errorf("%s %s: dump exceeded %d bytes", stage, database, limit)
	}
	return nil
}

func validateMigrationCredential(cred SealedCredential) error {
	if strings.TrimSpace(cred.Username) == "" {
		return fmt.Errorf("credential username is required")
	}
	if len(cred.Sealed) == 0 {
		return fmt.Errorf("sealed credential is required")
	}
	if len(cred.Key) != migrationSealKeyBytes {
		return fmt.Errorf("seal key must be %d bytes", migrationSealKeyBytes)
	}
	return nil
}

// ExportDatabase streams the dump from the account's source node and
// reassembles the frames.
func (d *DbClusterMigrationDataPlane) ExportDatabase(ctx context.Context, account *models.Account, db *models.Database) (DBExportArtifact, error) {
	if account.NodeID == nil {
		return DBExportArtifact{}, fmt.Errorf("export: account %s has no source node", account.ID)
	}
	client, err := d.dialer.FilesClient(ctx, *account.NodeID)
	if err != nil {
		return DBExportArtifact{}, fmt.Errorf("export: dial source agent: %w", err)
	}
	defer func() { _ = client.Close() }()

	stream, err := client.Databases().ExportDatabaseStream(ctx, &agentv1.ExportDatabaseStreamRequest{
		TenantId: account.ID.String(),
		Database: db.Name,
	})
	if err != nil {
		return DBExportArtifact{}, fmt.Errorf("export %s: %w", db.Name, err)
	}
	var data []byte
	for {
		chunk, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return DBExportArtifact{}, fmt.Errorf("export %s: receive: %w", db.Name, err)
		}
		frame := chunk.GetData()
		if err := d.canAppendDumpChunk("export", db.Name, len(data), len(frame)); err != nil {
			return DBExportArtifact{}, err
		}
		data = append(data, frame...)
	}
	return DBExportArtifact{Ref: db.Name + ".sql", Bytes: int64(len(data)), Data: data}, nil
}

// SealedCredential mints a per-migration key and has the source agent seal the
// tenant role's password under it. The key travels in the returned struct so
// the creator can relay it to the target; the panel never decrypts the blob.
func (d *DbClusterMigrationDataPlane) SealedCredential(ctx context.Context, account *models.Account, db *models.Database) (SealedCredential, error) {
	if account.NodeID == nil {
		return SealedCredential{}, fmt.Errorf("credential: account %s has no source node", account.ID)
	}
	key, err := d.newKey()
	if err != nil {
		return SealedCredential{}, fmt.Errorf("credential: mint key: %w", err)
	}
	if len(key) != migrationSealKeyBytes {
		return SealedCredential{}, fmt.Errorf("credential: mint key: seal key must be %d bytes", migrationSealKeyBytes)
	}
	client, err := d.dialer.FilesClient(ctx, *account.NodeID)
	if err != nil {
		return SealedCredential{}, fmt.Errorf("credential: dial source agent: %w", err)
	}
	defer func() { _ = client.Close() }()

	resp, err := client.Databases().ExportDatabaseCredential(ctx, &agentv1.ExportDatabaseCredentialRequest{
		TenantId: account.ID.String(),
		Database: db.Name,
		SealKey:  key,
	})
	if err != nil {
		return SealedCredential{}, fmt.Errorf("credential %s: %w", db.Name, err)
	}
	if resp == nil {
		return SealedCredential{}, fmt.Errorf("credential %s: empty response from source agent", db.Name)
	}
	if strings.ToLower(strings.TrimSpace(resp.Engine)) != models.DbClusterEnginePostgreSQL {
		return SealedCredential{}, fmt.Errorf("credential %s: source agent reported %q credential, want postgresql", db.Name, resp.Engine)
	}
	cred := SealedCredential{Username: resp.Username, Sealed: resp.SealedCredential, Key: key}
	if err := validateMigrationCredential(cred); err != nil {
		return SealedCredential{}, fmt.Errorf("credential %s: %w", db.Name, err)
	}
	return cred, nil
}

// CreateOnCluster resolves the current leader and recreates the role+database
// there with the relayed sealed credential.
func (d *DbClusterMigrationDataPlane) CreateOnCluster(ctx context.Context, cluster *models.DbCluster, db *models.Database, cred SealedCredential) error {
	if err := validateMigrationCredential(cred); err != nil {
		return fmt.Errorf("create %s on cluster: %w", db.Name, err)
	}
	leaderNodeID, err := d.leaderNodeID(ctx, cluster.ID)
	if err != nil {
		return err
	}
	client, err := d.dialer.FilesClient(ctx, leaderNodeID)
	if err != nil {
		return fmt.Errorf("create on cluster: dial leader agent: %w", err)
	}
	defer func() { _ = client.Close() }()

	resp, err := client.Databases().CreateMigratedDatabase(ctx, &agentv1.CreateMigratedDatabaseRequest{
		TenantId:         db.AccountID.String(),
		Database:         db.Name,
		Engine:           db.Engine,
		Username:         cred.Username,
		SealedCredential: cred.Sealed,
		SealKey:          cred.Key,
	})
	if err != nil {
		return fmt.Errorf("create %s on cluster: %w", db.Name, err)
	}
	if resp == nil {
		return fmt.Errorf("create %s on cluster: empty response from leader agent", db.Name)
	}
	if !resp.Created {
		return fmt.Errorf("create %s on cluster: leader node %s reported replica; retry to retarget", db.Name, leaderNodeID)
	}
	return nil
}

// ImportToCluster streams the dump to the leader's credential-carrying import.
func (d *DbClusterMigrationDataPlane) ImportToCluster(ctx context.Context, cluster *models.DbCluster, db *models.Database, artifact DBExportArtifact, cred SealedCredential) error {
	if err := validateMigrationCredential(cred); err != nil {
		return fmt.Errorf("import %s: %w", db.Name, err)
	}
	if err := d.checkDumpSize("import", db.Name, len(artifact.Data)); err != nil {
		return err
	}
	leaderNodeID, err := d.leaderNodeID(ctx, cluster.ID)
	if err != nil {
		return err
	}
	client, err := d.dialer.FilesClient(ctx, leaderNodeID)
	if err != nil {
		return fmt.Errorf("import: dial leader agent: %w", err)
	}
	defer func() { _ = client.Close() }()

	stream, err := client.Databases().ImportMigratedDatabase(ctx)
	if err != nil {
		return fmt.Errorf("import %s: open stream: %w", db.Name, err)
	}
	if err := stream.Send(&agentv1.ImportMigratedDatabaseRequest{
		Payload: &agentv1.ImportMigratedDatabaseRequest_Header{Header: &agentv1.ImportMigratedDatabaseHeader{
			TenantId:         db.AccountID.String(),
			Database:         db.Name,
			Engine:           db.Engine,
			Username:         cred.Username,
			SealedCredential: cred.Sealed,
			SealKey:          cred.Key,
		}},
	}); err != nil {
		return fmt.Errorf("import %s: send header: %w", db.Name, err)
	}
	for off := 0; off < len(artifact.Data); off += migrationImportChunkBytes {
		end := off + migrationImportChunkBytes
		if end > len(artifact.Data) {
			end = len(artifact.Data)
		}
		if err := stream.Send(&agentv1.ImportMigratedDatabaseRequest{
			Payload: &agentv1.ImportMigratedDatabaseRequest_Chunk{Chunk: artifact.Data[off:end]},
		}); err != nil {
			return fmt.Errorf("import %s: send chunk: %w", db.Name, err)
		}
	}
	resp, err := stream.CloseAndRecv()
	if err != nil {
		return fmt.Errorf("import %s: %w", db.Name, err)
	}
	if resp == nil || !resp.Success {
		return fmt.Errorf("import %s: agent reported unsuccessful import", db.Name)
	}
	if resp.BytesImported != int64(len(artifact.Data)) {
		return fmt.Errorf("import %s: imported %d bytes, want %d", db.Name, resp.BytesImported, len(artifact.Data))
	}
	return nil
}

// CheckParity compares table count and exact per-table row counts on the source
// node versus the cluster leader, failing the migration if they diverge.
func (d *DbClusterMigrationDataPlane) CheckParity(ctx context.Context, account *models.Account, cluster *models.DbCluster, db *models.Database, cred SealedCredential) error {
	if account.NodeID == nil {
		return fmt.Errorf("parity: account %s has no source node", account.ID)
	}
	if err := validateMigrationCredential(cred); err != nil {
		return fmt.Errorf("parity %s: %w", db.Name, err)
	}
	leaderNodeID, err := d.leaderNodeID(ctx, cluster.ID)
	if err != nil {
		return err
	}
	source, err := d.tableRowCounts(ctx, *account.NodeID, account.ID.String(), db.Name)
	if err != nil {
		return fmt.Errorf("parity: source counts: %w", err)
	}
	return d.checkTargetParity(ctx, leaderNodeID, db, cred, source)
}

func (d *DbClusterMigrationDataPlane) tableRowCounts(ctx context.Context, nodeID uuid.UUID, tenantID, database string) (map[string]int64, error) {
	client, err := d.dialer.FilesClient(ctx, nodeID)
	if err != nil {
		return nil, fmt.Errorf("dial agent %s: %w", nodeID, err)
	}
	defer func() { _ = client.Close() }()
	resp, err := client.Databases().ListTables(ctx, &agentv1.ListTablesRequest{TenantId: tenantID, Database: database})
	if err != nil {
		return nil, err
	}
	if resp == nil {
		return nil, fmt.Errorf("list tables returned empty response")
	}
	out := make(map[string]int64, len(resp.GetTables()))
	for _, t := range resp.GetTables() {
		if t == nil || strings.TrimSpace(t.GetName()) == "" {
			return nil, fmt.Errorf("list tables returned an empty table name")
		}
		name := t.GetName()
		if _, exists := out[name]; exists {
			return nil, fmt.Errorf("list tables returned duplicate table %q", name)
		}
		rows, err := d.tableExactRowCount(ctx, client.Databases(), tenantID, database, name)
		if err != nil {
			return nil, fmt.Errorf("table %q: %w", name, err)
		}
		out[name] = rows
	}
	return out, nil
}

func (d *DbClusterMigrationDataPlane) tableExactRowCount(ctx context.Context, databases agentv1.DatabaseServiceClient, tenantID, database, table string) (int64, error) {
	resp, err := databases.ExecuteSQL(ctx, &agentv1.ExecuteSQLRequest{
		TenantId: tenantID,
		Database: database,
		Sql:      "SELECT COUNT(*) FROM public." + pq.QuoteIdentifier(table),
	})
	if err != nil {
		return 0, err
	}
	rows := resp.GetRows()
	if len(rows) != 1 {
		return 0, fmt.Errorf("count query returned %d rows", len(rows))
	}
	values := rows[0].GetValues()
	if len(values) != 1 || values[0] == nil || values[0].GetIsNull() {
		return 0, fmt.Errorf("count query returned an invalid value")
	}
	count, err := strconv.ParseInt(strings.TrimSpace(values[0].GetValue()), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("parse row count %q: %w", values[0].GetValue(), err)
	}
	if count < 0 {
		return 0, fmt.Errorf("negative row count %d", count)
	}
	return count, nil
}

func (d *DbClusterMigrationDataPlane) checkTargetParity(ctx context.Context, leaderNodeID uuid.UUID, db *models.Database, cred SealedCredential, expected map[string]int64) error {
	client, err := d.dialer.FilesClient(ctx, leaderNodeID)
	if err != nil {
		return fmt.Errorf("parity: dial leader agent: %w", err)
	}
	defer func() { _ = client.Close() }()

	stream, err := client.Databases().ImportMigratedDatabase(ctx)
	if err != nil {
		return fmt.Errorf("parity %s: open target verifier: %w", db.Name, err)
	}
	script := buildPostgresParityScript(expected)
	if err := d.checkDumpSize("parity", db.Name, len(script)); err != nil {
		return err
	}
	if err := stream.Send(&agentv1.ImportMigratedDatabaseRequest{
		Payload: &agentv1.ImportMigratedDatabaseRequest_Header{Header: &agentv1.ImportMigratedDatabaseHeader{
			TenantId:         db.AccountID.String(),
			Database:         db.Name,
			Engine:           db.Engine,
			Username:         cred.Username,
			SealedCredential: cred.Sealed,
			SealKey:          cred.Key,
		}},
	}); err != nil {
		return fmt.Errorf("parity %s: send target verifier header: %w", db.Name, err)
	}
	for off := 0; off < len(script); off += migrationImportChunkBytes {
		end := off + migrationImportChunkBytes
		if end > len(script) {
			end = len(script)
		}
		if err := stream.Send(&agentv1.ImportMigratedDatabaseRequest{
			Payload: &agentv1.ImportMigratedDatabaseRequest_Chunk{Chunk: script[off:end]},
		}); err != nil {
			return fmt.Errorf("parity %s: send target verifier script: %w", db.Name, err)
		}
	}
	resp, err := stream.CloseAndRecv()
	if err != nil {
		return fmt.Errorf("parity %s: target verification failed: %w", db.Name, err)
	}
	if resp == nil || !resp.Success {
		return fmt.Errorf("parity %s: target verification was unsuccessful", db.Name)
	}
	if resp.BytesImported != int64(len(script)) {
		return fmt.Errorf("parity %s: verifier consumed %d bytes, want %d", db.Name, resp.BytesImported, len(script))
	}
	return nil
}

func buildPostgresParityScript(expected map[string]int64) []byte {
	names := make([]string, 0, len(expected))
	for name := range expected {
		names = append(names, name)
	}
	sort.Strings(names)

	var b strings.Builder
	b.WriteString("DO $phpanel_parity$\nDECLARE\n  got bigint;\n  table_total bigint;\nBEGIN\n")
	b.WriteString("  SELECT COUNT(*) INTO table_total FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = 'public' AND c.relkind = 'r';\n")
	fmt.Fprintf(&b, "  IF table_total <> %d THEN RAISE EXCEPTION 'phpanel parity table count mismatch'; END IF;\n", len(names))
	for _, name := range names {
		fmt.Fprintf(&b, "  EXECUTE 'SELECT COUNT(*) FROM public.' || quote_ident(%s) INTO got;\n", pq.QuoteLiteral(name))
		fmt.Fprintf(&b, "  IF got <> %d THEN RAISE EXCEPTION 'phpanel parity row count mismatch'; END IF;\n", expected[name])
	}
	b.WriteString("END;\n$phpanel_parity$;\n")
	return []byte(b.String())
}

// leaderNodeID resolves the cluster's current leader live via Patroni, matching
// the reported leader name back to a member's node id. It does not trust the
// cached db_cluster_members.role, since a failover could leave it stale.
func (d *DbClusterMigrationDataPlane) leaderNodeID(ctx context.Context, clusterID uuid.UUID) (uuid.UUID, error) {
	members, err := d.clusters.ListMembers(ctx, clusterID)
	if err != nil {
		return uuid.Nil, fmt.Errorf("leader: list members: %w", err)
	}
	if len(members) == 0 {
		return uuid.Nil, fmt.Errorf("leader: cluster %s has no members", clusterID)
	}
	var statuses []dbclusterhealth.MemberStatus
	for _, m := range members {
		s, err := d.patroni.Poll(ctx, m.RestURL)
		if err == nil && len(s) > 0 {
			statuses = s
			break
		}
		d.logger.Warn("leader resolution: member did not answer", "cluster_id", clusterID, "patroni_name", m.PatroniName, "error", err)
	}
	if len(statuses) == 0 {
		return uuid.Nil, fmt.Errorf("leader: no member of cluster %s answered Patroni", clusterID)
	}
	var leaderName string
	for _, s := range statuses {
		if s.Role == "leader" {
			leaderName = s.Name
			break
		}
	}
	if leaderName == "" {
		return uuid.Nil, fmt.Errorf("leader: cluster %s has no leader", clusterID)
	}
	for _, m := range members {
		if m.PatroniName == leaderName {
			return m.NodeID, nil
		}
	}
	return uuid.Nil, fmt.Errorf("leader: reported leader %q is not a known member of cluster %s", leaderName, clusterID)
}
