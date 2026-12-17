package staticsite

import (
	"crypto/sha256"
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/pidginhost/ph-panel/core/internal/repo"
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
// the slices held at once bound the panel's memory. A deploy holds one at
// a time and an account two, so neither a single ticket nor a single
// account can take every place.
func TestUploadSlots(t *testing.T) {
	slots := newUploadSlots(4, 2)
	accountA, accountB := uuid.New(), uuid.New()
	a1, a2, a3 := uuid.New(), uuid.New(), uuid.New()

	release1, err := slots.acquire(a1, accountA)
	require.NoError(t, err)
	_, err = slots.acquire(a1, accountA)
	require.ErrorIs(t, err, repo.ErrUploadBusy, "a deploy uploads one slice at a time")
	release2, err := slots.acquire(a2, accountA)
	require.NoError(t, err)
	_, err = slots.acquire(a3, accountA)
	require.ErrorIs(t, err, ErrUploadCapacity, "an account holds two places")

	b1, b2, b3 := uuid.New(), uuid.New(), uuid.New()
	releaseB1, err := slots.acquire(b1, accountB)
	require.NoError(t, err)
	releaseB2, err := slots.acquire(b2, accountB)
	require.NoError(t, err)
	_, err = slots.acquire(b3, uuid.New())
	require.ErrorIs(t, err, ErrUploadCapacity, "the process holds four here")

	release1()
	release1() // releasing twice gives back one place
	release3, err := slots.acquire(a3, accountA)
	require.NoError(t, err)
	_, err = slots.acquire(b3, uuid.New())
	require.ErrorIs(t, err, ErrUploadCapacity)

	for _, release := range []func(){release2, release3, releaseB1, releaseB2} {
		release()
	}
	assert.Equal(t, 0, slots.inUse())
}

// A slice that panics while it holds a place still gives it back.
func TestUploadSlotsComeBackAfterAPanic(t *testing.T) {
	slots := newUploadSlots(1, 1)
	deploy, account := uuid.New(), uuid.New()
	func() {
		defer func() { _ = recover() }()
		release, err := slots.acquire(deploy, account)
		require.NoError(t, err)
		defer release()
		panic("read failed")
	}()
	release, err := slots.acquire(deploy, account)
	require.NoError(t, err)
	release()
	assert.Equal(t, 0, slots.inUse())
}

// The time to read a slice grows with its size at the slowest pace the
// panel waits for, after a fixed allowance.
func TestSliceReadTime(t *testing.T) {
	assert.Equal(t, sliceReadAllowance, SliceReadTime(0))
	assert.Equal(t, sliceReadAllowance+time.Second, SliceReadTime(MinSlicePace))
	assert.Equal(t, sliceReadAllowance+512*time.Second, SliceReadTime(SliceBytes))
}

// An archive the node finds too large stays too large; a node without
// space may have some later.
func TestNodeErrorTellsFinalAnswersApart(t *testing.T) {
	for code, want := range map[codes.Code]error{
		codes.OutOfRange:        ErrArchiveTooLarge,
		codes.ResourceExhausted: ErrNodeRefused,
		codes.Internal:          ErrNodeRefused,
		codes.Unavailable:       ErrNodeUnavailable,
		codes.DeadlineExceeded:  ErrNodeUnavailable,
		codes.Unimplemented:     ErrNodeUnsupported,
	} {
		require.ErrorIs(t, nodeError(status.Error(code, "x")), want, code)
	}
}
