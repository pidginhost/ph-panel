package staticsite

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/cpanel"
)

// A ticket is "phsd_" and 256 random bits in base64url; only its SHA-256
// is kept.
func TestNewTicket(t *testing.T) {
	seen := map[string]bool{}
	for range 50 {
		ticket, hash, err := newTicket()
		require.NoError(t, err)
		require.True(t, strings.HasPrefix(ticket, TicketPrefix), ticket)
		raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(ticket, TicketPrefix))
		require.NoError(t, err)
		require.Len(t, raw, 32)
		sum := sha256.Sum256([]byte(ticket))
		require.Equal(t, sum[:], []byte(hash))
		require.False(t, seen[ticket])
		seen[ticket] = true
	}
}

// Every slice is read whole into memory before the deploy is locked, so
// the number of slices held at once is what bounds the panel's memory. A
// slice that finds no room is refused before its body is read.
func TestUploadRefusesASliceWhenNoMemoryIsLeft(t *testing.T) {
	for range cap(sliceMemory) {
		sliceMemory <- struct{}{}
	}
	t.Cleanup(func() {
		for range cap(sliceMemory) {
			<-sliceMemory
		}
	})
	d := &Deploys{}
	body := &countingReader{}
	_, err := d.Upload(t.Context(), uuid.New(), cpanel.ArchiveRange{Start: 0, End: 4, Total: 4}, body)
	require.ErrorIs(t, err, ErrUploadCapacity)
	assert.Zero(t, body.reads, "the body is not read without room for it")
}

type countingReader struct{ reads int }

func (c *countingReader) Read([]byte) (int, error) {
	c.reads++
	return 0, errors.New("must not be read")
}
