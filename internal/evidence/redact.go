package evidence

import (
	"regexp"
	"strings"
)

// Redacted replaces a secret in recorded parameters.
const Redacted = "[REDACTED]"

// Secrets are removed before a record is hashed, so an exported chain verifies as
// it stands and the secret never reaches memory, the archive or an export.
var sensitiveNames = []string{
	"password", "passwd", "passphrase", "secret", "token", "apikey", "authorization",
	"credential", "privatekey", "accesskey", "cookie", "connectionstring",
}

// Names that contain a sensitive word but hold no secret.
var harmlessNames = map[string]bool{
	"maxtokens": true, "totaltokens": true, "prompttokens": true, "completiontokens": true,
	"tokencount": true, "progresstoken": true, "credentialprovenance": true,
}

var secretValues = regexp.MustCompile(
	`(?i)\bbearer\s+[a-z0-9._~+/=-]{8,}` + // HTTP credentials
		`|\bgh[pousr]_[A-Za-z0-9]{20,}|\bgithub_pat_[A-Za-z0-9_]{20,}` + // GitHub
		`|\bAKIA[0-9A-Z]{16}\b` + // AWS access key ID
		`|\bxox[abeprs]-[A-Za-z0-9-]{10,}` + // Slack
		`|\bsk-[A-Za-z0-9_-]{20,}` + // OpenAI and Anthropic
		`|-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?(?:-----END [A-Z ]*PRIVATE KEY-----|$)`)

func sensitiveName(name string) bool {
	n := strings.NewReplacer("_", "", "-", "", ".", "", " ", "").Replace(strings.ToLower(name))
	if harmlessNames[n] {
		return false
	}
	for _, s := range sensitiveNames {
		if strings.Contains(n, s) {
			return true
		}
	}
	return false
}

// redact returns v without secrets. v holds decoded JSON and is modified in place.
func redact(v any) any {
	switch v := v.(type) {
	case map[string]any:
		for key, item := range v {
			if item != nil && sensitiveName(key) {
				v[key] = Redacted
			} else {
				v[key] = redact(item)
			}
		}
		return v
	case []any:
		for i, item := range v {
			v[i] = redact(item)
		}
		return v
	case string:
		return secretValues.ReplaceAllString(v, Redacted)
	default:
		return v
	}
}
