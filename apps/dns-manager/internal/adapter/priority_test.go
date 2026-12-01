package adapter

import (
	"errors"
	"testing"
)

// DNS priority is a 16-bit field. Converting a larger value straight to
// uint16 wraps it, so a record asked for at priority 65546 would be created
// at priority 10 with no complaint.
func TestRecordPriorityRejectsOutOfRangeValues(t *testing.T) {
	for _, priority := range []int{-1, 65536, 70000} {
		if _, err := recordPriority(priority); err == nil {
			t.Fatalf("recordPriority(%d) must reject a value outside 0-65535", priority)
		} else if !errors.Is(err, ErrInvalidRecordPriority) {
			t.Fatalf("recordPriority(%d) error = %v, want ErrInvalidRecordPriority", priority, err)
		}
	}
}

func TestParseBINDRecordsRejectsOutOfRangePriority(t *testing.T) {
	_, err := ParseBINDRecords("mail 3600 IN MX 65536 mail.example.com.")

	if err == nil {
		t.Fatal("ParseBINDRecords must reject an out-of-range priority")
	}
	if !errors.Is(err, ErrInvalidRecordPriority) {
		t.Fatalf("ParseBINDRecords error = %v, want ErrInvalidRecordPriority", err)
	}
}

func TestRecordPriorityAcceptsTheFullRange(t *testing.T) {
	for _, tc := range []struct {
		in   int
		want uint16
	}{{in: 0, want: 0}, {in: 10, want: 10}, {in: 65535, want: 65535}} {
		got, err := recordPriority(tc.in)
		if err != nil {
			t.Fatalf("recordPriority(%d) returned %v", tc.in, err)
		}
		if got != tc.want {
			t.Fatalf("recordPriority(%d) = %d, want %d", tc.in, got, tc.want)
		}
	}
}
