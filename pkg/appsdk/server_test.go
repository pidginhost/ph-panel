package appsdk

import (
	"net/http"
	"testing"
	"time"
)

// TestNewServerSetsSlowlorisGuard is the regression for the apps' bare
// http.ListenAndServe, which had no ReadHeaderTimeout: a client could hold a
// connection open indefinitely by trickling header bytes.
func TestNewServerSetsSlowlorisGuard(t *testing.T) {
	h := http.NewServeMux()
	srv := NewServer(":8081", h)
	if srv.ReadHeaderTimeout != 15*time.Second {
		t.Errorf("ReadHeaderTimeout = %v, want 15s", srv.ReadHeaderTimeout)
	}
	if srv.IdleTimeout != 120*time.Second {
		t.Errorf("IdleTimeout = %v, want 2m", srv.IdleTimeout)
	}
	if srv.Addr != ":8081" {
		t.Errorf("Addr = %q, want :8081", srv.Addr)
	}
	if srv.Handler != h {
		t.Error("Handler is not the handler passed to NewServer")
	}
}

// TestNewServerLeavesStreamingTimeoutsUnset guards that read/write timeouts stay
// unset so large file uploads and downloads are not cut off mid-transfer.
func TestNewServerLeavesStreamingTimeoutsUnset(t *testing.T) {
	srv := NewServer(":0", http.NewServeMux())
	if srv.ReadTimeout != 0 {
		t.Errorf("ReadTimeout = %v, want 0 so slow large uploads are not truncated", srv.ReadTimeout)
	}
	if srv.WriteTimeout != 0 {
		t.Errorf("WriteTimeout = %v, want 0 so large downloads are not truncated", srv.WriteTimeout)
	}
}
