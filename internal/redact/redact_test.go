package redact

import (
	"strings"
	"testing"
)

func TestScan(t *testing.T) {
	cases := []struct {
		name, in, want string
		kind           Kind
	}{
		{"visa", "card 4111 1111 1111 1111 please", "card [REDACTED:CARD_NUMBER] please", CardNumber},
		{"amex dashed", "4111-1111-1111-1111", "[REDACTED:CARD_NUMBER]", CardNumber},
		{"ssn", "SSN 123-45-6789.", "SSN [REDACTED:SSN].", SSN},
		{"email", "mail jane.doe+bank@example.co.uk now", "mail [REDACTED:EMAIL] now", Email},
		{"phone", "call (315) 555-0100 today", "call [REDACTED:PHONE] today", Phone},
		{"aws key", "key AKIAIOSFODNN7EXAMPLE", "key [REDACTED:AWS_ACCESS_KEY]", AWSKey},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := Findings{}
			if got := Scan(tc.in, findings); got != tc.want {
				t.Errorf("Scan(%q) = %q, want %q", tc.in, got, tc.want)
			}
			if findings[tc.kind] != 1 {
				t.Errorf("findings = %v", findings)
			}
		})
	}
}

func TestLuhnKeepsNonCardNumbers(t *testing.T) {
	findings := Findings{}
	in := "order 4111111111111112 and txn_1001 for $42.50"
	if got := Scan(in, findings); got != in || findings.Total() != 0 {
		t.Errorf("non-card digits were redacted: %q %v", got, findings)
	}
}

func TestFindingsKinds(t *testing.T) {
	findings := Findings{}
	Scan("a@b.io 123-45-6789 a@b.io", findings)
	if findings.Total() != 3 || strings.Join(findings.Kinds(), ",") != "ssn,email" {
		t.Errorf("findings = %v kinds = %v", findings, findings.Kinds())
	}
}
