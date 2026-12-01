package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"
)

// manualTimers stands in for time.AfterFunc: the test fires each timer.
type manualTimers struct {
	delays []time.Duration
	fns    []func()
}

func (m *manualTimers) after(d time.Duration, f func()) {
	m.delays = append(m.delays, d)
	m.fns = append(m.fns, f)
}

func (m *manualTimers) fireNext(t *testing.T) {
	t.Helper()
	require.NotEmpty(t, m.fns, "no repair attempt is scheduled")
	f := m.fns[0]
	m.fns = m.fns[1:]
	f()
}

func newTestRepairer(push func(context.Context, uuid.UUID) error) (*AccountRepairer, *manualTimers) {
	timers := &manualTimers{}
	r := NewAccountRepairer(push, slog.New(slog.DiscardHandler))
	r.afterFunc = timers.after
	return r, timers
}

func TestAccountRepairerBacksOffUntilRepaired(t *testing.T) {
	accountID := uuid.New()
	var pushed []uuid.UUID
	fails := 2
	r, timers := newTestRepairer(func(_ context.Context, id uuid.UUID) error {
		pushed = append(pushed, id)
		if fails > 0 {
			fails--
			return errors.New("agent unavailable")
		}
		return nil
	})

	r.Schedule(accountID)
	r.Schedule(accountID)
	require.Len(t, timers.fns, 1, "a queued account keeps its one schedule")

	for range 3 {
		timers.fireNext(t)
	}
	require.Equal(t, []uuid.UUID{accountID, accountID, accountID}, pushed)
	require.Equal(t, accountRepairDelays[:3], timers.delays)
	require.Empty(t, timers.fns, "a repaired account schedules nothing more")

	r.Schedule(accountID)
	require.Len(t, timers.fns, 1, "a repaired account can be queued again")
}

func TestAccountRepairerGivesUp(t *testing.T) {
	accountID := uuid.New()
	attempts := 0
	r, timers := newTestRepairer(func(context.Context, uuid.UUID) error {
		attempts++
		return errors.New("agent unavailable")
	})

	r.Schedule(accountID)
	for range accountRepairDelays {
		timers.fireNext(t)
	}
	require.Equal(t, len(accountRepairDelays), attempts)
	require.Empty(t, timers.fns, "the last failed attempt schedules nothing more")

	r.Schedule(accountID)
	require.Len(t, timers.fns, 1, "the orphan scan can queue the account again")
}

func TestAccountRepairerIgnoresNothingToRepair(t *testing.T) {
	var nilRepairer *AccountRepairer
	require.NotPanics(t, func() { nilRepairer.Schedule(uuid.New()) })

	r, timers := newTestRepairer(func(context.Context, uuid.UUID) error { return nil })
	r.Schedule(uuid.Nil)
	require.Empty(t, timers.fns)
}

func TestAccountRepairerKeepsFailuresDuringAttempt(t *testing.T) {
	for _, lastResult := range []string{"success", "failure", "rejected"} {
		t.Run(lastResult, func(t *testing.T) {
			accountID := uuid.New()
			var r *AccountRepairer
			var owed [][]bool
			calls := 0
			r, timers := newTestRepairer(func(ctx context.Context, _ uuid.UUID) error {
				calls++
				owed = append(owed, []bool{repairOwesMailDNS(ctx, "old.example"), repairOwesMailDNS(ctx, "new.example")})
				if calls == len(accountRepairDelays) {
					// Another failed push arrives after this attempt read state.
					r.Schedule(accountID, "new.example")
					r.Schedule(accountID, "new.example")
					switch lastResult {
					case "success":
						return nil
					case "rejected":
						return errAgentPushRejected
					}
				}
				if calls <= len(accountRepairDelays) {
					return errors.New("unreachable")
				}
				return nil
			})
			r.Schedule(accountID, "old.example")
			for range accountRepairDelays {
				timers.fireNext(t)
			}
			require.Len(t, timers.fns, 1, "new failures need a fresh replay, even when the current attempt finishes")
			require.Equal(t, accountRepairDelays[0], timers.delays[len(timers.delays)-1])
			timers.fireNext(t)
			require.Equal(t, len(accountRepairDelays)+1, calls)
			require.Equal(t, []bool{lastResult != "success", true}, owed[len(owed)-1])
			require.Empty(t, timers.fns)
		})
	}
}

