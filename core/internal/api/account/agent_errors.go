package account

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
)

// fileTransferTimeout bounds one file, log or mailbox archive sent between
// the browser and the node. Long enough for a large file on a slow line, and
// finite so a stuck transfer ends.
const fileTransferTimeout = time.Hour

// sendDownload writes the first frame and all that follow it, until recv
// returns io.EOF. An error can no longer be reported in the response here, so
// the connection is aborted and the browser shows a failed download instead
// of keeping a cut-off file.
func sendDownload(w http.ResponseWriter, r *http.Request, data []byte, err error, recv func() ([]byte, error)) {
	for ; err == nil; data, err = recv() {
		if _, writeErr := w.Write(data); writeErr != nil {
			err = writeErr
			break
		}
	}
	if !errors.Is(err, io.EOF) {
		slog.WarnContext(r.Context(), "download interrupted",
			"account_id", mw.AccountIDFromCtx(r.Context()), "path", r.URL.Path, "error", err)
		panic(http.ErrAbortHandler)
	}
}

// respondAgentCallFailed answers a failed agent call with the bare code and
// logs the cause. The gRPC text names node addresses and agent internals,
// which are not for the tenant.
func respondAgentCallFailed(w http.ResponseWriter, r *http.Request, err error) {
	slog.WarnContext(r.Context(), "agent call failed",
		"account_id", mw.AccountIDFromCtx(r.Context()), "path", r.URL.Path, "error", err)
	httputil.RespondError(w, http.StatusBadGateway, "agent_call_failed")
}

// respondAgentProxyFailed is respondAgentCallFailed for the routes behind
// db-manager and file-manager. Those apps show the error string as is, and
// it is the only way a failure the agent reports (an SQL syntax error, a
// file that exists) reaches their user, so only a node that cannot be
// reached or did not answer in time is cut to the bare code.
//
// shortcut: an agent-reported failure still rides in the code with its gRPC
// framing; move it to the detail field once both apps read one.
func respondAgentProxyFailed(w http.ResponseWriter, r *http.Request, err error) {
	switch status.Code(err) {
	case codes.Unavailable, codes.DeadlineExceeded, codes.Canceled:
		respondAgentCallFailed(w, r, err)
	default:
		httputil.RespondError(w, http.StatusBadGateway, "agent_call_failed: "+err.Error())
	}
}
