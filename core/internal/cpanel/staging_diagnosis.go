package cpanel

import (
	"fmt"
	"regexp"
	"strconv"
)

// dialFailure pulls the address out of a Go dial error the agent relayed, for
// example `dial tcp 203.0.113.130:60845: connect: connection refused`.
//
// Matched on text because that is all there is: the failure happened inside
// the agent, crossed a gRPC boundary, and arrives as a status message with no
// structure left to inspect.
var dialFailure = regexp.MustCompile(`dial tcp ([0-9a-fA-F:.\[\]]+):(\d+): connect: ([^"]+?)(?:"|$)`)

// ftpControlPorts are the ports an FTP control connection uses. A refusal on
// one of these is the source being unreachable; a refusal anywhere else during
// a fetch is the data channel.
var ftpControlPorts = map[int]bool{21: true, 990: true}

// explainStagingFetch adds the reason behind a failed archive fetch.
//
// The raw error is honest but unreadable at the moment it matters. A migration
// that dies with "dial tcp 203.0.113.130:60845: connect: connection refused"
// reads as the source being down, when the control connection on 21 in fact
// succeeded and what was refused is the passive data channel -- almost always
// because the destination node's own egress policy permits the control port
// and no ephemeral range. Naming that turns an afternoon of packet-level
// guessing into one firewall rule.
//
// The original error is wrapped, not replaced: the node's own words survive,
// and classifyAgentError still sees the status code it needs.
func explainStagingFetch(err error) error {
	if err == nil {
		return nil
	}
	match := dialFailure.FindStringSubmatch(err.Error())
	if match == nil {
		return err
	}
	port, convErr := strconv.Atoi(match[2])
	if convErr != nil {
		return err
	}
	host := match[1]

	if ftpControlPorts[port] {
		return fmt.Errorf(
			"the destination node could not reach the source's FTP service at %s:%d. "+
				"Check that the source is running FTP and that its firewall admits this node: %w",
			host, port, err)
	}
	return fmt.Errorf(
		"the destination node reached the source's FTP control port but could not open the "+
			"passive data connection to %s:%d. The archive transfer needs outbound access from "+
			"this node to the source's passive port range, which a node firewall that allows only "+
			"the control port will refuse: %w",
		host, port, err)
}
