package carddav

import (
	"bytes"
	"fmt"
	"io"
	"strings"

	"github.com/emersion/go-vcard"
	wcarddav "github.com/emersion/go-webdav/carddav"
)

func cardMatchesPropFilters(card vcard.Card, filters []wcarddav.PropFilter, test wcarddav.FilterTest) (bool, error) {
	if len(filters) == 0 {
		return true, nil
	}
	switch test {
	case "", wcarddav.FilterAnyOf:
		for _, f := range filters {
			match, err := matchPropFilter(card, f)
			if err != nil {
				return false, err
			}
			if match {
				return true, nil
			}
		}
		return false, nil
	case wcarddav.FilterAllOf:
		for _, f := range filters {
			match, err := matchPropFilter(card, f)
			if err != nil {
				return false, err
			}
			if !match {
				return false, nil
			}
		}
		return true, nil
	default:
		return false, fmt.Errorf("unknown query filter test %q", test)
	}
}

func matchPropFilter(card vcard.Card, filter wcarddav.PropFilter) (bool, error) {
	fields := cardFields(card, filter.Name)
	if len(fields) == 0 {
		return filter.IsNotDefined, nil
	}
	if filter.IsNotDefined {
		return false, nil
	}
	if len(filter.TextMatches) == 0 && len(filter.Params) == 0 {
		return true, nil
	}
	for _, field := range fields {
		match, err := matchPropField(field, filter)
		if err != nil {
			return false, err
		}
		if match {
			return true, nil
		}
	}
	return false, nil
}

func matchPropField(field *vcard.Field, filter wcarddav.PropFilter) (bool, error) {
	if field == nil {
		return false, nil
	}
	switch filter.Test {
	case "", wcarddav.FilterAnyOf:
		for _, tm := range filter.TextMatches {
			match, err := matchTextMatch(tm, field.Value)
			if err != nil {
				return false, err
			}
			if match {
				return true, nil
			}
		}
		for _, param := range filter.Params {
			match, err := matchParamFilter(field, param)
			if err != nil {
				return false, err
			}
			if match {
				return true, nil
			}
		}
		return false, nil
	case wcarddav.FilterAllOf:
		for _, tm := range filter.TextMatches {
			match, err := matchTextMatch(tm, field.Value)
			if err != nil {
				return false, err
			}
			if !match {
				return false, nil
			}
		}
		for _, param := range filter.Params {
			match, err := matchParamFilter(field, param)
			if err != nil {
				return false, err
			}
			if !match {
				return false, nil
			}
		}
		return true, nil
	default:
		return false, fmt.Errorf("unknown property filter test %q", filter.Test)
	}
}

func matchParamFilter(field *vcard.Field, filter wcarddav.ParamFilter) (bool, error) {
	values, ok := paramValues(field.Params, filter.Name)
	if !ok {
		return filter.IsNotDefined, nil
	}
	if filter.IsNotDefined {
		return false, nil
	}
	if filter.TextMatch == nil {
		return true, nil
	}
	return matchTextMatchValues(*filter.TextMatch, values)
}

func matchTextMatch(tm wcarddav.TextMatch, value string) (bool, error) {
	return matchTextMatchValues(tm, []string{value})
}

func matchTextMatchValues(tm wcarddav.TextMatch, values []string) (bool, error) {
	rawMatch := false
	for _, value := range values {
		match, err := rawTextMatch(tm, value)
		if err != nil {
			return false, err
		}
		if match {
			rawMatch = true
			break
		}
	}
	if tm.NegateCondition {
		return !rawMatch, nil
	}
	return rawMatch, nil
}

func rawTextMatch(tm wcarddav.TextMatch, value string) (bool, error) {
	value = strings.ToLower(value)
	query := strings.ToLower(tm.Text)
	switch tm.MatchType {
	case wcarddav.MatchEquals:
		return value == query, nil
	case wcarddav.MatchStartsWith:
		return strings.HasPrefix(value, query), nil
	case wcarddav.MatchEndsWith:
		return strings.HasSuffix(value, query), nil
	case "", wcarddav.MatchContains:
		return strings.Contains(value, query), nil
	default:
		return false, fmt.Errorf("unknown text-match type %q", tm.MatchType)
	}
}

func filterAddressObjects(req *wcarddav.AddressDataRequest, objects []wcarddav.AddressObject) []wcarddav.AddressObject {
	if req == nil || req.AllProp || len(req.Props) == 0 {
		return objects
	}
	out := make([]wcarddav.AddressObject, 0, len(objects))
	for i := range objects {
		out = append(out, *filterAddressObject(req, &objects[i]))
	}
	return out
}

func filterAddressObject(req *wcarddav.AddressDataRequest, obj *wcarddav.AddressObject) *wcarddav.AddressObject {
	if obj == nil || req == nil || req.AllProp || len(req.Props) == 0 {
		return obj
	}
	filtered := *obj
	filtered.Card = make(vcard.Card, len(req.Props)+1)
	if key, fields, ok := cardFieldsWithKey(obj.Card, vcard.FieldVersion); ok {
		filtered.Card[key] = fields
	}
	for _, prop := range req.Props {
		if key, fields, ok := cardFieldsWithKey(obj.Card, prop); ok {
			filtered.Card[key] = fields
		}
	}
	return &filtered
}

func cardFields(card vcard.Card, name string) []*vcard.Field {
	_, fields, _ := cardFieldsWithKey(card, name)
	return fields
}

func cardFieldsWithKey(card vcard.Card, name string) (string, []*vcard.Field, bool) {
	if fields, ok := card[name]; ok {
		return name, fields, true
	}
	for key, fields := range card {
		if strings.EqualFold(key, name) {
			return key, fields, true
		}
	}
	return "", nil, false
}

func paramValues(params vcard.Params, name string) ([]string, bool) {
	for key, values := range params {
		if strings.EqualFold(key, name) {
			return values, true
		}
	}
	return nil, false
}

func encodeVCard(card vcard.Card) ([]byte, error) {
	var buf bytes.Buffer
	if err := vcard.NewEncoder(&buf).Encode(card); err != nil {
		return nil, err
	}
	b, err := io.ReadAll(&buf)
	if err != nil {
		return nil, err
	}
	return b, nil
}
