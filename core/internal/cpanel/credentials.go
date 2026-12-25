package cpanel

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"
	panelcrypto "github.com/pidginhost/ph-panel/core/internal/crypto"
)

// LoadDatabaseCredentials recovers the destination's current logins for a
// transfer-only retry. The panel does not persist database passwords, so ask
// the owning agent through its tenant-scoped credential export contract.
func LoadDatabaseCredentials(ctx context.Context, client agentv1.DatabaseServiceClient, tenantID string, databases []DatabaseEntry) (map[string]DatabaseCredential, error) {
	if tenantID == "" {
		return nil, errors.New("cpanel migration: database credentials need a destination tenant")
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("cpanel migration: generate credential seal key: %w", err)
	}
	creds := make(map[string]DatabaseCredential, len(databases))
	for _, db := range databases {
		if !validSQLIdentifier(db.Engine, db.Name) || (db.Engine != "mysql" && db.Engine != "postgresql") {
			return nil, errors.New("cpanel migration: invalid database identity")
		}
		callCtx, cancel := context.WithTimeout(ctx, nodeCallTimeout)
		resp, err := client.ExportDatabaseCredential(callCtx, &agentv1.ExportDatabaseCredentialRequest{TenantId: tenantID, Database: db.Name, SealKey: key})
		cancel()
		if err != nil {
			return nil, fmt.Errorf("cpanel migration: load credential for %s: %w", db.Name, err)
		}
		engine := resp.GetEngine()
		if engine == "mariadb" {
			engine = "mysql"
		}
		if engine != db.Engine || resp.GetUsername() == "" {
			return nil, fmt.Errorf("cpanel migration: credential identity for %s does not match the destination database", db.Name)
		}
		password, err := panelcrypto.Decrypt(resp.GetSealedCredential(), hex.EncodeToString(key))
		if err != nil {
			return nil, fmt.Errorf("cpanel migration: decrypt credential for %s: %w", db.Name, err)
		}
		if len(password) == 0 {
			return nil, fmt.Errorf("cpanel migration: database %s has no stored password", db.Name)
		}
		creds[db.Name] = DatabaseCredential{Username: resp.GetUsername(), Password: string(password)}
	}
	return creds, nil
}
