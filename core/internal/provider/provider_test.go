package provider_test

import (
	"context"
	"errors"
	"testing"

	"github.com/pidginhost/ph-panel/core/internal/crypto"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/provider"
)

// fakeAdapter is a minimal Adapter for exercising the registry
// without pulling a real provider's SDK into the test path.
type fakeAdapter struct{ slug string }

func (f *fakeAdapter) Type() string                        { return f.slug }
func (f *fakeAdapter) Capabilities() provider.Capabilities { return provider.Capabilities{} }
func (f *fakeAdapter) Validate(_ context.Context) error    { return nil }
func (f *fakeAdapter) Create(_ context.Context, _ provider.CreateRequest) (*provider.CreateResult, error) {
	return &provider.CreateResult{}, nil
}
func (f *fakeAdapter) Status(_ context.Context, _ string) (*provider.StatusResult, error) {
	return &provider.StatusResult{}, nil
}
func (f *fakeAdapter) Destroy(_ context.Context, _ string) error                { return nil }
func (f *fakeAdapter) SetRDNS(_ context.Context, _, _ string) error             { return nil }
func (f *fakeAdapter) ListImages(_ context.Context) ([]provider.Option, error)  { return nil, nil }
func (f *fakeAdapter) ListSizes(_ context.Context) ([]provider.Option, error)   { return nil, nil }
func (f *fakeAdapter) ListRegions(_ context.Context) ([]provider.Option, error) { return nil, nil }

func TestRegistry_OpenKnownType(t *testing.T) {
	r := provider.NewRegistry()
	r.Register("fake", func(p *models.Provider, _ *crypto.Keyring) (provider.Adapter, error) {
		return &fakeAdapter{slug: p.Type}, nil
	})
	a, err := r.Open(&models.Provider{Type: "fake"}, nil)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if a.Type() != "fake" {
		t.Errorf("Type=%q, want fake", a.Type())
	}
}

func TestRegistry_OpenUnknownType(t *testing.T) {
	r := provider.NewRegistry()
	_, err := r.Open(&models.Provider{Type: "nope"}, nil)
	if !errors.Is(err, provider.ErrUnknownType) {
		t.Fatalf("err=%v, want ErrUnknownType", err)
	}
}

func TestRegistry_RegisterReplaces(t *testing.T) {
	r := provider.NewRegistry()
	r.Register("fake", func(_ *models.Provider, _ *crypto.Keyring) (provider.Adapter, error) {
		return &fakeAdapter{slug: "v1"}, nil
	})
	r.Register("fake", func(_ *models.Provider, _ *crypto.Keyring) (provider.Adapter, error) {
		return &fakeAdapter{slug: "v2"}, nil
	})
	a, err := r.Open(&models.Provider{Type: "fake"}, nil)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if got := a.Type(); got != "v2" {
		t.Errorf("Type=%q, want v2 (replaced)", got)
	}
}

func TestRegistry_TypesEmptyByDefault(t *testing.T) {
	r := provider.NewRegistry()
	if len(r.Types()) != 0 {
		t.Errorf("expected empty registry, got %d types", len(r.Types()))
	}
	r.Register("a", func(_ *models.Provider, _ *crypto.Keyring) (provider.Adapter, error) {
		return &fakeAdapter{slug: "a"}, nil
	})
	r.Register("b", func(_ *models.Provider, _ *crypto.Keyring) (provider.Adapter, error) {
		return &fakeAdapter{slug: "b"}, nil
	})
	if got := len(r.Types()); got != 2 {
		t.Errorf("expected 2 registered types, got %d", got)
	}
}
