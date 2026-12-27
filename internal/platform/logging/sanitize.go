package logging

import (
	"net/url"
	"regexp"
	"strings"
)

var sensitiveValuePattern = regexp.MustCompile(`(?i)(bearer\s+|token[=:]|secret[=:]|password[=:]|otp[=:]|pin[=:]|bvn[=:]|nin[=:]|account(?:_number)?[=:])[^\s,;]+`)

// Names whose value is private wherever they appear. A quoted name is JSON; an
// unquoted one needs "=" so that ordinary sentences survive.
const privateNames = `(?:access_|refresh_|id_)?token|secret(?:_key)?|password|passphrase|otp|pin|bvn|nin|account(?:_number)?|phone(?:_number)?|email|cookie|authorization|api[_-]?key|private[_-]?key|credential|signature|verif-hash|mono-sec-key`

var quotedFieldPattern = regexp.MustCompile(`(?i)(\\?["'](?:` + privateNames + `)\\?["']\s*:\s*)(\\?"(?:[^"\\]|\\[^"])*\\?"|'[^']*'|[^\s,;}\]]+)`)
var assignedFieldPattern = regexp.MustCompile(`(?i)\b((?:` + privateNames + `)\s*=\s*)("[^"]*"|[^\s,;&]+)`)
var headerPattern = regexp.MustCompile(`(?i)\b((?:set-cookie|cookie|authorization|proxy-authorization|x-api-key|api[_-]key|verif-hash|mono-sec-key)\s*:\s*)[^\r\n]+`)
var providerKeyPattern = regexp.MustCompile(`\b(?:[sp]k_(?:live|test)_|(?:live|test)_[sp]k_|FLWSECK(?:_TEST)?-|FLWPUBK(?:_TEST)?-)[A-Za-z0-9_-]+`)
var credentialURLPattern = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://[^:/\s]+:)[^@/\s]+@`)

// Redact removes credentials and restricted identifiers from values that may be
// emitted to logs. Logging is an operational diagnostic, not a data export.
func Redact(value string) string {
	if value == "" {
		return ""
	}
	value = providerKeyPattern.ReplaceAllString(value, "[redacted]")
	value = quotedFieldPattern.ReplaceAllString(value, `${1}"[redacted]"`)
	value = headerPattern.ReplaceAllString(value, "${1}[redacted]")
	value = assignedFieldPattern.ReplaceAllString(value, "${1}[redacted]")
	value = sensitiveValuePattern.ReplaceAllString(value, "$1[redacted]")
	value = credentialURLPattern.ReplaceAllString(value, "${1}[redacted]@")
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' {
			return ' '
		}
		return r
	}, value)
}

// SafePath preserves route shape while removing query strings and opaque
// identifiers from known sensitive paths. It is safe to use in access logs.
func SafePath(rawPath string) string {
	parsed, err := url.Parse(rawPath)
	if err != nil {
		return "[redacted]"
	}
	path := parsed.EscapedPath()
	if path == "" {
		path = "/"
	}
	// An empty segment must not separate a name from the secret after it.
	for strings.Contains(path, "//") {
		path = strings.ReplaceAll(path, "//", "/")
	}
	segments := strings.Split(path, "/")
	sensitiveParent := map[string]bool{
		"buyer-invitations":  true,
		"documents":          true,
		"webhooks":           true,
		"uploads":            true,
		"receipts":           true,
		"payment-intents":    true,
		"receipt":            true,
		"pay":                true,
		"c":                  true,
		"bank-authorization": true,
	}
	for index := range segments {
		if index > 0 && sensitiveParent[strings.ToLower(segments[index-1])] && segments[index] != "" {
			segments[index] = "[redacted]"
		}
	}
	return strings.Join(segments, "/")
}

// SafeAttributes returns a copy suitable for slog. Keys associated with
// secrets or personal data are replaced rather than merely value-redacted.
func SafeAttributes(attributes map[string]string) map[string]string {
	result := make(map[string]string, len(attributes))
	for key, value := range attributes {
		if sensitiveMetadataKey(strings.ToLower(key)) {
			result[key] = "[redacted]"
			continue
		}
		result[key] = Redact(value)
	}
	return result
}
