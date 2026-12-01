package models

import "strings"

// WAF modes for a domain (nginx ModSecurity on the agent). Off renders
// no WAF directives; Detect runs DetectionOnly (log, never block); On
// blocks. Stored canonically; "" in the column is normalized to off on
// read paths that care.
const (
	WAFModeOff    = "off"
	WAFModeOn     = "on"
	WAFModeDetect = "detect"
)

// NormalizeWAFMode canonicalizes a WAF mode, mapping empty to off.
// System-boundary callers must gate explicit input with ValidWAFMode;
// unknown stored input maps to off so stale data cannot enable the engine.
func NormalizeWAFMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case WAFModeOn:
		return WAFModeOn
	case WAFModeDetect:
		return WAFModeDetect
	default:
		return WAFModeOff
	}
}

// ValidWAFMode reports whether the input explicitly names a known WAF
// mode. Empty stored values remain readable through NormalizeWAFMode,
// but mutation requests must use "off" so a missing field cannot disable
// protection.
func ValidWAFMode(mode string) bool {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case WAFModeOff, WAFModeOn, WAFModeDetect:
		return true
	default:
		return false
	}
}
