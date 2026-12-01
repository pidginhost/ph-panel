package index

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
)

func TestNormaliseQuery_TrimsAndLowercases(t *testing.T) {
	require.Equal(t, "alice", normaliseQuery("  ALICE "))
	require.Equal(t, "", normaliseQuery("   "))
	require.Equal(t, "foo@bar", normaliseQuery("FOO@BAR"))

	long := strings.Repeat("a", maxSearchRunes+50)
	got := normaliseQuery(long)
	require.Equal(t, maxSearchRunes, utf8.RuneCountInString(got))
}

func TestEffectiveLimit_ClampsAndDefaults(t *testing.T) {
	require.Equal(t, 10, effectiveLimit(10, 200))
	require.Equal(t, 200, effectiveLimit(0, 200))
	require.Equal(t, 200, effectiveLimit(-1, 200))
	require.Equal(t, 200, effectiveLimit(500, 200))
	// Defensive: a zero cap must still produce a positive limit so
	// the SQL LIMIT $N is well-formed.
	require.Equal(t, 1, effectiveLimit(0, 0))
}

func TestLikeEscape_EscapesMetacharacters(t *testing.T) {
	require.Equal(t, `alice`, likeEscape(`alice`))
	require.Equal(t, `100\%`, likeEscape(`100%`))
	require.Equal(t, `a\_b`, likeEscape(`a_b`))
	require.Equal(t, `c:\\path`, likeEscape(`c:\path`))
	require.Equal(t, `\%\_\\`, likeEscape(`%_\`))
}

func TestIndexedLikePatternUsesPrefixUntilTrigramLength(t *testing.T) {
	require.Equal(t, `al%`, indexedLikePattern(`al`))
	require.Equal(t, `%ali%`, indexedLikePattern(`ali`))
	require.Equal(t, `a\_%`, indexedLikePattern(`a_`))
	require.Equal(t, `%a\_b%`, indexedLikePattern(`a_b`))
}

func TestDecodeEmailsLower(t *testing.T) {
	arr, err := decodeEmailsLower(nil)
	require.NoError(t, err)
	require.Equal(t, []string{}, arr)

	arr, err = decodeEmailsLower([]byte(`[]`))
	require.NoError(t, err)
	require.Equal(t, []string{}, arr)

	arr, err = decodeEmailsLower([]byte(`["a@b.example","c@d.example"]`))
	require.NoError(t, err)
	require.Equal(t, []string{"a@b.example", "c@d.example"}, arr)

	_, err = decodeEmailsLower([]byte(`{"not":"array"}`))
	require.Error(t, err)
}
