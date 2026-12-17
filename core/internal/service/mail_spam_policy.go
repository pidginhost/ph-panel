package service

import (
	"math"
	"net/mail"
	"strings"
	"unicode"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

const (
	MaxSpamSenderListEntries = 256
	MaxSpamScoreThreshold    = 1000.0
	maxSpamSenderSelectorLen = 254
)

func BuildMailSpamPolicy(account *models.Account) *agentv1.MailSpamPolicy {
	if account == nil || account.Kind == models.KindStatic {
		return nil
	}
	mode := NormalizeSpamFilterMode(account.SpamFilterMode)
	prefix := NormalizeSpamSubjectPrefix(account.SpamSubjectPrefix)
	allow := normalizeStoredSpamSenderList(account.SpamAllowlist)
	block := normalizeStoredSpamSenderList(account.SpamBlocklist)
	score := NormalizeSpamScoreThreshold(account.SpamScoreThreshold)

	// No custom senders, no score override, and the node-default mode +
	// prefix: nothing tenant-specific to push, so the agent keeps its
	// static defaults.
	if mode == models.SpamFilterModeStandard && prefix == models.DefaultSpamSubjectPrefix &&
		len(allow) == 0 && len(block) == 0 && score == 0 {
		return nil
	}
	return &agentv1.MailSpamPolicy{
		Mode:           spamFilterModeProto(mode),
		SubjectPrefix:  prefix,
		Allowlist:      allow,
		Blocklist:      block,
		ScoreThreshold: score,
	}
}

// NormalizeSpamSenderList lowercases, trims, and de-duplicates sender
// addresses/domains for an allow/block list, dropping empties and
// preserving first-seen order. API validation runs on the normalized
// result before it is stored or included in desired state.
func NormalizeSpamSenderList(in []string) []string {
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, v := range in {
		v = strings.ToLower(strings.TrimSpace(v))
		if v == "" {
			continue
		}
		if _, dup := seen[v]; dup {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}

// normalizeStoredSpamSenderList protects the agent contract from values
// persisted before API validation and database constraints were added.
func normalizeStoredSpamSenderList(in []string) []string {
	normalized := NormalizeSpamSenderList(in)
	out := make([]string, 0, min(len(normalized), MaxSpamSenderListEntries))
	for _, selector := range normalized {
		if !ValidSpamSenderSelector(selector) {
			continue
		}
		out = append(out, selector)
		if len(out) == MaxSpamSenderListEntries {
			break
		}
	}
	return out
}

// ValidSpamSenderSelector accepts one plain mailbox address, bare DNS
// domain, or @domain selector using the same bounds as the mail agent.
func ValidSpamSenderSelector(selector string) bool {
	selector = strings.ToLower(strings.TrimSpace(selector))
	if selector == "" || len(selector) > maxSpamSenderSelectorLen {
		return false
	}
	if strings.HasPrefix(selector, "@") {
		return validSpamSenderDomain(strings.TrimPrefix(selector, "@"))
	}
	if !strings.Contains(selector, "@") {
		return validSpamSenderDomain(selector)
	}
	if strings.Count(selector, "@") != 1 {
		return false
	}
	parsed, err := mail.ParseAddress(selector)
	if err != nil || parsed.Name != "" || parsed.Address != selector {
		return false
	}
	local, domain, _ := strings.Cut(selector, "@")
	return local != "" && len(local) <= 64 && safeSpamSenderAddressSegment(local) &&
		validSpamSenderDomain(domain)
}

func validSpamSenderDomain(domain string) bool {
	if domain == "" || len(domain) > 253 || strings.HasPrefix(domain, ".") || strings.HasSuffix(domain, ".") {
		return false
	}
	for _, label := range strings.Split(domain, ".") {
		if label == "" || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return false
		}
		for _, r := range label {
			if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
				return false
			}
		}
	}
	return true
}

func safeSpamSenderAddressSegment(value string) bool {
	if value == "" || value == "." || value == ".." || strings.ContainsAny(value, "/\\\x00:") {
		return false
	}
	lower := strings.ToLower(value)
	if strings.Contains(lower, "%2f") || strings.Contains(lower, "%5c") || strings.Contains(lower, "%00") {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return false
		}
	}
	return true
}

func ValidSpamScoreThreshold(score float64) bool {
	return !math.IsNaN(score) && !math.IsInf(score, 0) && score >= 0 && score <= MaxSpamScoreThreshold
}

func NormalizeSpamScoreThreshold(score float64) float64 {
	if !ValidSpamScoreThreshold(score) {
		return 0
	}
	return score
}

func NormalizeSpamFilterMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case models.SpamFilterModeStrict:
		return models.SpamFilterModeStrict
	case models.SpamFilterModeRelaxed:
		return models.SpamFilterModeRelaxed
	default:
		return models.SpamFilterModeStandard
	}
}

// NormalizeSpamSubjectPrefix bounds the prefix written into the node's
// shared rspamd config: no control characters, which would stop rspamd
// loading its config for every tenant on the node.
func NormalizeSpamSubjectPrefix(prefix string) string {
	prefix = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, prefix)
	prefix = strings.TrimSpace(prefix)
	if prefix == "" {
		return models.DefaultSpamSubjectPrefix
	}
	runes := []rune(prefix)
	if len(runes) > 32 {
		prefix = strings.TrimSpace(string(runes[:32]))
	}
	return prefix
}

func spamFilterModeProto(mode string) agentv1.MailSpamFilterMode {
	switch mode {
	case models.SpamFilterModeStrict:
		return agentv1.MailSpamFilterMode_MAIL_SPAM_FILTER_MODE_STRICT
	case models.SpamFilterModeRelaxed:
		return agentv1.MailSpamFilterMode_MAIL_SPAM_FILTER_MODE_RELAXED
	default:
		return agentv1.MailSpamFilterMode_MAIL_SPAM_FILTER_MODE_STANDARD
	}
}
