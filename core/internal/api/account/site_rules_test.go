package account_test

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

func TestDomainSiteRules(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	key := make([]byte, 32)
	_, err := rand.Read(key)
	require.NoError(t, err)
	t.Setenv("ENCRYPTION_KEY", hex.EncodeToString(key))
	router, db, userID, accountID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck
	token := accountToken(t, userID)
	call := func(method, path, body string) (int, map[string]any) {
		t.Helper()
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	errorCode := func(out map[string]any) string {
		if e, ok := out["error"].(map[string]any); ok {
			code, _ := e["code"].(string)
			return code
		}
		code, _ := out["error"].(string)
		return code
	}
	code, out := call("POST", "/domains", `{"name":"`+uuid.New().String()[:8]+`.example.org","type":"addon"}`)
	require.Equal(t, 201, code, out)
	domainID := out["data"].(map[string]any)["id"].(string)
	rules := "/domains/" + domainID + "/site-rules"

	code, out = call("POST", rules, `{"kind":"header","path":"/*","name":"X-Frame-Options","value":"SAMEORIGIN"}`)
	require.Equal(t, 201, code, out)
	headerID := out["data"].(map[string]any)["id"].(string)
	code, out = call("POST", rules, `{"kind":"header","path":"/*","name":"x-frame-options","value":"DENY"}`)
	assert.Equal(t, 409, code, out)
	code, out = call("POST", rules, `{"kind":"header","path":"/*","name":"Set-Cookie","value":"a=b"}`)
	assert.Equal(t, 422, code, out)
	assert.Equal(t, "site_rule_header_not_allowed", errorCode(out))
	code, out = call("POST", rules, `{"kind":"header","path":"/a*","name":"X-A","value":"b"}`)
	assert.Equal(t, 422, code, out)

	code, out = call("POST", rules, `{"kind":"deny","path":"/*"}`)
	assert.Equal(t, 422, code, out)
	assert.Equal(t, "site_rule_deny_whole_site", errorCode(out))
	code, out = call("POST", rules, `{"kind":"deny","path":"/private/*"}`)
	assert.Equal(t, 201, code, out)

	code, out = call("POST", rules, `{"kind":"front_controller","path":"/blog/","value":"/blog/index.php"}`)
	require.Equal(t, 201, code, out)
	assert.Equal(t, "/blog", out["data"].(map[string]any)["path"])
	code, out = call("POST", rules, `{"kind":"front_controller","path":"/shop","value":"/shop/index.html"}`)
	assert.Equal(t, 422, code, out)
	code, out = call("POST", "/domains/"+domainID+"/protected-directories", `{"path":"/blog","realm":"Members","users":[{"username":"alice","password":"testpass"}]}`)
	assert.Equal(t, 409, code, out)
	assert.Equal(t, "protected_directory_overlaps_front_controller", errorCode(out))
	code, out = call("POST", "/domains/"+domainID+"/directory-index-rules", `{"path":"/blog","mode":"enabled"}`)
	assert.Equal(t, 409, code, out)
	code, out = call("POST", "/domains/"+domainID+"/protected-directories", `{"path":"/members","realm":"Members","users":[{"username":"alice","password":"testpass"}]}`)
	require.Equal(t, 201, code, out)
	code, out = call("POST", rules, `{"kind":"front_controller","path":"/members/forum","value":"/members/forum/index.php"}`)
	assert.Equal(t, 409, code, out)
	assert.Equal(t, "site_rule_overlaps_protected_directory", errorCode(out))

	redirects := "/domains/" + domainID + "/redirects"
	code, out = call("POST", redirects, `{"source_path":"/docs/*","target_url":"/manual/:splat","status_code":308}`)
	assert.Equal(t, 201, code, out)
	code, out = call("POST", redirects, `{"source_path":"/old","target_url":"/new"}`)
	assert.Equal(t, 201, code, out)
	for _, body := range []string{
		`{"source_path":"/a","target_url":"/b/:splat"}`,
		`{"source_path":"/loop/*","target_url":"/loop/x"}`,
		`{"source_path":"/w/*","target_url":"/x/:splat","preserve_path":true}`,
		`{"source_path":"/a","target_url":"//evil.example/"}`,
		`{"source_path":"/broken*","target_url":"https://example.net"}`,
		`{"source_path":"/__phpanel_errors","target_url":"https://example.net"}`,
		`{"source_path":"/external","target_url":"https://example.net/a#fragment"}`,
	} {
		code, out = call("POST", redirects, body)
		assert.Equal(t, 422, code, "%s: %v", body, out)
	}

	code, out = call("POST", "/domains/"+domainID+"/directory-index-rules", `{"path":"/catalog/","mode":"disabled"}`)
	require.Equal(t, 201, code, out)
	code, out = call("POST", rules, `{"kind":"front_controller","path":"/catalog","value":"/catalog/index.php"}`)
	assert.Equal(t, 409, code, out)
	code, out = call("POST", redirects, `{"source_path":"/blog/","target_url":"https://example.net","preserve_path":true}`)
	assert.Equal(t, 409, code, out)
	code, out = call("POST", redirects, `{"source_path":"/news/","target_url":"https://example.net","preserve_path":true}`)
	require.Equal(t, 201, code, out)
	code, out = call("POST", rules, `{"kind":"front_controller","path":"/news","value":"/news/index.php"}`)
	assert.Equal(t, 409, code, out)

	settings := "/domains/" + domainID + "/site-settings"
	code, out = call("PUT", settings, `{"asset_cache":true,"canonical_name":"bogus"}`)
	assert.Equal(t, 422, code, out)
	code, out = call("PUT", settings, `{"asset_cache":true,"canonical_name":"www"}`)
	require.Equal(t, 200, code, out)
	domain, err := repo.NewDomainRepo(db).FindByID(t.Context(), uuid.MustParse(domainID))
	require.NoError(t, err)
	require.NotNil(t, domain)
	assert.ErrorIs(t, repo.NewDomainRepo(db).CheckNameAvailable(t.Context(), accountID, "www."+domain.Name), service.ErrDomainNameTaken)
	err = repo.NewSubdomainRepo(db).Create(t.Context(), &models.Subdomain{AccountID: accountID, DomainID: domain.ID, Prefix: "www", DocumentRoot: "public_html/www", Status: "active"})
	assert.ErrorIs(t, err, service.ErrDomainNameTaken)
	code, out = call("POST", "/domains", `{"name":"www.`+domain.Name+`","type":"addon"}`)
	assert.Equal(t, 409, code, out)
	code, out = call("POST", "/domains/"+domainID+"/subdomains", `{"prefix":"www","document_root":"public_html/www"}`)
	assert.Equal(t, 409, code, "the www name now belongs to the domain: %v", out)
	assert.Equal(t, "subdomain_already_exists", errorCode(out))

	code, out = call("POST", "/domains", `{"name":"`+uuid.New().String()[:8]+`.example.org","type":"addon"}`)
	require.Equal(t, 201, code, out)
	other := out["data"].(map[string]any)["id"].(string)
	code, out = call("POST", "/domains/"+other+"/subdomains", `{"prefix":"www","document_root":"public_html/www"}`)
	require.Equal(t, 201, code, out)
	code, out = call("PUT", "/domains/"+other+"/site-settings", `{"canonical_name":"apex"}`)
	assert.Equal(t, 409, code, out)
	assert.Equal(t, "site_rule_www_name_taken", errorCode(out))

	code, out = call("GET", rules, "")
	require.Equal(t, 200, code, out)
	data := out["data"].(map[string]any)
	assert.Equal(t, true, data["asset_cache"])
	assert.Equal(t, "www", data["canonical_name"])
	assert.Len(t, data["rules"], 3)

	// Settings are managed as a pair through PUT, never as individual rules.
	rows, err := repo.NewDomainSiteRuleRepo(db).ListByDomain(t.Context(), domain.ID)
	require.NoError(t, err)
	require.Len(t, rows, 5)
	for _, row := range rows {
		if row.Kind == models.SiteRuleCanonicalName || row.Kind == models.SiteRuleAssetCache {
			code, out = call("DELETE", "/site-rules/"+row.ID.String(), "")
			require.Equal(t, 404, code, out)
			assert.Equal(t, "site_rule_not_found", errorCode(out))
		}
	}

	_, otherDB, otherUser, _ := setupAccountRouter(t)
	defer otherDB.Close() //nolint:errcheck
	savedToken := token
	token = accountToken(t, otherUser)
	for _, req := range [][2]string{{"GET", rules}, {"POST", rules}, {"PUT", settings}, {"DELETE", "/site-rules/" + headerID}} {
		code, out = call(req[0], req[1], "{}")
		assert.Equal(t, 404, code, out)
	}
	token = savedToken
	ssl := "/domains/" + domainID + "/ssl/custom"
	single := siteCertificateBody(t, domain.Name)
	code, out = call("PUT", ssl, single)
	require.Equal(t, 422, code)
	assert.Equal(t, "cert_does_not_cover_www", errorCode(out))
	code, out = call("PUT", settings, `{"canonical_name":"apex"}`)
	require.Equal(t, 200, code, out)
	code, out = call("DELETE", "/site-rules/"+headerID, "")
	assert.Equal(t, 200, code, out)
	code, out = call("PUT", settings, `{"asset_cache":false,"canonical_name":""}`)
	require.Equal(t, 200, code, out)
	code, out = call("GET", rules, "")
	require.Equal(t, 200, code, out)
	data = out["data"].(map[string]any)
	assert.Equal(t, false, data["asset_cache"])
	assert.Equal(t, "", data["canonical_name"])
	assert.Len(t, data["rules"], 2)

	code, _ = call("PUT", ssl, single)
	require.Equal(t, 200, code)
	code, out = call("PUT", settings, `{"canonical_name":"www","asset_cache":true}`)
	require.Equal(t, 422, code, out)
	assert.Equal(t, "cert_does_not_cover_www", errorCode(out))
	code, out = call("GET", rules, "")
	require.Equal(t, 200, code)
	assert.Equal(t, false, out["data"].(map[string]any)["asset_cache"])
	code, _ = call("PUT", ssl, siteCertificateBody(t, domain.Name, "www."+domain.Name))
	require.Equal(t, 200, code)
	code, out = call("PUT", settings, `{"canonical_name":"www"}`)
	require.Equal(t, 200, code, out)
	code, out = call("PUT", settings, `{}`)
	require.Equal(t, 200, code, out)
	code, out = call("POST", "/domains", `{"name":"www.`+domain.Name+`","type":"addon"}`)
	require.Equal(t, 201, code, out)
	code, out = call("PUT", settings, `{"canonical_name":"apex"}`)
	require.Equal(t, 409, code, out)
	assert.Equal(t, "site_rule_www_name_taken", errorCode(out))
}

func siteCertificateBody(t *testing.T, names ...string) string {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	leaf := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: names, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, leaf, leaf, pub, priv)
	require.NoError(t, err)
	key, err := x509.MarshalPKCS8PrivateKey(priv)
	require.NoError(t, err)
	body, err := json.Marshal(map[string]string{
		"cert": string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		"key":  string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key})),
	})
	require.NoError(t, err)
	return string(body)
}
