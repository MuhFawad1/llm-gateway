// Package redact finds personal data and secrets in prompts before they leave the network.
package redact

import (
	"regexp"
	"strings"
)

// Kind is a category of sensitive data.
type Kind string

// Detected kinds.
const (
	CardNumber Kind = "card_number"
	SSN        Kind = "ssn"
	Email      Kind = "email"
	Phone      Kind = "phone"
	AWSKey     Kind = "aws_access_key"
)

type detector struct {
	kind  Kind
	re    *regexp.Regexp
	valid func(string) bool
}

// Order matters: card numbers before phone numbers, which would otherwise match digit runs.
var detectors = []detector{
	{kind: CardNumber, re: regexp.MustCompile(`\b(?:\d[ -]?){12,18}\d\b`), valid: luhn},
	{kind: SSN, re: regexp.MustCompile(`\b\d{3}-\d{2}-\d{4}\b`)},
	{kind: AWSKey, re: regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)},
	{kind: Email, re: regexp.MustCompile(`\b[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}\b`)},
	{kind: Phone, re: regexp.MustCompile(`(?:\+1[ -.]?)?\(?\b\d{3}\)?[ -.]?\d{3}[ -.]\d{4}\b`)},
}

// luhn validates card numbers so order ids and timestamps are not redacted.
func luhn(candidate string) bool {
	var digits []int
	for _, r := range candidate {
		if r >= '0' && r <= '9' {
			digits = append(digits, int(r-'0'))
		}
	}
	if len(digits) < 13 || len(digits) > 19 {
		return false
	}
	sum := 0
	for i := len(digits) - 1; i >= 0; i-- {
		d := digits[i]
		if (len(digits)-1-i)%2 == 1 {
			d *= 2
			if d > 9 {
				d -= 9
			}
		}
		sum += d
	}
	return sum%10 == 0
}

// Findings counts matches per kind.
type Findings map[Kind]int

// Total returns the number of matches.
func (f Findings) Total() int {
	n := 0
	for _, c := range f {
		n += c
	}
	return n
}

// Kinds lists the kinds found, for error messages.
func (f Findings) Kinds() []string {
	out := make([]string, 0, len(f))
	for _, d := range detectors {
		if f[d.kind] > 0 {
			out = append(out, string(d.kind))
		}
	}
	return out
}

// Scan replaces sensitive values with [REDACTED:<kind>] and counts them.
func Scan(text string, findings Findings) string {
	for _, d := range detectors {
		text = d.re.ReplaceAllStringFunc(text, func(match string) string {
			if d.valid != nil && !d.valid(match) {
				return match
			}
			findings[d.kind]++
			return "[REDACTED:" + strings.ToUpper(string(d.kind)) + "]"
		})
	}
	return text
}
