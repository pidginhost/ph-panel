package adapter

import (
	"errors"
	"fmt"
)

// maxRecordPriority is the largest value the 16-bit DNS priority field holds
// (RFC 1035 MX preference, RFC 2782 SRV priority).
const maxRecordPriority = 65535

// ErrInvalidRecordPriority marks caller input that must be returned as a
// client error by transport layers.
var ErrInvalidRecordPriority = errors.New("invalid DNS priority")

// recordPriority narrows a caller-supplied priority to the wire type. A
// straight conversion would wrap, so a record asked for at 65546 would be
// created at 10 without anyone being told.
func recordPriority(priority int) (uint16, error) {
	if priority < 0 || priority > maxRecordPriority {
		return 0, fmt.Errorf("%w: %d is outside 0-%d", ErrInvalidRecordPriority, priority, maxRecordPriority)
	}
	return uint16(priority), nil
}

// ValidateRecordInput applies provider-independent constraints at the API and
// desktop boundaries so every provider rejects the same invalid priority.
func ValidateRecordInput(input RecordInput) error {
	_, err := recordPriority(input.Priority)
	return err
}