// Unfinished mail DNS stays owed across failures, and a domain owed while
// an attempt runs belongs to the next one.
func TestAccountRepairerOwesMailDNSUntilRepaired(t *testing.T) {
	accountID := uuid.New()
	var r *AccountRepairer
	var owed [][]bool
	calls := 0
	r, timers := newTestRepairer(func(ctx context.Context, _ uuid.UUID) error {
		calls++
		owed = append(owed, []bool{
			repairOwesMailDNS(ctx, "one.example"),
			repairOwesMailDNS(ctx, "two.example"),
			repairOwesMailDNS(ctx, "late.example"),
		})
		switch calls {
		case 1:
			return errors.New("agent unavailable")
		case 2:
			r.Schedule(accountID, "late.example")
		}
		return nil
	})
	r.Schedule(accountID, "One.Example")
	r.Schedule(accountID, "two.example")
	require.Len(t, timers.fns, 1)
	for range 3 {
		timers.fireNext(t)
	}
	require.Empty(t, timers.fns)
	require.Equal(t, [][]bool{{true, true, false}, {true, true, false}, {false, false, true}}, owed)

	r.Schedule(accountID)
	timers.fireNext(t)
	require.Equal(t, []bool{false, false, false}, owed[3], "a repaired domain is not owed again")
}

func TestAccountRepairerKeepsOnlyUnfinishedMailDNS(t *testing.T) {
	for _, dirty := range []bool{false, true} {
		t.Run(fmt.Sprint(dirty), func(t *testing.T) {
			accountID := uuid.New()
			var r *AccountRepairer
			var owed [][]bool
			r, timers := newTestRepairer(func(ctx context.Context, _ uuid.UUID) error {
				owed = append(owed, []bool{repairOwesMailDNS(ctx, "done.example"), repairOwesMailDNS(ctx, "pending.example")})
				if len(owed) == 1 {
					if dirty {
						r.Schedule(accountID, "Done.Example")
					}
					completeRepairMailDNS(ctx, "DONE.example")
					return errors.New("later resource failed")
				}
				return nil
			})
			r.Schedule(accountID, "done.example", "pending.example")
			timers.fireNext(t)
			timers.fireNext(t)
			require.Equal(t, [][]bool{{true, true}, {dirty, true}}, owed,
				"completion clears only the running attempt's debt, preserving a new failure for the same domain")
			require.Empty(t, timers.fns)
		})
	}
}

func TestAccountRepairerRemembersMailDNSAfterStopping(t *testing.T) {
	for _, rejected := range []bool{false, true} {
		t.Run(fmt.Sprint(rejected), func(t *testing.T) {
			accountID := uuid.New()
			var owed [][]bool
			fail := true
			r, timers := newTestRepairer(func(ctx context.Context, _ uuid.UUID) error {
				owed = append(owed, []bool{repairOwesMailDNS(ctx, "old.example"), repairOwesMailDNS(ctx, "new.example")})
				if fail {
					if rejected {
						return errAgentPushRejected
					}
					return errors.New("mail DNS unavailable")
				}
				return nil
			})
			r.Schedule(accountID, "old.example")
			attempts := len(accountRepairDelays)
			if rejected {
				attempts = 1
			}
			for range attempts {
				timers.fireNext(t)
			}
			require.Empty(t, timers.fns, "remembering debt must not extend the retry sequence")
			fail = false
			r.Schedule(accountID)
			r.Schedule(accountID, "new.example")
			require.Len(t, timers.fns, 1)
			require.Equal(t, accountRepairDelays[0], timers.delays[len(timers.delays)-1])
			timers.fireNext(t)
			require.Equal(t, []bool{true, true}, owed[len(owed)-1], "a later repair must retain unfinished DNS even for an existing mailbox")
			require.Empty(t, timers.fns)
			r.Schedule(accountID)
			timers.fireNext(t)
			require.Equal(t, []bool{false, false}, owed[len(owed)-1])
		})
	}
}

