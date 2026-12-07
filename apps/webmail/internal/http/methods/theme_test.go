package methods

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/session"
	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/theme"
)

func TestThemeListRejectsUnauthenticated(t *testing.T) {
	h := ThemeList(nil)
	_, err := h(context.Background(), json.RawMessage(`{}`))
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 401 || p.Type != problemUnauthenticated {
		t.Fatalf("expected unauthenticated problem, got %#v / %v", p, err)
	}
}

func TestThemeListReturnsCatalogueForSession(t *testing.T) {
	h := ThemeList([]theme.Manifest{{
		ID:    "operator",
		Label: "Operator",
		Light: map[string]string{"--color-primary": "#123456"},
	}})
	ctx := contextWithSession(t, session.Session{
		ID:             uuid.New(),
		EmailAccountID: uuid.New(),
		OwnerEmail:     "user@example.com",
	})

	out, err := h(ctx, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("Theme/list: %v", err)
	}
	body, ok := out.(ThemeListOut)
	if !ok {
		t.Fatalf("expected ThemeListOut, got %T", out)
	}
	if len(body.Themes) != 1 || body.Themes[0].ID != "operator" {
		t.Fatalf("unexpected themes: %+v", body.Themes)
	}
	if body.Themes[0].Light["--color-primary"] != "#123456" {
		t.Fatalf("light vars not returned: %+v", body.Themes[0].Light)
	}
}
