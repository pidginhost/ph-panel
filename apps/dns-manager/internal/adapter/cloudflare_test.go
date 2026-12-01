package adapter

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	cfdns "github.com/cloudflare/cloudflare-go/v7/dns"
	"github.com/cloudflare/cloudflare-go/v7/option"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// cloudflareAPI serves handler under the real /client/v4 prefix and returns an
// adapter pointed at it.
func cloudflareAPI(t *testing.T, cfg CloudflareConfig, handler http.HandlerFunc) *CloudflareAdapter {
	t.Helper()
	mux := http.NewServeMux()
	mux.Handle("/client/v4/", http.StripPrefix("/client/v4", handler))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	a, err := newCloudflareAdapter(cfg, option.WithBaseURL(srv.URL+"/client/v4/"))
	require.NoError(t, err)
	return a
}

var cloudflareToken = CloudflareConfig{APIToken: "token"}

// writeCloudflare writes a success envelope. resultInfo is omitted when nil.
func writeCloudflare(t *testing.T, w http.ResponseWriter, result any, resultInfo map[string]any) {
	t.Helper()
	body := map[string]any{"success": true, "errors": []any{}, "messages": []any{}, "result": result}
	if resultInfo != nil {
		body["result_info"] = resultInfo
	}
	w.Header().Set("Content-Type", "application/json")
	assert.NoError(t, json.NewEncoder(w).Encode(body))
}

func writeCloudflareError(t *testing.T, w http.ResponseWriter, status int, code int, message string) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{
		"success":  false,
		"errors":   []any{map[string]any{"code": code, "message": message}},
		"messages": []any{},
		"result":   nil,
	}))
}

func pageInfo(page, totalPages int) map[string]any {
	return map[string]any{"page": page, "per_page": 100, "total_pages": totalPages}
}

func TestCloudflareAdapterAuthentication(t *testing.T) {
	// Credentials come from the connection only, never the process environment.
	t.Setenv("CLOUDFLARE_API_TOKEN", "env-token")
	t.Setenv("CLOUDFLARE_API_KEY", "env-key")
	t.Setenv("CLOUDFLARE_EMAIL", "env@example.com")

	tests := []struct {
		name string
		cfg  CloudflareConfig
		want http.Header
	}{
		{
			name: "api token",
			cfg:  CloudflareConfig{APIToken: "tok"},
			want: http.Header{"Authorization": {"Bearer tok"}},
		},
		{
			name: "api key and email",
			cfg:  CloudflareConfig{APIKey: "key", Email: "ops@example.com"},
			want: http.Header{"X-Auth-Key": {"key"}, "X-Auth-Email": {"ops@example.com"}},
		},
		{
			name: "token preferred over key",
			cfg:  CloudflareConfig{APIToken: "tok", APIKey: "key", Email: "ops@example.com"},
			want: http.Header{"Authorization": {"Bearer tok"}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := http.Header{}
			a := cloudflareAPI(t, tc.cfg, func(w http.ResponseWriter, r *http.Request) {
				for _, h := range []string{"Authorization", "X-Auth-Key", "X-Auth-Email"} {
					if v := r.Header.Values(h); len(v) > 0 {
						got[h] = v
					}
				}
				writeCloudflare(t, w, []any{}, pageInfo(1, 1))
			})
			require.NoError(t, a.Ping(t.Context()))
			assert.Equal(t, tc.want, got)
		})
	}

	for name, cfg := range map[string]CloudflareConfig{
		"no credentials":    {},
		"key without email": {APIKey: "key"},
		"email without key": {Email: "ops@example.com"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := NewCloudflareAdapter(cfg)
			require.EqualError(t, err, "cloudflare: either api_token or api_key+email required")
		})
	}
}

