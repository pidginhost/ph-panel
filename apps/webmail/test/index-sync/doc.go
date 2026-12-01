// Package indexsync verifies the Phase 6 spec budget on end-to-end
// composer-index sync lag:
//
//	P50 <= 500 ms, P99 <= 5 s
//
// for 100 mailboxes x 10 writes/min over 5 minutes (spec defaults).
//
// The harness spins up an httptest fake of the agent's
// ControlService.ReportEvents stream as a newline-delimited JSON
// endpoint. A panel-side tailer drains the stream, decodes each line
// into an index.Event, and feeds it to a real index.Consumer wired
// against an in-memory Store that mirrors the C0 unique-key
// constraints (one row per (account_id, addressbook_slug,
// resource_name) for contacts, one per (account_id, email_lower) for
// recipients). The consumer's apply path is the production path --
// the harness never bypasses it.
//
// End-to-end latency is the time between the fake agent's emit
// timestamp and the moment the consumer's transaction commits the
// projection row. Each apply records into a Prometheus-shaped
// histogram on the buckets the panel's production registry uses
// (5 ms, 10 ms, 25 ms, 50 ms, 100 ms, 250 ms, 500 ms, 1 s, 2.5 s,
// 5 s, 10 s, +Inf). The histogram's P50 + P99 are computed via
// linear interpolation inside the matching bucket and asserted
// against the spec budget. The same histogram is then dumped to
// evidence/sync-lag-<timestamp>.txt in the Prometheus exposition
// format so the operator can paste-verify against the panel's
// Grafana dashboard.
//
// Environment knobs (all optional, defaults pinned to spec):
//
//	WEBMAIL_PERF_MAILBOXES       (default 100)
//	WEBMAIL_PERF_WRITES_PER_MIN  (default 10)
//	WEBMAIL_PERF_DURATION        (default 5s -- compressed for CI;
//	                              set to 5m for the operator-side
//	                              real-time run on the test VMs)
//	WEBMAIL_PERF_LOGICAL_DURATION
//	                              (default 5m -- controls event count)
//	WEBMAIL_PERF_SEED            (default 1)
//
// The compression factor only changes the wall-clock window the
// harness emits over; the total event count is always
// mailboxes * writes_per_min * (logical_duration in minutes,
// rounded to at least one event per mailbox). The lag budget
// assertion is identical in both modes -- a 5-second compressed
// run that misses P99 = 5 s fails just as loudly as a 5-minute
// real-time run that misses it.
package indexsync
