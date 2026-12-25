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
		_, s, err = readDNSQuoted(s[1:])
	} else {
		_, s, err = readDNSBare(s)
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

// readDNSQuoted reads a quoted value up to its closing quote and returns it
// with what follows. s starts after the opening quote.
func readDNSQuoted(s string) (value []byte, rest string, err error) {
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch {
		case ch == '"':
			return value, s[i+1:], nil
		case ch == '\\':
			b, n, err := readDNSEscape(s[i+1:])
			if err != nil {
				return nil, "", err
			}
			value = append(value, b)
			i += n
		case ch < 0x20 && ch != '\t', ch == 0x7f:
			return nil, "", fmt.Errorf("control character %#x in the value; write it as \\DDD", ch)
		default:
			value = append(value, ch)
		}
	}
	return nil, "", errors.New("value has no closing quote")
}

// readDNSBare reads an unquoted value up to the next space or tab and
// returns it with what follows.
func readDNSBare(s string) (value []byte, rest string, err error) {
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch {
		case ch == ' ' || ch == '\t':
			return value, s[i:], nil
		case ch == '\\':
			b, n, err := readDNSEscape(s[i+1:])
			if err != nil {
				return nil, "", err
			}
			value = append(value, b)
			i += n
		case ch == '"' || ch == ';' || ch == '(' || ch == ')':
			return nil, "", fmt.Errorf("unquoted %q in the value; quote the value", ch)
		case ch < 0x20 || ch == 0x7f:
			return nil, "", fmt.Errorf("control character %#x in the value; write it as \\DDD", ch)
		default:
			value = append(value, ch)
		}
	}
	return value, "", nil
}

// readDNSEscape reads the escape after a backslash: \DDD is the byte with
// that decimal value, any other character stands for itself. It returns the
// byte and how many characters of s it used.
func readDNSEscape(s string) (byte, int, error) {
	if s == "" {
		return 0, 0, errors.New("backslash at the end of the value")
	}
	if s[0] < '0' || s[0] > '9' {
		if s[0] < 0x20 || s[0] == 0x7f {
			return 0, 0, fmt.Errorf("control character %#x in the value; write it as \\DDD", s[0])
		}
		return s[0], 1, nil
	}
	if len(s) < 3 || !caaAllDigits(s[:3]) {
		return 0, 0, errors.New(`a \DDD escape needs three digits`)
	}
	n, err := strconv.ParseUint(s[:3], 10, 8)
	if err != nil {
		return 0, 0, fmt.Errorf(`escape \%s is above 255`, s[:3])
	}
	return byte(n), 3, nil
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
		if !isASCIIAlnum(s[i]) {
			return false
		}
	}
	return s != ""
}

func isASCIIAlnum(ch byte) bool {
	return (ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z')
}
