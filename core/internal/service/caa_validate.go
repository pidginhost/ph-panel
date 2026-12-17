package service

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// maxCAATagLen is the longest tag RFC 8659 section 4.1 allows.
const maxCAATagLen = 15

// ValidateCAA checks CAA record data in presentation form: flags, tag, then
// the value quoted or as one bare word. It mirrors the agent's parseCAA
// (internal/provisioner/dns/knot/caa.go): Knot's zone file scanner reads an
// unquoted ";" as a comment and a parenthesis as a line group, so the agent
// refuses data it would not read exactly as written, and a refused record
// fails the whole zone sync on the node. Keep the two in step.
func ValidateCAA(data string) error {
	if strings.ContainsAny(data, "\r\n") {
		return errors.New("line break in record data")
	}
	s := strings.TrimLeft(data, " \t")
	flags, s := cutCAAField(s)
	if flags == "" {
		return errors.New("missing flags")
	}
	if !caaAllDigits(flags) {
		return fmt.Errorf("flags %q are not a number from 0 to 255", flags)
	}
	if _, err := strconv.ParseUint(flags, 10, 8); err != nil {
		return fmt.Errorf("flags %q are not a number from 0 to 255", flags)
	}
	tag, s := cutCAAField(s)
	if tag == "" {
		return errors.New("missing tag")
	}
	if len(tag) > maxCAATagLen || !caaAllAlphanumeric(tag) {
		return fmt.Errorf("tag %q is not 1 to %d letters and digits", tag, maxCAATagLen)
	}
	if s == "" {
		return errors.New("missing value")
	}
	var err error
	if s[0] == '"' {
		s, err = readCAAQuoted(s[1:])
	} else {
		s, err = readCAABare(s)
	}
	if err != nil {
		return err
	}
	if strings.TrimLeft(s, " \t") != "" {
		return errors.New("text after the value; quote a value that contains spaces")
	}
	return nil
}

// cutCAAField splits off the first field of s, ending at a space or tab, and
// returns it with the rest of s after the blanks that follow it.
func cutCAAField(s string) (field, rest string) {
	end := strings.IndexAny(s, " \t")
	if end < 0 {
		return s, ""
	}
	return s[:end], strings.TrimLeft(s[end:], " \t")
}

// readCAAQuoted reads a quoted value up to its closing quote and returns
// what follows it. s starts after the opening quote.
func readCAAQuoted(s string) (string, error) {
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch {
		case ch == '"':
			return s[i+1:], nil
		case ch == '\\':
			n, err := readCAAEscape(s[i+1:])
			if err != nil {
				return "", err
			}
			i += n
		case ch < 0x20 && ch != '\t', ch == 0x7f:
			return "", fmt.Errorf("control character %#x in the value; write it as \\DDD", ch)
		}
	}
	return "", errors.New("value has no closing quote")
}

// readCAABare reads an unquoted value up to the next space or tab and
// returns what follows it.
func readCAABare(s string) (string, error) {
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch {
		case ch == ' ' || ch == '\t':
			return s[i:], nil
		case ch == '\\':
			n, err := readCAAEscape(s[i+1:])
			if err != nil {
				return "", err
			}
			i += n
		case ch == '"' || ch == ';' || ch == '(' || ch == ')':
			return "", fmt.Errorf("unquoted %q in the value; quote the value", ch)
		case ch < 0x20 || ch == 0x7f:
			return "", fmt.Errorf("control character %#x in the value; write it as \\DDD", ch)
		}
	}
	return "", nil
}

// readCAAEscape reads the escape after a backslash: \DDD is the byte with
// that decimal value, any other character stands for itself. It returns how
// many characters of s it used.
func readCAAEscape(s string) (int, error) {
	if s == "" {
		return 0, errors.New("backslash at the end of the value")
	}
	if s[0] < '0' || s[0] > '9' {
		if s[0] < 0x20 || s[0] == 0x7f {
			return 0, fmt.Errorf("control character %#x in the value; write it as \\DDD", s[0])
		}
		return 1, nil
	}
	if len(s) < 3 || !caaAllDigits(s[:3]) {
		return 0, errors.New(`a \DDD escape needs three digits`)
	}
	if _, err := strconv.ParseUint(s[:3], 10, 8); err != nil {
		return 0, fmt.Errorf(`escape \%s is above 255`, s[:3])
	}
	return 3, nil
}

func caaAllDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return s != ""
}

func caaAllAlphanumeric(s string) bool {
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if (ch < '0' || ch > '9') && (ch < 'a' || ch > 'z') && (ch < 'A' || ch > 'Z') {
			return false
		}
	}
	return s != ""
}
