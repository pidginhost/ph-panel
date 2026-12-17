package service

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"

	"github.com/pidginhost/ph-panel/core/internal/crypto"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// CustomSSLCoversWWW checks the uploaded leaf while the caller holds the
// domain lock. A preferred name makes the same certificate serve both hosts.
func CustomSSLCoversWWW(ctx context.Context, domains *repo.DomainRepo, domain *models.Domain, keyring *crypto.Keyring) (bool, error) {
	if !keyring.Configured() {
		return false, errors.New("certificate encryption is not configured")
	}
	sealed, _, err := domains.LoadCustomSSL(ctx, domain.ID)
	if err != nil {
		return false, fmt.Errorf("load domain certificate: %w", err)
	}
	data, err := keyring.Decrypt(sealed)
	if err != nil {
		return false, fmt.Errorf("decrypt domain certificate: %w", err)
	}
	block, _ := pem.Decode(data)
	if block == nil || block.Type != "CERTIFICATE" {
		return false, errors.New("invalid domain certificate")
	}
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return false, fmt.Errorf("parse domain certificate: %w", err)
	}
	return leaf.VerifyHostname(domain.Name) == nil && leaf.VerifyHostname("www."+domain.Name) == nil, nil
}
