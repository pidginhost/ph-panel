package cpanel

import (
	"context"
	"encoding/hex"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"
	panelcrypto "github.com/pidginhost/phpanel/core/internal/crypto"
)

type credentialClient struct {
	agentv1.DatabaseServiceClient
	export func(*agentv1.ExportDatabaseCredentialRequest) (*agentv1.ExportDatabaseCredentialResponse, error)
}

func (c credentialClient) ExportDatabaseCredential(_ context.Context, req *agentv1.ExportDatabaseCredentialRequest, _ ...grpc.CallOption) (*agentv1.ExportDatabaseCredentialResponse, error) {
	return c.export(req)
}

func TestLoadDatabaseCredentialsUsesTenantAndStoredLogin(t *testing.T) {
	for _, engine := range []string{"mysql", "postgresql"} {
		t.Run(engine, func(t *testing.T) {
			client := credentialClient{export: func(req *agentv1.ExportDatabaseCredentialRequest) (*agentv1.ExportDatabaseCredentialResponse, error) {
				require.Equal(t, "tenant-1", req.TenantId)
				require.Equal(t, "db", req.Database)
				require.Len(t, req.SealKey, 32)
				sealed, err := panelcrypto.Encrypt([]byte("stored-secret"), hex.EncodeToString(req.SealKey))
				require.NoError(t, err)
				reported := engine
				if engine == "mysql" {
					reported = "mariadb"
				}
				return &agentv1.ExportDatabaseCredentialResponse{Username: "actual_owner", Engine: reported, SealedCredential: sealed}, nil
			}}
			creds, err := LoadDatabaseCredentials(t.Context(), client, "tenant-1", []DatabaseEntry{{Name: "db", Engine: engine}})
			require.NoError(t, err)
			require.Equal(t, DatabaseCredential{Username: "actual_owner", Password: "stored-secret"}, creds["db"])
		})
	}
}

func TestLoadDatabaseCredentialsRejectsInvalidResponses(t *testing.T) {
	for _, failure := range []string{"rpc", "engine", "empty username", "empty password", "corrupt ciphertext", "nil response"} {
		t.Run(failure, func(t *testing.T) {
			refused := errors.New("credential unavailable")
			client := credentialClient{export: func(req *agentv1.ExportDatabaseCredentialRequest) (*agentv1.ExportDatabaseCredentialResponse, error) {
				if failure == "rpc" {
					return nil, refused
				}
				if failure == "nil response" {
					return nil, nil
				}
				password := "stored-secret"
				if failure == "empty password" {
					password = ""
				}
				sealed, err := panelcrypto.Encrypt([]byte(password), hex.EncodeToString(req.SealKey))
				require.NoError(t, err)
				resp := &agentv1.ExportDatabaseCredentialResponse{Username: "owner", Engine: "mysql", SealedCredential: sealed}
				switch failure {
				case "engine":
					resp.Engine = "postgresql"
				case "empty username":
					resp.Username = ""
				case "corrupt ciphertext":
					resp.SealedCredential[0] ^= 1
				}
				return resp, nil
			}}
			creds, err := LoadDatabaseCredentials(t.Context(), client, "tenant", []DatabaseEntry{{Name: "db", Engine: "mysql"}})
			require.Error(t, err)
			require.Nil(t, creds)
			require.NotContains(t, err.Error(), "stored-secret")
			if failure == "rpc" {
				require.ErrorIs(t, err, refused)
			}
		})
	}
}

func TestTransferRetryKeepsSafeLegacyDatabaseNames(t *testing.T) {
	for _, tc := range []struct{ engine, name string }{
		{"mysql", "postgres"},
		{"mysql", "pg_legacy"},
		{"postgresql", "mysql"},
		{"postgresql", "pg_legacy"},
		{"mysql", "shared_0123456789ab"},
	} {
		t.Run(tc.engine+"/"+tc.name, func(t *testing.T) {
			calls := 0
			client := credentialClient{export: func(req *agentv1.ExportDatabaseCredentialRequest) (*agentv1.ExportDatabaseCredentialResponse, error) {
				calls++
				require.Equal(t, "tenant-1", req.TenantId)
				require.Equal(t, tc.name, req.Database)
				sealed, err := panelcrypto.Encrypt([]byte("stored-secret"), hex.EncodeToString(req.SealKey))
				require.NoError(t, err)
				return &agentv1.ExportDatabaseCredentialResponse{Username: "legacy_owner", Engine: tc.engine, SealedCredential: sealed}, nil
			}}
			plan := &MigrationPlan{Databases: []DatabaseEntry{{Name: tc.name, Engine: tc.engine}}}
			creds, err := LoadDatabaseCredentials(t.Context(), client, "tenant-1", plan.Databases)
			require.NoError(t, err)
			require.Equal(t, 1, calls, "the owning agent must authorize credential recovery")
			req, err := buildApplyRequest("slot-1", "tenant-1", plan, creds)
			require.NoError(t, err)
			require.Len(t, req.Databases, 1)
			require.Equal(t, tc.name, req.Databases[0].Database)
			require.Equal(t, "legacy_owner", req.Databases[0].Username)
			require.Equal(t, "stored-secret", req.Databases[0].Password)
		})
	}
}

func TestTransferRetryRefusesSystemDatabaseNames(t *testing.T) {
	for _, tc := range []struct{ engine, name string }{
		{"mysql", "mysql"}, {"mysql", "ROOT"},
		{"postgresql", "postgres"}, {"postgresql", "template1"},
	} {
		t.Run(tc.engine+"/"+tc.name, func(t *testing.T) {
			client := credentialClient{export: func(*agentv1.ExportDatabaseCredentialRequest) (*agentv1.ExportDatabaseCredentialResponse, error) {
				t.Fatal("reserved names must be refused before credential export")
				return nil, nil
			}}
			plan := &MigrationPlan{Databases: []DatabaseEntry{{Name: tc.name, Engine: tc.engine}}}
			_, err := LoadDatabaseCredentials(t.Context(), client, "tenant-1", plan.Databases)
			require.Error(t, err)
			_, err = buildApplyRequest("slot-1", "tenant-1", plan, map[string]DatabaseCredential{
				tc.name: {Username: "owner", Password: "secret"},
			})
			require.Error(t, err)
		})
	}
}
