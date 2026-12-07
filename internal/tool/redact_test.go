package tool

import (
	"encoding/json"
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

func TestRedactKeepsJSONValid(t *testing.T) {
	input := `{"api_key":"json-secret-value-42","nested":{"token":"eyJhbGciOiJIUzI1NiJ9"},"ordinary":"keep"}`
	got := Redact(input)
	if !json.Valid([]byte(got)) {
		t.Fatalf("redaction broke JSON: %s", got)
	}
	for _, leaked := range []string{"json-secret-value-42", "eyJhbGciOiJIUzI1NiJ9"} {
		if strings.Contains(got, leaked) {
			t.Fatalf("redacted JSON leaked %q: %s", leaked, got)
		}
	}
}

func TestRedactRemovesURLCredentials(t *testing.T) {
	input := strings.Join([]string{
		`GET http://user:fake-password-word@example.com/path`,
		`Authorization: Basic dXNlcjpwYXNz`,
		`Cookie: session=session=json-secret-value-42`,
	}, "\n")
	got := Redact(input)
	for _, leaked := range []string{
		"fake-password-word",
		"dXNlcjpwYXNz",
		"session=session=json-secret-value-42",
	} {
		if strings.Contains(got, leaked) {
			t.Fatalf("redacted output leaked %q:\n%s", leaked, got)
		}
	}
	if !strings.Contains(got, "http://[REDACTED]@example.com/path") {
		t.Fatalf("URL userinfo not redacted:\n%s", got)
	}
}
