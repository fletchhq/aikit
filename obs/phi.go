package obs

import (
	"context"
	"regexp"

	"github.com/fletchhq/aikit"
)

// RedactedText replaces sensitive values in span attributes.
const RedactedText = "[redacted]"

// phiPatterns match values that identify a person in free text.
var phiPatterns = []*regexp.Regexp{
	regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`),
	regexp.MustCompile(`\b\d{3}-\d{2}-\d{4}\b`),
	regexp.MustCompile(`\b(?:\d[ -]?){12,18}\d\b`),
	regexp.MustCompile(`(?:\+?1[ .\-]?)?\(?\b\d{3}\)?[ .\-]?\d{3}[ .\-]?\d{4}\b`),
	regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}\b`),
	regexp.MustCompile(`\b(?:0?[1-9]|1[0-2])/(?:0?[1-9]|[12]\d|3[01])/(?:19|20)\d{2}\b`),
}

// PHIRedactor returns an aikit.Redactor that replaces email addresses, US
// Social Security numbers, card and account numbers, phone numbers, IPv4
// addresses, and m/d/yyyy dates with RedactedText. It catches common
// identifiers in free text; it is not a full de-identification under
// HIPAA.
func PHIRedactor() aikit.Redactor { return phiRedactor{} }

type phiRedactor struct{}

func (phiRedactor) Name() string { return "phi" }

func (phiRedactor) Redact(_ context.Context, s string) string {
	for _, re := range phiPatterns {
		s = re.ReplaceAllString(s, RedactedText)
	}
	return s
}