func TestAccountRepairerLiveMailDNSClearsOlderDebt(t *testing.T) {
	for _, phase := range []string{"queued", "running", "stopped"} {
		t.Run(phase, func(t *testing.T) {
			accountID := uuid.New()
			var r *AccountRepairer
			var owed []bool
			r, timers := newTestRepairer(func(ctx context.Context, _ uuid.UUID) error {
				owed = append(owed, repairOwesMailDNS(ctx, "mail.example"))
				if len(owed) == 1 && phase != "queued" {
					if phase == "running" {
						r.completeMailDNS(accountID, "MAIL.example")
					}
					return errors.New("another resource failed")
				}
				return nil
			})
			if phase == "stopped" {
				r.delays = []time.Duration{time.Minute}
			}
			r.Schedule(accountID, "mail.example")
			if phase == "queued" {
				r.completeMailDNS(accountID, "MAIL.example")
			}
			timers.fireNext(t)
			if phase == "stopped" {
				require.Empty(t, timers.fns)
				r.completeMailDNS(accountID, "MAIL.example")
				require.Empty(t, timers.fns, "live completion must not schedule a repair")
				r.Schedule(accountID)
			}
			if phase != "queued" {
				timers.fireNext(t)
			}
			require.False(t, owed[len(owed)-1], "successful live DNS must retire older debt in every phase")
			require.Empty(t, timers.fns)
		})
	}
}

func TestAccountRepairerStopsOnAgentRejection(t *testing.T) {
	accountID := uuid.New()
	hooks := NewAgentPushHooks(nil, nil, nil, slog.New(slog.DiscardHandler))
	hooks.pusher = pushFunc(func(context.Context, uuid.UUID, *agentv1.ChangeRequest, RetryPolicy) (*agentv1.ChangeResult, error) {
		return &agentv1.ChangeResult{Success: false}, nil
	})
	r, timers := newTestRepairer(func(ctx context.Context, id uuid.UUID) error {
		ctx, result := SynchronousAgentPushes(ctx)
		hooks.dispatch(ctx, uuid.New(), &agentv1.ChangeRequest{TenantId: id.String(), Type: agentv1.ChangeType_CREATE})
		return result()
	})
	r.Schedule(accountID)
	timers.fireNext(t)
	require.Empty(t, timers.fns, "an agent rejection must stop this repair sequence")
	r.Schedule(accountID)
	require.Len(t, timers.fns, 1, "later drift or a new failure can request a fresh repair")
}

type failingPusher struct{ calls int }

func (p *failingPusher) PushWithRetry(context.Context, uuid.UUID, *agentv1.ChangeRequest, RetryPolicy) (*agentv1.ChangeResult, error) {
	p.calls++
	return nil, errors.New("connection refused")
}

// A background push that fails in transport has no caller left to see the
// error, so the account is queued for repair. A waiting caller gets the
// error and owns recovery.
func TestFailedBackgroundPushSchedulesRepair(t *testing.T) {
	accountID, nodeID := uuid.New(), uuid.New()
	newHooks := func() (*AgentPushHooks, *failingPusher, *manualTimers) {
		pusher := &failingPusher{}
		repair, timers := newTestRepairer(func(context.Context, uuid.UUID) error { return nil })
		hooks := &AgentPushHooks{
			pusher: pusher, logger: slog.New(slog.DiscardHandler), pushTimeout: time.Second,
			spawn: func(fn func()) { fn() },
		}
		hooks.WithRepair(repair)
		return hooks, pusher, timers
	}
	req := &agentv1.ChangeRequest{TenantId: accountID.String(), Type: agentv1.ChangeType_UPDATE}

	hooks, pusher, timers := newHooks()
	hooks.dispatch(t.Context(), nodeID, req)
	require.Equal(t, 1, pusher.calls)
	require.Len(t, timers.fns, 1, "a lost background push must be repaired")

	hooks, pusher, timers = newHooks()
	ctx, result := SynchronousAgentPushes(t.Context())
	hooks.dispatch(ctx, nodeID, req)
	require.Equal(t, 1, pusher.calls)
	require.Error(t, result())
	require.Empty(t, timers.fns, "the waiting caller handles its own failure")

	hooks, _, timers = newHooks()
	hooks.dispatch(t.Context(), nodeID, &agentv1.ChangeRequest{TenantId: "not-an-account", Type: agentv1.ChangeType_UPDATE})
	require.Empty(t, timers.fns)
}
