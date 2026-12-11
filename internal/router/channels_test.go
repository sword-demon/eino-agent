package router

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

// signMessage computes the HMAC-SHA256 hex digest a channel expects.
func signMessage(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

// signedHeaders builds the header set for a signed delivery.
func signedHeaders(header, signature string) http.Header {
	headers := http.Header{}
	headers.Set(header, signature)
	return headers
}

func TestIMChannelParsesSignedEvent(t *testing.T) {
	const secret = "im-secret"
	body := []byte(`{"id":"evt-1","sender":"alice","title":"login broken","text":"500 on login"}`)
	channel := &IMChannel{Secret: secret}

	event, err := channel.Parse(signedHeaders(imSignatureHeader, signMessage(secret, body)), body)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if event.ID != "evt-1" {
		t.Fatalf("id = %q, want evt-1", event.ID)
	}
	if event.Channel != "im" {
		t.Fatalf("channel = %q, want im", event.Channel)
	}
	if event.SourceID != "alice" || event.Actor != "alice" {
		t.Fatalf("actor/source = %q/%q, want alice", event.Actor, event.SourceID)
	}
	if event.Subject != "login broken" || event.Body != "500 on login" {
		t.Fatalf("subject/body = %q/%q", event.Subject, event.Body)
	}
	if event.ReceivedAt.IsZero() {
		t.Fatal("ReceivedAt was not set")
	}
}

// TestIMChannelGeneratesUniqueIDPerDelivery guards the dedupe key a channel
// invents when the payload carries no delivery id. Deriving it from the sender
// would make every later message from that sender look like a redelivery and
// silently drop it, so the key must follow the payload, not the sender.
func TestIMChannelGeneratesUniqueIDPerDelivery(t *testing.T) {
	const secret = "im-secret"
	channel := &IMChannel{Secret: secret}
	first := []byte(`{"sender":"bob","title":"t","text":"first"}`)
	second := []byte(`{"sender":"bob","title":"t","text":"second"}`)

	firstEvent, err := channel.Parse(signedHeaders(imSignatureHeader, signMessage(secret, first)), first)
	if err != nil {
		t.Fatalf("Parse first: %v", err)
	}
	secondEvent, err := channel.Parse(signedHeaders(imSignatureHeader, signMessage(secret, second)), second)
	if err != nil {
		t.Fatalf("Parse second: %v", err)
	}
	if firstEvent.ID == "" || secondEvent.ID == "" {
		t.Fatal("a synthetic id must never be empty")
	}
	if firstEvent.ID == secondEvent.ID {
		t.Fatalf("two deliveries from one sender share id %q; the second would be dropped", firstEvent.ID)
	}
	if strings.Contains(firstEvent.ID, "bob") {
		t.Fatalf("id %q is derived from the sender", firstEvent.ID)
	}
	if firstEvent.Metadata["dedupe"] != "synthetic" {
		t.Fatalf("metadata dedupe = %q, want synthetic", firstEvent.Metadata["dedupe"])
	}
}

func TestChannelsRejectBadSignatures(t *testing.T) {
	body := []byte(`{"id":"x"}`)
	cases := []struct {
		name    string
		channel Channel
		header  string
		sig     string
	}{
		{name: "im wrong signature", channel: &IMChannel{Secret: "s"}, header: imSignatureHeader, sig: "deadbeef"},
		{name: "im missing signature", channel: &IMChannel{Secret: "s"}, header: imSignatureHeader, sig: ""},
		{name: "im no secret configured", channel: &IMChannel{}, header: imSignatureHeader, sig: signMessage("s", body)},
		{name: "github wrong signature", channel: &GitHubChannel{Secret: "s"}, header: githubSignatureHeader, sig: "sha256=deadbeef"},
		{name: "github missing signature", channel: &GitHubChannel{Secret: "s"}, header: githubSignatureHeader, sig: ""},
		{name: "github no secret configured", channel: &GitHubChannel{}, header: githubSignatureHeader, sig: "sha256=" + signMessage("s", body)},
		{name: "email wrong signature", channel: &EmailChannel{Secret: "s"}, header: emailSignatureHeader, sig: "deadbeef"},
		{name: "email missing signature", channel: &EmailChannel{Secret: "s"}, header: emailSignatureHeader, sig: ""},
		{name: "email no secret configured", channel: &EmailChannel{}, header: emailSignatureHeader, sig: signMessage("s", body)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := tc.channel.Parse(signedHeaders(tc.header, tc.sig), body)
			if !errors.Is(err, ErrUnauthorized) {
				t.Fatalf("Parse error = %v, want ErrUnauthorized", err)
			}
		})
	}
}

func TestChannelsRejectMalformedPayload(t *testing.T) {
	const secret = "s"
	body := []byte(`{not json`)
	cases := []struct {
		name    string
		channel Channel
		header  string
	}{
		{name: "im", channel: &IMChannel{Secret: secret}, header: imSignatureHeader},
		{name: "github", channel: &GitHubChannel{Secret: secret}, header: githubSignatureHeader},
		{name: "email", channel: &EmailChannel{Secret: secret}, header: emailSignatureHeader},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := tc.channel.Parse(signedHeaders(tc.header, signMessage(secret, body)), body)
			if !errors.Is(err, ErrBadRequest) {
				t.Fatalf("Parse error = %v, want ErrBadRequest", err)
			}
		})
	}
}

