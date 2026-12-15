package models_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

// A deploy row may be printed, logged or encoded by code that handles it;
// none of those may carry its ticket hash in any spelling.
func TestStaticDeployNeverShowsItsTicketHash(t *testing.T) {
	sum := sha256.Sum256([]byte("phpanel static deploy ticket fixture"))
	d := models.StaticDeploy{
		ID:         uuid.MustParse("c0000000-0000-0000-0000-000000000001"),
		State:      models.StaticDeployPending,
		TicketHash: models.TicketHash(sum[:]),
		Notices:    []string{"skipped .git"},
	}
	spellings := []string{
		hex.EncodeToString(sum[:]),
		strings.ToUpper(hex.EncodeToString(sum[:])),
		base64.StdEncoding.EncodeToString(sum[:]),
		base64.RawURLEncoding.EncodeToString(sum[:]),
		string(sum[:]),
		decimal(sum[:]),
		fmt.Sprintf("%#v", sum[:])[len("[]byte{"):],
	}
	check := func(name, out string) {
		t.Helper()
		for _, s := range spellings {
			if strings.Contains(out, s) {
				// Do not print the output: it holds the hash.
				t.Errorf("%s shows the ticket hash", name)
				return
			}
		}
	}

	for name, value := range map[string]any{"value": d, "pointer": &d, "hash": d.TicketHash} {
		check("Sprint/"+name, fmt.Sprint(value))
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%x", "%X", "%q"} {
			check(verb+"/"+name, fmt.Sprintf(verb, value))
		}
		var text, structured bytes.Buffer
		slog.New(slog.NewTextHandler(&text, nil)).Info("deploy", "deploy", value)
		check("slog text/"+name, text.String())
		slog.New(slog.NewJSONHandler(&structured, nil)).Info("deploy", "deploy", value)
		check("slog JSON/"+name, structured.String())
		encoded, err := json.Marshal(value)
		require.NoError(t, err)
		check("JSON/"+name, string(encoded))
	}
	require.Contains(t, fmt.Sprintf("%+v", d), "skipped .git", "the rest of the row still prints")
}

// Answers about a deploy are built field by field; the row itself keeps
// its internal times, its slot on the node and its runner out of JSON.
func TestStaticDeployJSONLeavesOutItsInternals(t *testing.T) {
	now := time.Now()
	encoded, err := json.Marshal(models.StaticDeploy{
		TicketExpiresAt: now, StatusExpiresAt: now, StagingID: "slot", Attempts: 1,
		NextAttemptAt: &now, LastError: "dial 10.0.0.1", ClaimedBy: "host/1/x", ClaimedAt: &now,
	})
	require.NoError(t, err)
	for _, field := range []string{
		"ticket_expires_at", "status_expires_at", "staging_id", "attempts", "next_attempt_at", "last_error", "claimed_by",
		"claimed_at",
	} {
		require.NotContains(t, string(encoded), field)
	}
	require.Contains(t, string(encoded), `"state"`)
}

// decimal spells b the way fmt prints a byte slice with %v, without brackets.
func decimal(b []byte) string {
	parts := make([]string, len(b))
	for i, v := range b {
		parts[i] = strconv.Itoa(int(v))
	}
	return strings.Join(parts, " ")
}
