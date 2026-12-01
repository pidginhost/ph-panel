package auth

import (
	"testing"
	"time"

	"github.com/pquerna/otp/totp"
	"github.com/stretchr/testify/require"
)

const stepTestSecret = "JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP"

func codeAt(t *testing.T, at time.Time) string {
	t.Helper()
	code, err := totp.GenerateCode(stepTestSecret, at)
	if err != nil {
		t.Fatalf("generate code: %v", err)
	}
	return code
}

// MatchTOTPStep accepts the codes of the current time step and one step
// either side (clock drift), and reports which step matched so the caller
// can refuse a step it has already accepted (RFC 6238 section 5.2).
func TestMatchTOTPStepReportsTheMatchedStep(t *testing.T) {
	now := time.Unix(1_800_000_015, 0) // 15s into step 60_000_000
	const current = int64(60_000_000)
	for offset, want := range map[time.Duration]int64{
		-30 * time.Second: current - 1,
		0:                 current,
		30 * time.Second:  current + 1,
	} {
		step, ok := MatchTOTPStep(stepTestSecret, codeAt(t, now.Add(offset)), now)
		if !ok || step != want {
			t.Errorf("code for offset %v: step=%d ok=%v, want step %d", offset, step, ok, want)
		}
	}
}

func TestMatchTOTPStepRejectsCodesOutsideTheWindow(t *testing.T) {
	now := time.Unix(1_800_000_015, 0)
	for _, offset := range []time.Duration{-90 * time.Second, -60 * time.Second, 60 * time.Second, 90 * time.Second} {
		code := codeAt(t, now.Add(offset))
		if code == codeAt(t, now) || code == codeAt(t, now.Add(-30*time.Second)) || code == codeAt(t, now.Add(30*time.Second)) {
			continue // a collision with an in-window code is not a rejection case
		}
		if step, ok := MatchTOTPStep(stepTestSecret, code, now); ok {
			t.Errorf("code for offset %v accepted as step %d", offset, step)
		}
	}
	for _, code := range []string{"", "12345", "1234567", "abcdef", " "} {
		if _, ok := MatchTOTPStep(stepTestSecret, code, now); ok {
			t.Errorf("malformed code %q accepted", code)
		}
	}
	if _, ok := MatchTOTPStep("not base32!", codeAt(t, now), now); ok {
		t.Error("a code was accepted against an undecodable secret")
	}
}

func TestMatchTOTPStepDoesNotReassignCollidingCode(t *testing.T) {
	for _, tc := range []struct {
		name        string
		first, next int64
	}{
		{"adjacent_steps", 60_779_457, 60_779_458},
		{"overlapping_windows", 60_013_143, 60_013_145},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code := codeAt(t, time.Unix(tc.first*30, 0))
			require.Equal(t, code, codeAt(t, time.Unix(tc.next*30, 0)), "fixture must contain a real collision")
			step, ok := MatchTOTPStep(stepTestSecret, code, time.Unix((tc.first-1)*30, 0))
			require.True(t, ok)
			require.Equal(t, tc.first, step)

			// An observer keeps the accepted digits while the clock advances.
			// They must not acquire a newer step, including after the original
			// step has expired but its colliding neighbour is still valid.
			for current := tc.first; current <= tc.next+1; current++ {
				replayedStep, valid := MatchTOTPStep(stepTestSecret, code, time.Unix(current*30, 0))
				if valid {
					require.LessOrEqual(t, replayedStep, step, "replay at server step %d", current)
				}
			}

			freshTime := time.Unix((tc.next+1)*30, 0)
			freshCode := codeAt(t, freshTime)
			require.NotEqual(t, code, freshCode)
			freshStep, valid := MatchTOTPStep(stepTestSecret, freshCode, freshTime)
			require.True(t, valid)
			require.Greater(t, freshStep, step, "a distinct newer code must remain usable")
		})
	}
}
