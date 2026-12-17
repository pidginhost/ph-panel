package account_test

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDomainSiteRules(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, userID, _ := setupAccountRouter(t)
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
	code, out := call("POST", "/domains", `{"name":"`+uuid.New().String()[:8]+`.example.com","type":"addon"}`)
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
	} {
		code, out = call("POST", redirects, body)
		assert.Equal(t, 422, code, "%s: %v", body, out)
	}

	settings := "/domains/" + domainID + "/site-settings"
	code, out = call("PUT", settings, `{"asset_cache":true,"canonical_name":"bogus"}`)
	assert.Equal(t, 422, code, out)
	code, out = call("PUT", settings, `{"asset_cache":true,"canonical_name":"www"}`)
	require.Equal(t, 200, code, out)
	code, out = call("POST", "/domains/"+domainID+"/subdomains", `{"prefix":"www","document_root":"public_html/www"}`)
	assert.Equal(t, 409, code, "the www name now belongs to the domain: %v", out)
	assert.Equal(t, "subdomain_already_exists", errorCode(out))

	code, out = call("POST", "/domains", `{"name":"`+uuid.New().String()[:8]+`.example.com","type":"addon"}`)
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
}
