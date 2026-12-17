package models_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

func TestNodeHosts(t *testing.T) {
	for _, tc := range []struct {
		nodeType, kind string
		want           bool
	}{
		{models.NodeTypeHosting, models.KindHosting, true},
		{models.NodeTypeHosting, models.KindStatic, false},
		{models.NodeTypeStatic, models.KindHosting, false},
		{models.NodeTypeStatic, models.KindStatic, true},
		{models.NodeTypeDNSOnly, models.KindHosting, false},
		{models.NodeTypeDNSOnly, models.KindStatic, false},
		{models.NodeTypeDNSOnly, "dns_only", false},
		{"", "", false},
	} {
		n := models.Node{NodeType: tc.nodeType}
		assert.Equal(t, tc.want, n.Hosts(tc.kind), "%q hosts %q", tc.nodeType, tc.kind)
	}
}

func TestAccountKindJSON(t *testing.T) {
	for _, kind := range []string{"hosting", "static"} {
		for _, object := range []any{models.Plan{Kind: models.AccountKind(kind)}, models.Account{Kind: models.AccountKind(kind)}} {
			raw, err := json.Marshal(object)
			assert.NoError(t, err)
			var data map[string]any
			assert.NoError(t, json.Unmarshal(raw, &data))
			if kind == "hosting" {
				assert.NotContains(t, data, "kind")
			} else {
				assert.Equal(t, "static", data["kind"])
			}
		}
	}
}