func TestGitHubChannelParsesDeliveryAndMetadata(t *testing.T) {
	const secret = "gh-secret"
	body := []byte(`{"action":"opened","sender":{"login":"octocat"},"subject":"PR #7","body":"please review"}`)
	channel := &GitHubChannel{Secret: secret}

	headers := signedHeaders(githubSignatureHeader, "sha256="+signMessage(secret, body))
	headers.Set("X-GitHub-Event", "pull_request")
	headers.Set("X-GitHub-Delivery", "delivery-1")

	event, err := channel.Parse(headers, body)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if event.ID != "delivery-1" || event.SourceID != "delivery-1" {
		t.Fatalf("id/source = %q/%q, want the delivery id", event.ID, event.SourceID)
	}
	if event.Actor != "octocat" {
		t.Fatalf("actor = %q, want octocat", event.Actor)
	}
	if event.Metadata["github_event"] != "pull_request" {
		t.Fatalf("github_event = %q", event.Metadata["github_event"])
	}
	if event.Metadata["github_action"] != "opened" {
		t.Fatalf("github_action = %q", event.Metadata["github_action"])
	}
}

func TestGitHubChannelToleratesMissingFields(t *testing.T) {
	const secret = "gh-secret"
	// No sender, no action, no subject: GitHub sends different shapes per
	// event type and Parse must not fail on the absent ones.
	body := []byte(`{}`)
	channel := &GitHubChannel{Secret: secret}

	event, err := channel.Parse(signedHeaders(githubSignatureHeader, "sha256="+signMessage(secret, body)), body)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if event.Channel != "github" {
		t.Fatalf("channel = %q", event.Channel)
	}
	if event.ID == "" {
		t.Fatal("event id was not generated")
	}
}

func TestEmailChannelParsesMessageID(t *testing.T) {
	const secret = "mail-secret"
	body := []byte(`{"message_id":"<abc@example.com>","from":"dev@example.com","subject":"crash on boot","text":"stacktrace"}`)
	channel := &EmailChannel{Secret: secret}

	event, err := channel.Parse(signedHeaders(emailSignatureHeader, signMessage(secret, body)), body)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if event.ID != "<abc@example.com>" {
		t.Fatalf("id = %q", event.ID)
	}
	if event.Actor != "dev@example.com" {
		t.Fatalf("actor = %q", event.Actor)
	}
	if event.Subject != "crash on boot" || event.Body != "stacktrace" {
		t.Fatalf("subject/body = %q/%q", event.Subject, event.Body)
	}
}

func TestEmailChannelGeneratesUniqueIDPerDelivery(t *testing.T) {
	const secret = "mail-secret"
	body := []byte(`{"from":"dev@example.com","subject":"hi","text":"there"}`)
	channel := &EmailChannel{Secret: secret}

	event, err := channel.Parse(signedHeaders(emailSignatureHeader, signMessage(secret, body)), body)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if event.ID == "" {
		t.Fatal("a synthetic id must never be empty")
	}
	if strings.Contains(event.ID, "dev@example.com") {
		t.Fatalf("id %q is derived from the sender", event.ID)
	}
}

// TestSyntheticIDDeduplicatesImmediateRetry: a provider retry of an id-less
// delivery arrives within the same second, so it must map to the same key and
// be deduplicated. Two same-text messages sent at different times must remain
// distinct events — the bucket is deliberately coarse, not content-only.
func TestSyntheticIDDeduplicatesImmediateRetry(t *testing.T) {
	const secret = "im-secret"
	// Pin the clock: a synthetic id embeds the arrival second, and reading the
	// wall clock twice would fail whenever the test straddles a second boundary.
	pinned := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	channel := &IMChannel{Secret: secret, now: func() time.Time { return pinned }}
	body := []byte(`{"sender":"bob","title":"t","text":"same"}`)
	headers := signedHeaders(imSignatureHeader, signMessage(secret, body))

	first, err := channel.Parse(headers, body)
	if err != nil {
		t.Fatalf("Parse first: %v", err)
	}
	retry, err := channel.Parse(headers, body)
	if err != nil {
		t.Fatalf("Parse retry: %v", err)
	}
	if first.ID != retry.ID {
		t.Fatalf("immediate retry produced a new id (%q vs %q); it would run twice", first.ID, retry.ID)
	}
	// Different content is always a different delivery.
	other := []byte(`{"sender":"bob","title":"t","text":"different"}`)
	otherEvent, err := channel.Parse(signedHeaders(imSignatureHeader, signMessage(secret, other)), other)
	if err != nil {
		t.Fatalf("Parse other: %v", err)
	}
	if otherEvent.ID == first.ID {
		t.Fatal("different payloads collapsed into one id")
	}
}
