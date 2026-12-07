package account

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

type unexpectedDeliverabilityResolver struct {
	called bool
}

func (r *unexpectedDeliverabilityResolver) LookupMX(context.Context, string) ([]*net.MX, error) {
	r.called = true
	return nil, nil
}

func (r *unexpectedDeliverabilityResolver) LookupTXT(context.Context, string) ([]string, error) {
	r.called = true
	return nil, nil
}

func TestGetDomainDeliverabilityRejectsOutOfScopeAPIToken(t *testing.T) {
	state := &dnsSerialFailureState{
		accountID: uuid.New(),
		domainID:  uuid.New(),
	}
	db := openDNSSerialFailureDB(t, state)
	t.Cleanup(func() { _ = db.Close() })

	resolver := &unexpectedDeliverabilityResolver{}
	handler := &Handler{
		domains:     repo.NewDomainRepo(db),
		dnsZones:    repo.NewDnsZoneRepo(db),
		dnsRecords:  repo.NewDnsRecordRepo(db),
		dnsResolver: resolver,
	}
	req := httptest.NewRequest(http.MethodGet, "/domains/"+state.domainID.String()+"/deliverability", nil)
	req = withDNSRequestContext(req, state.accountID, state.domainID)
	ctx := context.WithValue(req.Context(), mw.CtxAuthMethod, mw.AuthMethodAPIToken)
	ctx = context.WithValue(ctx, mw.CtxAPITokenScopes, []string{"dns:domain:" + uuid.NewString()})
	req = req.WithContext(ctx)
	rec := httptest.NewRecorder()

	handler.GetDomainDeliverability(rec, req)

	require.Equal(t, http.StatusForbidden, rec.Code)
	assert.JSONEq(t, `{"error":"insufficient_scope"}`, rec.Body.String())
	assert.False(t, resolver.called, "out-of-scope requests must not trigger DNS lookups")
}

func TestGetDomainDeliverabilityReturnsEmptyReportWithoutManagedZone(t *testing.T) {
	state := &dnsSerialFailureState{
		accountID: uuid.New(),
		domainID:  uuid.New(),
	}
	db := openDNSSerialFailureDB(t, state)
	t.Cleanup(func() { _ = db.Close() })

	resolver := &unexpectedDeliverabilityResolver{}
	handler := &Handler{
		domains:     repo.NewDomainRepo(db),
		dnsZones:    repo.NewDnsZoneRepo(db),
		dnsRecords:  repo.NewDnsRecordRepo(db),
		dnsResolver: resolver,
	}
	req := httptest.NewRequest(http.MethodGet, "/domains/"+state.domainID.String()+"/deliverability", nil)
	req = withDNSRequestContext(req, state.accountID, state.domainID)
	rec := httptest.NewRecorder()

	handler.GetDomainDeliverability(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	assert.JSONEq(t, `{
		"data": {
			"domain": "example.test",
			"zone_managed": false,
			"checks": []
		}
	}`, rec.Body.String())
	assert.False(t, resolver.called, "a domain without expected records must not trigger DNS lookups")
}
