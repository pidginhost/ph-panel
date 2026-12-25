package adapter

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// The driver reports a zero date as Go's zero time, whose year MySQL rejects.
func TestMySQLLiteralKeepsZeroDates(t *testing.T) {
	assert.Equal(t, "'0000-00-00'", mysqlLiteral(time.Time{}, "DATE"))
	assert.Equal(t, "'0000-00-00 00:00:00'", mysqlLiteral(time.Time{}, "DATETIME"))
}
