package main

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

func TestSwitchRuntimeAndRestore(t *testing.T) {
	switchErr := errors.New("target runtime rejected")
	verifyErr := errors.New("target runtime not visible")
	restoreErr := errors.New("original runtime rejected")
	restoreVerifyErr := errors.New("original runtime not visible")
	for _, tc := range []struct {
		name          string
		switchErr     error
		verifyErr     error
		restoreErr    error
		restoreVerify error
		cancel        bool
		wantCalls     []string
		wantErrors    []error
	}{
		{
			name:      "success",
			wantCalls: []string{"set php/8.4", "verify php/8.4", "set php/8.3", "verify php/8.3"},
		},
		{
			name:       "rejected switch still restores and verifies",
			switchErr:  switchErr,
			wantCalls:  []string{"set php/8.4", "set php/8.3", "verify php/8.3"},
			wantErrors: []error{switchErr},
		},
		{
			name:       "failed target verification still restores",
			verifyErr:  verifyErr,
			wantCalls:  []string{"set php/8.4", "verify php/8.4", "set php/8.3", "verify php/8.3"},
			wantErrors: []error{verifyErr},
		},
		{
			name:       "restore rejection fails the smoke",
			restoreErr: restoreErr,
			wantCalls:  []string{"set php/8.4", "verify php/8.4", "set php/8.3"},
			wantErrors: []error{restoreErr},
		},
		{
			name:          "restore verification fails the smoke",
			restoreVerify: restoreVerifyErr,
			wantCalls:     []string{"set php/8.4", "verify php/8.4", "set php/8.3", "verify php/8.3"},
			wantErrors:    []error{restoreVerifyErr},
		},
		{
			name:       "both push errors reach the operator",
			switchErr:  switchErr,
			restoreErr: restoreErr,
			wantCalls:  []string{"set php/8.4", "set php/8.3"},
			wantErrors: []error{switchErr, restoreErr},
		},
		{
			name:          "failed switch and unverified restore both reach the operator",
			switchErr:     switchErr,
			restoreVerify: restoreVerifyErr,
			wantCalls:     []string{"set php/8.4", "set php/8.3", "verify php/8.3"},
			wantErrors:    []error{switchErr, restoreVerifyErr},
		},
		{
			name:       "canceled switch has a fresh restore deadline",
			switchErr:  context.Canceled,
			cancel:     true,
			wantCalls:  []string{"set php/8.4", "set php/8.3", "verify php/8.3"},
			wantErrors: []error{context.Canceled},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			account := &models.Account{ID: uuid.New(), RuntimeName: "php", RuntimeVersion: "8.3"}
			var calls []string
			var cleanupCtx context.Context
			setRuntime := func(stepCtx context.Context, name, version string) error {
				calls = append(calls, "set "+name+"/"+version)
				account.RuntimeName, account.RuntimeVersion = name, version
				if version == "8.4" {
					require.Same(t, ctx, stepCtx)
					if tc.cancel {
						cancel()
					}
					return tc.switchErr
				}
				cleanupCtx = stepCtx
				require.NoError(t, stepCtx.Err(), "restore must outlive a canceled switch")
				deadline, ok := stepCtx.Deadline()
				require.True(t, ok, "restore must remain bounded")
				require.Positive(t, time.Until(deadline))
				require.LessOrEqual(t, time.Until(deadline), 45*time.Second)
				return tc.restoreErr
			}
			verifyRuntime := func(stepCtx context.Context, name, version string) error {
				calls = append(calls, "verify "+name+"/"+version)
				if version == "8.4" {
					return tc.verifyErr
				}
				require.Same(t, cleanupCtx, stepCtx, "restore and verification share one cleanup budget")
				return tc.restoreVerify
			}

			err := switchRuntimeAndRestore(ctx, account, "php", "8.4", setRuntime, verifyRuntime)
			require.Equal(t, tc.wantCalls, calls)
			if len(tc.wantErrors) == 0 {
				require.NoError(t, err)
			} else {
				for _, want := range tc.wantErrors {
					require.ErrorIs(t, err, want)
				}
			}
			require.ErrorIs(t, cleanupCtx.Err(), context.Canceled, "release the cleanup timer")
		})
	}
}

func TestSetAccountRuntimeAndEmit(t *testing.T) {
	saveErr := errors.New("account update failed")
	for _, tc := range []struct {
		name      string
		saveErr   error
		pushFails bool
	}{
		{name: "success"},
		{name: "save fails", saveErr: saveErr},
		{name: "push hook fails", pushFails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := &models.Account{ID: uuid.New(), RuntimeName: "php", RuntimeVersion: "8.3"}
			user := &models.User{ID: uuid.New()}
			saved, emitted := 0, 0
			update := func(ctx context.Context, got *models.Account) error {
				saved++
				require.Same(t, account, got)
				require.Equal(t, "php", got.RuntimeName)
				require.Equal(t, "8.4", got.RuntimeVersion)
				return tc.saveErr
			}
			events := service.NewEventDispatcher()
			events.On(service.EventAccountUpdated, func(ctx context.Context, e service.Event) {
				emitted++
				require.Equal(t, 1, saved, "persist before pushing")
				require.Same(t, account, e.Account)
				require.Equal(t, account.ID, e.AccountID)
				require.Same(t, user, e.User)
			})
			if tc.pushFails {
				// A closed DB makes the real push hook fail its account lookup.
				// Inline spawn alone would swallow this error without the
				// synchronous push context used by the command.
				db, err := sql.Open("postgres", "")
				require.NoError(t, err)
				require.NoError(t, db.Close())
				hooks := service.NewAgentPushHooks(nil, db, nil, nil)
				hooks.WithSpawn(func(func()) { t.Fatal("push must finish before the command returns") })
				service.RegisterAgentPushHooks(events, hooks)
			}

			err := setAccountRuntimeAndEmit(t.Context(), update, events, account, user, "php", "8.4")
			require.Equal(t, 1, saved)
			switch {
			case tc.saveErr != nil:
				require.ErrorIs(t, err, saveErr)
				require.Zero(t, emitted, "do not push an uncommitted change")
			case tc.pushFails:
				require.ErrorIs(t, err, service.ErrAgentPush)
				require.Equal(t, 1, emitted)
			default:
				require.NoError(t, err)
				require.Equal(t, 1, emitted)
			}
		})
	}
}
