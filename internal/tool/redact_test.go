package tool

import (
	"strings"
	"testing"
)

func TestRedactRemovesCommonSecrets(t *testing.T) {
	privateKey := "-----BEGIN RSA PRIVATE KEY-----\nMIIEsecretsecret\n-----END RSA PRIVATE KEY-----"
	input := strings.Join([]string{
		`api_key = "sk-live-1234567890abcdef"`,
		`{"api_key":"json-secret-value-42"}`,
		`Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.secret.signature`,
		`password: "correct horse battery staple"`,
		privateKey,
		`ordinary := tokenizer.New()`,
	}, "\n")

	got := Redact(input)
	for _, leaked := range []string{
		"sk-live-1234567890abcdef",
		"json-secret-value-42",
		"eyJhbGciOiJIUzI1NiJ9.secret.signature",
		"correct horse battery staple",
		"correct",
		"horse",
		"MIIEsecretsecret",
	} {
		if strings.Contains(got, leaked) {
			t.Fatalf("redacted output leaked %q:\n%s", leaked, got)
		}
	}
	if !strings.Contains(got, "ordinary := tokenizer.New()") {
		t.Fatalf("redaction damaged ordinary code:\n%s", got)
	}
	if !strings.Contains(got, "[REDACTED]") {
		t.Fatalf("redacted output has no marker:\n%s", got)
	}
}
