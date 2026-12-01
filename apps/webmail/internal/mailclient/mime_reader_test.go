package mailclient

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// nestedMultipart builds a message whose text part sits inside depth
// nested multipart/mixed containers.
func nestedMultipart(depth int) []byte {
	var b strings.Builder
	b.WriteString("From: a@example.test\r\n")
	for i := range depth {
		fmt.Fprintf(&b, "Content-Type: multipart/mixed; boundary=b%d\r\n\r\n--b%d\r\n", i, i)
	}
	b.WriteString("Content-Type: text/plain; charset=utf-8\r\n\r\ninnermost\r\n")
	for i := depth - 1; i >= 0; i-- {
		fmt.Fprintf(&b, "--b%d--\r\n", i)
	}
	return []byte(b.String())
}

// Every nesting level holds its own buffered multipart reader and adds
// a layer to every read below it, so a sender-controlled depth costs
// memory and quadratic CPU per view. Postfix refuses mail nested deeper
// than its default mime_nesting_limit; the reader applies the same cap
// to mail that reached the mailbox another way.
func TestMIMEReaderCapsNesting(t *testing.T) {
	parts, err := parseDisplayParts(nestedMultipart(maxMIMENesting))
	require.NoError(t, err)
	assert.Equal(t, "innermost", parts.Body)

	for _, depth := range []int{maxMIMENesting + 1, 5000} {
		_, err := parseDisplayParts(nestedMultipart(depth))
		require.Error(t, err, "depth %d", depth)
		assert.True(t, errors.Is(err, errMIMENestingTooDeep), "depth %d: %v", depth, err)
	}
}