func TestCloudflareListZonesFollowsEveryPage(t *testing.T) {
	a := cloudflareAPI(t, cloudflareToken, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch r.URL.Path {
		case "/zones":
			assert.Equal(t, "50", q.Get("per_page"))
			switch q.Get("page") {
			case "1":
				writeCloudflare(t, w, []any{
					map[string]any{"id": "z1", "name": "one.example", "status": "active", "name_servers": []string{"a.ns.cloudflare.com", "b.ns.cloudflare.com"}},
					map[string]any{"id": "z2", "name": "two.example", "status": "pending", "name_servers": []string{"c.ns.cloudflare.com"}},
				}, pageInfo(1, 2))
			case "2":
				writeCloudflare(t, w, []any{
					map[string]any{"id": "z3", "name": "three.example", "status": "active", "name_servers": []string{}},
				}, pageInfo(2, 2))
			default:
				t.Errorf("unexpected zones page %q", q.Get("page"))
			}
		case "/zones/z1/dns_records":
			assert.Equal(t, "100", q.Get("per_page"))
			rec := map[string]any{"id": "r" + q.Get("page"), "type": "A", "name": "one.example", "content": "192.0.2.1", "ttl": 1}
			writeCloudflare(t, w, []any{rec}, pageInfo(1, 2))
		case "/zones/z2/dns_records":
			writeCloudflare(t, w, []any{map[string]any{"id": "r", "type": "A", "name": "two.example", "content": "192.0.2.2", "ttl": 1}}, pageInfo(1, 1))
		case "/zones/z3/dns_records":
			// A zone whose records cannot be read is still listed, without a count.
			writeCloudflareError(t, w, http.StatusForbidden, 10000, "Authentication error")
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
		}
	})

	zones, err := a.ListZones(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []Zone{
		{ID: "z1", Name: "one.example", Status: "active", Nameservers: []string{"a.ns.cloudflare.com", "b.ns.cloudflare.com"}, RecordCount: 2},
		{ID: "z2", Name: "two.example", Status: "pending", Nameservers: []string{"c.ns.cloudflare.com"}, RecordCount: 1},
		{ID: "z3", Name: "three.example", Status: "active", Nameservers: []string{}, RecordCount: 0},
	}, zones)
}

func TestCloudflareGetZone(t *testing.T) {
	a := cloudflareAPI(t, cloudflareToken, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/zones/z1":
			writeCloudflare(t, w, map[string]any{"id": "z1", "name": "one.example", "status": "active", "name_servers": []string{"a.ns.cloudflare.com"}}, nil)
		case "/zones/z1/dns_records":
			writeCloudflare(t, w, []any{
				map[string]any{"id": "r1", "type": "A", "name": "one.example", "content": "192.0.2.1", "ttl": 1},
				map[string]any{"id": "r2", "type": "AAAA", "name": "one.example", "content": "2001:db8::1", "ttl": 1},
			}, pageInfo(1, 1))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
		}
	})

	zone, err := a.GetZone(t.Context(), "z1")
	require.NoError(t, err)
	assert.Equal(t, &Zone{ID: "z1", Name: "one.example", Status: "active", Nameservers: []string{"a.ns.cloudflare.com"}, RecordCount: 2}, zone)
}

func TestCloudflareListRecordsMapsEveryFieldAcrossPages(t *testing.T) {
	var (
		mu    sync.Mutex
		pages []string
	)
	a := cloudflareAPI(t, cloudflareToken, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/zones/z1/dns_records", r.URL.Path)
		page := r.URL.Query().Get("page")
		mu.Lock()
		pages = append(pages, page)
		mu.Unlock()
		switch page {
		case "1":
			writeCloudflare(t, w, []any{
				map[string]any{"id": "a", "type": "A", "name": "www.example.com", "content": "192.0.2.1", "ttl": 1, "proxied": true, "comment": "web"},
				map[string]any{"id": "mx", "type": "MX", "name": "example.com", "content": "mail.example.com", "ttl": 300, "priority": 10, "proxied": false},
			}, pageInfo(1, 2))
		case "2":
			writeCloudflare(t, w, []any{
				map[string]any{
					"id": "srv", "type": "SRV", "name": "_sip._tcp.example.com", "content": "5 5060 sip.example.com", "ttl": 3600, "priority": 20,
					"data": map[string]any{"priority": 20, "weight": 5, "port": 5060, "target": "sip.example.com"},
				},
				map[string]any{
					"id": "caa", "type": "CAA", "name": "example.com", "content": `0 issue "letsencrypt.org"`, "ttl": 3600,
					"data": map[string]any{"flags": 0, "tag": "issue", "value": "letsencrypt.org"},
				},
			}, pageInfo(2, 2))
		default:
			t.Errorf("unexpected records page %q", page)
		}
	})

	records, err := a.ListRecords(t.Context(), "z1")
	require.NoError(t, err)
	assert.Equal(t, []Record{
		{ID: "a", Type: "A", Name: "www.example.com", Content: "192.0.2.1", TTL: 1, Proxied: true, Comment: "web"},
		{ID: "mx", Type: "MX", Name: "example.com", Content: "mail.example.com", TTL: 300, Priority: 10},
		{ID: "srv", Type: "SRV", Name: "_sip._tcp.example.com", Content: "5 5060 sip.example.com", TTL: 3600, Priority: 20},
		{ID: "caa", Type: "CAA", Name: "example.com", Content: `0 issue "letsencrypt.org"`, TTL: 3600},
	}, records)
	assert.Equal(t, []string{"1", "2"}, pages, "listing stops at total_pages")
}

