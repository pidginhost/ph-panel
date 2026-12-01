package mailaddr

import (
	"errors"
	"net/mail"
	"strings"
)

var errAddressGroup = errors.New("mailaddr: group syntax is not a mailbox")

func ParseMailbox(raw string) (*mail.Address, error) {
	trimmed := strings.TrimSpace(raw)
	if hasGroupSyntax(trimmed) {
		return nil, errAddressGroup
	}
	return mail.ParseAddress(trimmed)
}

func hasGroupSyntax(raw string) bool {
	inQuote := false
	escaped := false
	commentDepth := 0
	angleDepth := 0
	bracketDepth := 0
	for _, r := range raw {
		if escaped {
			escaped = false
			continue
		}
		if inQuote {
			if r == '\\' {
				escaped = true
				continue
			}
			if r == '"' {
				inQuote = false
			}
			continue
		}
		if commentDepth > 0 {
			if r == '\\' {
				escaped = true
				continue
			}
			switch r {
			case '(':
				commentDepth++
			case ')':
				commentDepth--
			}
			continue
		}
		switch r {
		case '"':
			inQuote = true
		case '(':
			commentDepth++
		case '<':
			angleDepth++
		case '>':
			if angleDepth > 0 {
				angleDepth--
			}
		case '[':
			bracketDepth++
		case ']':
			if bracketDepth > 0 {
				bracketDepth--
			}
		case ':':
			if angleDepth == 0 && bracketDepth == 0 {
				return true
			}
		}
	}
	return false
}
