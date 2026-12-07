package middleware_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"

	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
)

func TestHasDomainScopeMatchesUUIDFormats(t *testing.T) {
	id := uuid.MustParse("7484e4c2-7c10-4e79-94fa-f0cc04870c18")
	for _, value := range []string{
		id.String(),
		strings.ToUpper(id.String()),
		strings.ReplaceAll(id.String(), "-", ""),
		"urn:uuid:" + id.String(),
		"{" + id.String() + "}",
	} {
		t.Run(value, func(t *testing.T) {
			ctx := context.WithValue(t.Context(), mw.CtxAuthMethod, mw.AuthMethodAPIToken)
			ctx = context.WithValue(ctx, mw.CtxAPITokenScopes, []string{"dns:domain:" + value})
			for _, write := range []bool{false, true} {
				assert.True(t, mw.HasDomainScope(ctx, id, write), "own domain; write=%v", write)
				assert.False(t, mw.HasDomainScope(ctx, uuid.New(), write), "other domain; write=%v", write)
			}
		})
	}
}
