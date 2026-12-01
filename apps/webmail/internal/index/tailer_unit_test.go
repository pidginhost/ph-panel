package index

import (
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTailer_Validate_RejectsBadConfig(t *testing.T) {
	cases := []struct {
		name string
		mut  func(*Tailer)
	}{
		{"poll interval too small", func(t *Tailer) { t.pollInterval = time.Millisecond }},
		{"poll interval too large", func(t *Tailer) { t.pollInterval = 2 * time.Minute }},
		{"settle window negative", func(t *Tailer) { t.settleWindow = -time.Second }},
		{"settle window too large", func(t *Tailer) { t.settleWindow = time.Minute }},
		{"batch size zero", func(t *Tailer) { t.batchSize = 0 }},
		{"batch size too large", func(t *Tailer) { t.batchSize = 10_000 }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tail := defaultTailer()
			tc.mut(tail)
			assert.Error(t, tail.validate())
		})
	}
}

func TestTailer_Validate_AcceptsDefaults(t *testing.T) {
	tail := defaultTailer()
	assert.NoError(t, tail.validate())
}

func TestTailer_Decode_HandlesMalformedMetadata(t *testing.T) {
	tail := defaultTailer()
	row := nodeEventRow{
		ID:         uuid.New(),
		ReceivedAt: time.Now(),
		NodeID:     uuid.New(),
		EventID:    "evt-1",
		EventType:  "webmail.contact.changed",
		ResourceID: "alice@example.com",
		Metadata:   []byte("not-json"),
		OccurredAt: time.Now(),
	}
	_, ok := tail.decode(row)
	assert.False(t, ok, "malformed metadata must be dropped")
}

func TestTailer_Decode_AcceptsValidEvent(t *testing.T) {
	tail := defaultTailer()
	id := uuid.New()
	row := nodeEventRow{
		ID:         id,
		ReceivedAt: time.Unix(2_000_000, 0),
		NodeID:     uuid.New(),
		EventID:    "evt-1",
		EventType:  "webmail.contact.changed",
		ResourceID: "alice@example.com",
		Metadata:   []byte(`{"seq":"42","kind":"contact","tenant_id":"t1"}`),
		OccurredAt: time.Unix(2_000_001, 0),
	}
	ev, ok := tail.decode(row)
	require.True(t, ok)
	assert.Equal(t, "webmail.contact.changed", ev.Type)
	assert.Equal(t, "alice@example.com", ev.ResourceID)
	assert.Equal(t, "42", ev.Metadata["seq"])
	assert.Equal(t, "contact", ev.Metadata["kind"])
}

func TestTailer_Decode_EmptyMetadata(t *testing.T) {
	tail := defaultTailer()
	row := nodeEventRow{
		ID:        uuid.New(),
		EventID:   "evt-1",
		EventType: "webmail.recipient.changed",
		Metadata:  nil,
	}
	ev, ok := tail.decode(row)
	require.True(t, ok)
	assert.NotNil(t, ev.Metadata, "decode must return non-nil empty map")
	assert.Len(t, ev.Metadata, 0)
}

func TestTailer_DecodeBatch_AllMalformedStillAdvancesToLastRow(t *testing.T) {
	tail := defaultTailer()
	firstID := uuid.New()
	lastID := uuid.New()
	firstReceived := time.Unix(2_000_010, 0)
	lastReceived := time.Unix(2_000_011, 0)

	batch := tail.decodeBatch([]nodeEventRow{
		{ID: firstID, ReceivedAt: firstReceived, EventID: "evt-1", EventType: TypeContactChanged, Metadata: []byte("not-json")},
		{ID: lastID, ReceivedAt: lastReceived, EventID: "evt-2", EventType: TypeContactChanged, Metadata: []byte("not-json")},
	})

	require.Empty(t, batch.events)
	assert.Equal(t, 2, batch.droppedDecode)
	assert.Equal(t, lastID, batch.advanceRow.ID)
	assert.True(t, batch.advanceRow.ReceivedAt.Equal(lastReceived))
	assert.NotEqual(t, firstID, batch.advanceRow.ID)
}

func TestTailer_DecodeBatch_TrailingMalformedAdvancesPastBatchEnd(t *testing.T) {
	tail := defaultTailer()
	validID := uuid.New()
	malformedID := uuid.New()
	validReceived := time.Unix(2_000_020, 0)
	malformedReceived := time.Unix(2_000_021, 0)

	batch := tail.decodeBatch([]nodeEventRow{
		{
			ID:         validID,
			ReceivedAt: validReceived,
			EventID:    "evt-1",
			EventType:  TypeRecipientChanged,
			Metadata:   []byte(`{"seq":"42","tenant_id":"t1","email_lower":"alice@example.org","hit_count":"1","last_seen_at":"2026-05-26T12:00:00Z"}`),
			OccurredAt: time.Unix(2_000_020, 0),
		},
		{ID: malformedID, ReceivedAt: malformedReceived, EventID: "evt-2", EventType: TypeContactChanged, Metadata: []byte("not-json")},
	})

	require.Len(t, batch.events, 1)
	assert.Equal(t, "evt-1", batch.events[0].EventID)
	assert.Equal(t, 1, batch.droppedDecode)
	assert.Equal(t, malformedID, batch.advanceRow.ID)
	assert.True(t, batch.advanceRow.ReceivedAt.Equal(malformedReceived))
}

func TestDurationToInterval(t *testing.T) {
	cases := []struct {
		in   time.Duration
		want string
	}{
		{0, "0 milliseconds"},
		{time.Second, "1000 milliseconds"},
		{2500 * time.Millisecond, "2500 milliseconds"},
		{-1 * time.Second, "0 milliseconds"},
	}
	for _, c := range cases {
		assert.Equal(t, c.want, durationToInterval(c.in))
	}
}

func TestHostnameOrDefault(t *testing.T) {
	got := hostnameOrDefault()
	assert.NotEmpty(t, got)
}

func defaultTailer() *Tailer {
	return &Tailer{
		logger:       slog.Default(),
		holder:       "test-host",
		now:          time.Now,
		pollInterval: time.Second,
		settleWindow: 2 * time.Second,
		batchSize:    500,
	}
}