func TestCloudflareListRecordsWithoutTotalPages(t *testing.T) {
	for _, total := range []int{4, 5} {
		t.Run(strconv.Itoa(total), func(t *testing.T) {
			var pages []int
			a := cloudflareAPI(t, cloudflareToken, func(w http.ResponseWriter, r *http.Request) {
				page, err := strconv.Atoi(r.URL.Query().Get("page"))
				assert.NoError(t, err)
				pages = append(pages, page)
				// The server's page size can differ from the requested size.
				var records []any
				for i := (page - 1) * 2; i < min(page*2, total); i++ {
					records = append(records, map[string]any{"id": strconv.Itoa(i), "type": "A", "name": "example.com", "content": "192.0.2.1", "ttl": 300})
				}
				writeCloudflare(t, w, records, map[string]any{
					"page": page, "per_page": 2, "total_count": total,
				})
			})

			records, err := a.ListRecords(t.Context(), "z1")
			require.NoError(t, err)
			require.Len(t, records, total)
			for i, record := range records {
				assert.Equal(t, strconv.Itoa(i), record.ID)
			}
			wantPages := []int{1, 2}
			if total == 5 {
				wantPages = append(wantPages, 3)
			}
			assert.Equal(t, wantPages, pages)
		})
	}
}

// Every page is fetched with the caller's context, so a cancelled request
// stops paging instead of running on in the background.
func TestCloudflareListRecordsStopsWhenContextEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	a := cloudflareAPI(t, cloudflareToken, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "1" {
			writeCloudflare(t, w, []any{map[string]any{"id": "a", "type": "A", "name": "example.com", "content": "192.0.2.1", "ttl": 1}}, pageInfo(1, 2))
			return
		}
		cancel()
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
			t.Error("page 2 request outlived the caller's context")
			writeCloudflare(t, w, []any{}, pageInfo(2, 2))
		}
	})

	_, err := a.ListRecords(ctx, "z1")
	require.ErrorIs(t, err, context.Canceled)
}

func TestCloudflareCreateRecordRequest(t *testing.T) {
	tests := []struct {
		name  string
		input RecordInput
		want  map[string]any
	}{
		{
			name:  "every field",
			input: RecordInput{Type: "MX", Name: "b\u00fccher.example.com", Content: "mail.example.com", TTL: 300, Priority: 10, Comment: "primary"},
			want: map[string]any{
				"type": "MX", "name": "xn--bcher-kva.example.com", "content": "mail.example.com",
				"ttl": 300.0, "priority": 10.0, "proxied": false, "comment": "primary",
			},
		},
		{
			name:  "empty ttl and comment are omitted",
			input: RecordInput{Type: "A", Name: "WWW.Example.com", Content: "192.0.2.1", Proxied: true},
			want: map[string]any{
				"type": "A", "name": "www.example.com", "content": "192.0.2.1",
				"priority": 0.0, "proxied": true,
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			a := cloudflareAPI(t, cloudflareToken, func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodPost, r.Method)
				assert.Equal(t, "/zones/z1/dns_records", r.URL.Path)
				var got map[string]any
				assert.NoError(t, json.NewDecoder(r.Body).Decode(&got))
				assert.Equal(t, tc.want, got)
				writeCloudflare(t, w, map[string]any{
					"id": "new", "type": "MX", "name": "xn--bcher-kva.example.com", "content": "mail.example.com",
					"ttl": 300, "priority": 10, "proxied": false, "comment": "primary",
				}, nil)
			})

			rec, err := a.CreateRecord(t.Context(), "z1", tc.input)
			require.NoError(t, err)
			assert.Equal(t, &Record{
				ID: "new", Type: "MX", Name: "xn--bcher-kva.example.com", Content: "mail.example.com",
				TTL: 300, Priority: 10, Comment: "primary",
			}, rec)
		})
	}
}

func TestCloudflareUpdateRecordRequest(t *testing.T) {
	a := cloudflareAPI(t, cloudflareToken, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPatch, r.Method)
		assert.Equal(t, "/zones/z1/dns_records/r1", r.URL.Path)
		var got map[string]any
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&got))
		// An empty comment is sent so the update clears it.
		assert.Equal(t, map[string]any{
			"type": "CNAME", "name": "www.example.com", "content": "example.com",
			"ttl": 1.0, "priority": 0.0, "proxied": true, "comment": "",
		}, got)
		writeCloudflare(t, w, map[string]any{
			"id": "r1", "type": "CNAME", "name": "www.example.com", "content": "example.com", "ttl": 1, "proxied": true,
		}, nil)
	})

	rec, err := a.UpdateRecord(t.Context(), "z1", "r1", RecordInput{Type: "CNAME", Name: "www.example.com", Content: "example.com", TTL: 1, Proxied: true})
	require.NoError(t, err)
	assert.Equal(t, &Record{ID: "r1", Type: "CNAME", Name: "www.example.com", Content: "example.com", TTL: 1, Proxied: true}, rec)
}

