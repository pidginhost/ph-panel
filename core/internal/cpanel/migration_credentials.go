package cpanel

import (
	"context"
	"fmt"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

// prepareImportCredentials commits passwords before any resource can use them.
// The reveal endpoint withholds this blob until applying has been checkpointed.
func (s *MigrationService) prepareImportCredentials(ctx context.Context, job *models.CpanelMigration, plan *MigrationPlan) ([]Credential, error) {
	if len(job.CredentialsEnc) != 0 {
		return s.unsealCredentials(job.CredentialsEnc)
	}
	var credentials []Credential
	seen := map[string]bool{}
	add := func(kind, identity string) error {
		key := kind + ":" + identity
		if seen[key] {
			return nil
		}
		password, err := s.importer.genPassword()
		if err != nil {
			return fmt.Errorf("prepare %s password: %w", kind, err)
		}
		credentials = append(credentials, Credential{Kind: kind, Identity: identity, Password: password})
		seen[key] = true
		return nil
	}
	if err := add("account", plan.Username); err != nil {
		return nil, err
	}
	for _, database := range plan.Databases {
		if err := add("database", database.Name); err != nil {
			return nil, err
		}
	}
	for _, user := range plan.DatabaseUsers {
		if seen["database:"+user.Username] {
			continue
		}
		if err := add("database_user", user.Username); err != nil {
			return nil, err
		}
	}
	for _, mailbox := range plan.EmailAccounts {
		if err := add("email", mailbox.Address); err != nil {
			return nil, err
		}
	}
	sealed, err := s.sealCredentials(credentials)
	if err != nil {
		return nil, err
	}
	stored, err := s.store.PrepareCredentials(ctx, job.ID, sealed)
	if err != nil {
		return nil, retryPhase(err)
	}
	job.CredentialsEnc = stored
	return s.unsealCredentials(stored)
}

func (s *MigrationService) unsealCredentials(sealed []byte) ([]Credential, error) {
	if !s.keyring.Configured() {
		return nil, fmt.Errorf("cpanel migration: the panel has no encryption key configured")
	}
	plain, err := s.keyring.Decrypt(sealed)
	if err != nil {
		return nil, fmt.Errorf("cpanel migration: unseal the generated credentials: %w", err)
	}
	defer clear(plain)
	return decodeCredentials(plain)
}
