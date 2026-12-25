package desktop

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSplitStatementsKeepsQuotedIdentifiers(t *testing.T) {
	for _, name := range []string{"a;b", "it's", "has``;quote", "ends\\"} {
		stmt := "INSERT INTO `" + name + "` VALUES ('text;')"
		require.Equal(t, []string{stmt, stmt}, splitStatements(stmt+";\n"+stmt+";", true))
	}
}
