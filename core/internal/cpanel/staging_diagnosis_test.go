package cpanel

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// TestStagingFetchFailureNamesTheEgressPolicy is here because the raw error is
// unreadable at the moment it matters.
//
// A cPanel migration that dies with "dial tcp 203.0.113.130:60845: connect:
// connection refused" looks like the source is down. It is not: the control
// connection on 21 succeeded, and what was refused is the passive data channel
// on a port the destination node's own egress policy does not permit. That
// took hours to work out once. It should take a sentence.
func TestStagingFetchFailureNamesTheEgressPolicy(t *testing.T) {
	// A real failure from 2026-09-08, with the host, address and archive
	// name replaced by documentation values.
	agentErr := status.Error(codes.Unknown,
		`fetch archive into staging: ftps retrieve "backup-9.8.2026_16-39-17_example.tar.gz" `+
			`from cpanel.example.com:21: dial tcp 203.0.113.130:60845: connect: connection refused`)

	explained := explainStagingFetch(agentErr)
	require.Error(t, explained)

	message := explained.Error()
	require.Contains(t, message, "passive", "the operator has to learn which connection failed")
	require.Contains(t, message, "60845", "naming the port is what makes the firewall rule writable")
	require.Contains(t, message, "203.0.113.130", "and the address it has to be allowed to")
	require.Contains(t, message, "connection refused",
		"the node's own words survive; the explanation is added, not substituted")

	// Classification must be unchanged: this is fatal until a human changes
	// configuration, and re-fetching gigabytes will not help.
	require.True(t, classifyAgentError(explained).Fatal,
		"an egress refusal is not retryable and not a restage")
	require.ErrorIs(t, explained, agentErr, "the original error stays in the chain")
}

// TestStagingFetchFailureDistinguishesTheControlPort keeps the hint honest. A
// refusal on 21 is the source being unreachable, which is a different problem
// with a different fix, and pointing the operator at their own egress policy
// would send them the wrong way.
func TestStagingFetchFailureDistinguishesTheControlPort(t *testing.T) {
	agentErr := status.Error(codes.Unknown,
		`fetch archive into staging: ftps retrieve "backup.tar.gz" from src.example.com:21: `+
			`dial tcp 203.0.113.10:21: connect: connection refused`)

	message := explainStagingFetch(agentErr).Error()
	require.NotContains(t, strings.ToLower(message), "passive",
		"a control-port refusal is not the passive data channel")
	require.Contains(t, message, "FTP service",
		"the operator is pointed at reaching the source, not at their own egress")
}

// TestStagingFetchFailureLeavesUnrelatedErrorsAlone stops the hint being
// attached to failures it does not explain.
func TestStagingFetchFailureLeavesUnrelatedErrorsAlone(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"authentication", status.Error(codes.Unknown, "fetch archive into staging: ftps login: 530 Login authentication failed")},
		{"no space", status.Error(codes.ResourceExhausted, "staging slot has no room")},
		{"plain", errors.New("something else entirely")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			explained := explainStagingFetch(tc.err)
			require.Equal(t, tc.err.Error(), explained.Error(),
				"an error the hint cannot explain must pass through untouched")
		})
	}
}

// TestStagingFetchFailureHandlesATimeout covers the other shape a blocked
// egress takes: a policy that drops rather than rejects gives a timeout, not a
// refusal, and means exactly the same thing.
func TestStagingFetchFailureHandlesATimeout(t *testing.T) {
	agentErr := status.Error(codes.Unknown,
		`fetch archive into staging: ftps retrieve "b.tar.gz" from src.example.com:21: `+
			`dial tcp 203.0.113.10:51000: connect: i/o timeout`)

	require.Contains(t, explainStagingFetch(agentErr).Error(), "passive")
}

// TestStagingFetchFailureIgnoresANilError keeps the helper safe on the success
// path, where it is called unconditionally.
func TestStagingFetchFailureIgnoresANilError(t *testing.T) {
	require.NoError(t, explainStagingFetch(nil))
}

// TestStagingPhaseSurfacesTheEgressExplanation proves the hint reaches the job
// row an operator reads, not just the helper's own unit test.
func TestStagingPhaseSurfacesTheEgressExplanation(t *testing.T) {
	agent := &fakeAgent{
		freeBytes: 1 << 30,
		stageErr: status.Error(codes.Unknown,
			`fetch archive into staging: ftps retrieve "b.tar.gz" from src.example.test:21: `+
				`dial tcp 203.0.113.10:60845: connect: connection refused`),
	}
	source := &fakeSource{probe: okProbe()}

	_, err := runStaging(context.Background(), stagingJob(), source, agent, "pw")
	require.Error(t, err)
	require.Contains(t, err.Error(), "passive data connection",
		"the phase's recorded reason is what the operator sees on the job")
	require.Contains(t, err.Error(), "60845")
}
