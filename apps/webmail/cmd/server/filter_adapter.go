package main

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/corefilters"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/http/methods"
)

// coreFilterService adapts the corefilters HTTP client to the
// methods.FilterService surface the Filter/* handlers consume. It
// converts between the two identical-but-distinct wire structs and
// maps the client's validation error onto the handler's typed error.
type coreFilterService struct {
	client *corefilters.Client
}

func newCoreFilterService(client *corefilters.Client) *coreFilterService {
	return &coreFilterService{client: client}
}

var _ methods.FilterService = (*coreFilterService)(nil)

func (s *coreFilterService) List(ctx context.Context, accountID uuid.UUID) ([]methods.MailFilter, error) {
	filters, err := s.client.List(ctx, accountID)
	if err != nil {
		return nil, translateFilterError(err)
	}
	return toMailFilters(filters), nil
}

func (s *coreFilterService) Replace(ctx context.Context, accountID uuid.UUID, in []methods.MailFilter) ([]methods.MailFilter, error) {
	filters, err := s.client.Replace(ctx, accountID, fromMailFilters(in))
	if err != nil {
		return nil, translateFilterError(err)
	}
	return toMailFilters(filters), nil
}

func translateFilterError(err error) error {
	var ve *corefilters.ValidationError
	if errors.As(err, &ve) {
		return &methods.MailFilterRejected{Code: ve.Code}
	}
	return err
}

func toMailFilters(in []corefilters.Filter) []methods.MailFilter {
	out := make([]methods.MailFilter, 0, len(in))
	for _, f := range in {
		out = append(out, methods.MailFilter{
			ID:          f.ID,
			Name:        f.Name,
			Enabled:     f.Enabled,
			Field:       f.Field,
			Operator:    f.Operator,
			Value:       f.Value,
			Action:      f.Action,
			Destination: f.Destination,
		})
	}
	return out
}

func fromMailFilters(in []methods.MailFilter) []corefilters.Filter {
	out := make([]corefilters.Filter, 0, len(in))
	for _, f := range in {
		out = append(out, corefilters.Filter{
			ID:          f.ID,
			Name:        f.Name,
			Enabled:     f.Enabled,
			Field:       f.Field,
			Operator:    f.Operator,
			Value:       f.Value,
			Action:      f.Action,
			Destination: f.Destination,
		})
	}
	return out
}