func TestCloudflareRecordWritesRejectOutOfRangePriority(t *testing.T) {
	a := cloudflareAPI(t, cloudflareToken, func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("no request may reach Cloudflare, got %s %s", r.Method, r.URL)
	})
	input := RecordInput{Type: "MX", Name: "example.com", Content: "mail.example.com", TTL: 300, Priority: 65546}

	_, err := a.CreateRecord(t.Context(), "z1", input)
	require.ErrorIs(t, err, ErrInvalidRecordPriority)
	_, err = a.UpdateRecord(t.Context(), "z1", "r1", input)
	require.ErrorIs(t, err, ErrInvalidRecordPriority)
}

func TestCloudflareDeleteAndExport(t *testing.T) {
	const zoneFile = "example.com.\t3600\tIN\tA\t192.0.2.1\n"
	a := cloudflareAPI(t, cloudflareToken, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "DELETE /zones/z1/dns_records/r1":
			writeCloudflare(t, w, map[string]any{"id": "r1"}, nil)
		case "GET /zones/z1/dns_records/export":
			w.Header().Set("Content-Type", "text/plain")
			_, _ = io.WriteString(w, zoneFile)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
		}
	})

	require.NoError(t, a.DeleteRecord(t.Context(), "z1", "r1"))
	got, err := a.ExportZone(t.Context(), "z1")
	require.NoError(t, err)
	assert.Equal(t, zoneFile, got)
}

// API failures read as Cloudflare's own messages, without the request URL or
// the raw body, and still unwrap to the SDK error.
func TestCloudflareErrorsKeepAPIMessages(t *testing.T) {
	a := cloudflareAPI(t, cloudflareToken, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /zones/z1/dns_records":
			writeCloudflareError(t, w, http.StatusBadRequest, 81058, "An identical record already exists.")
		case "GET /zones":
			writeCloudflareError(t, w, http.StatusForbidden, 10000, "Authentication error")
		case "DELETE /zones/z1/dns_records/gone":
			writeCloudflareError(t, w, http.StatusNotFound, 81044, "Record does not exist.")
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
		}
	})
	ctx := t.Context()

	_, err := a.CreateRecord(ctx, "z1", RecordInput{Type: "A", Name: "www", Content: "192.0.2.1", TTL: 300})
	require.EqualError(t, err, "cloudflare: create record: An identical record already exists. (81058)")
	var apiErr *cfdns.Error
	require.True(t, errors.As(err, &apiErr))
	assert.Equal(t, http.StatusBadRequest, apiErr.StatusCode)

	_, err = a.ListZones(ctx)
	require.EqualError(t, err, "cloudflare: list zones: Authentication error (10000)")
	require.EqualError(t, a.Ping(ctx), "Authentication error (10000)")

	err = a.DeleteRecord(ctx, "z1", "gone")
	require.EqualError(t, err, "cloudflare: delete record gone: Record does not exist. (81044)")
	require.True(t, errors.As(err, &apiErr))
	assert.Equal(t, http.StatusNotFound, apiErr.StatusCode)
}

func TestCloudflareErrorsWithoutMessagesHideResponseDetails(t *testing.T) {
	for name, body := range map[string]string{
		"missing errors": `{"diagnostic":"upstream diagnostic"}`,
		"empty errors":   `{"errors":[],"diagnostic":"upstream diagnostic"}`,
		"empty message":  `{"errors":[{"message":""}],"diagnostic":"upstream diagnostic"}`,
		"html":           `<html>upstream diagnostic</html>`,
	} {
		t.Run(name, func(t *testing.T) {
			a := cloudflareAPI(t, cloudflareToken, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusBadGateway)
				_, err := io.WriteString(w, body)
				assert.NoError(t, err)
			})
			a.records.Options = append(a.records.Options, option.WithMaxRetries(0))

			err := a.DeleteRecord(t.Context(), "z1", "r1")
			require.EqualError(t, err, "cloudflare: delete record r1: HTTP 502 Bad Gateway")
			var apiErr *cfdns.Error
			require.ErrorAs(t, err, &apiErr)
			assert.Equal(t, http.StatusBadGateway, apiErr.StatusCode)
		})
	}
}

// Requests are paced at Cloudflare's average per-user rate, as v0 did.
func TestCloudflareAdapterPacesRequests(t *testing.T) {
	a := cloudflareAPI(t, cloudflareToken, func(w http.ResponseWriter, _ *http.Request) {
		writeCloudflare(t, w, map[string]any{"id": "r1"}, nil)
	})

	start := time.Now()
	for range 3 {
		require.NoError(t, a.DeleteRecord(t.Context(), "z1", "r1"))
	}
	// Burst of one: the second and third requests each wait a full interval.
	assert.GreaterOrEqual(t, time.Since(start), 2*time.Second/cloudflareRequestsPerSecond-10*time.Millisecond)
}
