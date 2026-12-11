package router

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// Signature headers. Each channel uses its own so one leaked secret cannot be
// replayed against another channel.
const (
	imSignatureHeader     = "X-IM-Signature"
	githubSignatureHeader = "X-Hub-Signature-256"
	emailSignatureHeader  = "X-Email-Signature"
)

// verifyHMAC checks an HMAC-SHA256 hex signature over the raw body.
//
// The failure modes are ordered on purpose: a channel with no secret configured
// rejects every request. Accepting an unsigned delivery because the secret is
// missing would turn a configuration mistake into an open endpoint.
func verifyHMAC(secret string, body []byte, provided string) error {
	if strings.TrimSpace(secret) == "" {
		return fmt.Errorf("%w: channel secret is not configured", ErrUnauthorized)
	}
	signature := strings.TrimSpace(provided)
	if signature == "" {
		return fmt.Errorf("%w: signature header is missing", ErrUnauthorized)
	}
	// GitHub sends "sha256=<hex>"; the other channels send the bare digest.
	signature = strings.TrimSpace(strings.TrimPrefix(strings.ToLower(signature), "sha256="))
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	expected := hex.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(expected), []byte(signature)) {
		return fmt.Errorf("%w: signature mismatch", ErrUnauthorized)
	}
	return nil
}

// finalize fills in an id when the payload carried none and defaults the
// arrival time.
//
// A synthetic id hashes the payload together with the arrival second. It must
// not be derived from the sender: one sender raises many unrelated events, so a
// sender-derived key would make every later delivery look like a redelivery and
// silently drop real work.
//
// The arrival second is part of the key on purpose. Without it, two genuinely
// identical messages would collapse into one; with the full instant, a provider
// retry would spawn a second task. Bucketing to the second keeps an immediate
// retry deduplicated while a same-text message sent later stays a distinct
// event. A retry slower than that duplicates work — never loses it.
func finalize(ev ChannelEvent, received time.Time, body []byte) ChannelEvent {
	if ev.ID == "" {
		sum := sha256.Sum256(body)
		ev.ID = fmt.Sprintf("%s-%s-%d", ev.Channel, hex.EncodeToString(sum[:8]), received.Unix())
		if ev.Metadata == nil {
			ev.Metadata = map[string]string{}
		}
		ev.Metadata["dedupe"] = "synthetic"
	}
	ev.ReceivedAt = received.UTC()
	if ev.Metadata == nil {
		ev.Metadata = map[string]string{}
	}
	return ev
}

// channelNow resolves a channel's clock, defaulting to wall time. A synthetic
// id embeds the arrival second, so tests pin the clock to keep the value
// deterministic instead of racing a second boundary.
func channelNow(now func() time.Time) time.Time {
	if now != nil {
		return now()
	}
	return time.Now()
}

// IMChannel accepts chat-platform webhooks signed with a shared secret.
// Payload: {"id","sender","title","text"}.
type IMChannel struct {
	Secret string
	now    func() time.Time
}

// Name implements Channel.
func (c *IMChannel) Name() string { return "im" }

// Parse implements Channel.
func (c *IMChannel) Parse(headers http.Header, body []byte) (ChannelEvent, error) {
	if err := verifyHMAC(c.Secret, body, headers.Get(imSignatureHeader)); err != nil {
		return ChannelEvent{}, err
	}
	var payload struct {
		ID     string `json:"id"`
		Sender string `json:"sender"`
		Title  string `json:"title"`
		Text   string `json:"text"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return ChannelEvent{}, fmt.Errorf("%w: decode im payload: %v", ErrBadRequest, err)
	}
	ev := ChannelEvent{
		ID:       strings.TrimSpace(payload.ID),
		Channel:  c.Name(),
		SourceID: strings.TrimSpace(payload.Sender),
		Actor:    strings.TrimSpace(payload.Sender),
		Subject:  strings.TrimSpace(payload.Title),
		Body:     payload.Text,
	}
	return finalize(ev, channelNow(c.now), body), nil
}

// GitHubChannel accepts GitHub webhooks signed with the repository secret.
// Payload is parsed leniently: GitHub sends a different body per event type and
// the router only needs the fields every event shares.
type GitHubChannel struct {
	Secret string
	now    func() time.Time
}

// Name implements Channel.
func (c *GitHubChannel) Name() string { return "github" }

// Parse implements Channel.
func (c *GitHubChannel) Parse(headers http.Header, body []byte) (ChannelEvent, error) {
	if err := verifyHMAC(c.Secret, body, headers.Get(githubSignatureHeader)); err != nil {
		return ChannelEvent{}, err
	}
	var payload struct {
		Action string `json:"action"`
		Sender struct {
			Login string `json:"login"`
		} `json:"sender"`
		Subject string `json:"subject"`
		Body    string `json:"body"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return ChannelEvent{}, fmt.Errorf("%w: decode github payload: %v", ErrBadRequest, err)
	}
	// X-GitHub-Delivery is GitHub's per-delivery id: the only stable dedupe key
	// across redeliveries.
	delivery := strings.TrimSpace(headers.Get("X-GitHub-Delivery"))
	event := strings.TrimSpace(headers.Get("X-GitHub-Event"))
	sourceID := delivery
	if sourceID == "" {
		sourceID = strings.TrimSpace(payload.Sender.Login)
	}
	ev := ChannelEvent{
		ID:       delivery,
		Channel:  c.Name(),
		SourceID: sourceID,
		Actor:    strings.TrimSpace(payload.Sender.Login),
		Subject:  strings.TrimSpace(payload.Subject),
		Body:     payload.Body,
		Metadata: map[string]string{},
	}
	if event != "" {
		ev.Metadata["github_event"] = event
	}
	if action := strings.TrimSpace(payload.Action); action != "" {
		ev.Metadata["github_action"] = action
	}
	return finalize(ev, channelNow(c.now), body), nil
}

// EmailChannel accepts inbound mail webhooks signed with a shared secret.
// Payload: {"message_id","from","subject","text"}.
type EmailChannel struct {
	Secret string
	now    func() time.Time
}

// Name implements Channel.
func (c *EmailChannel) Name() string { return "email" }

// Parse implements Channel.
func (c *EmailChannel) Parse(headers http.Header, body []byte) (ChannelEvent, error) {
	if err := verifyHMAC(c.Secret, body, headers.Get(emailSignatureHeader)); err != nil {
		return ChannelEvent{}, err
	}
	var payload struct {
		MessageID string `json:"message_id"`
		From      string `json:"from"`
		Subject   string `json:"subject"`
		Text      string `json:"text"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return ChannelEvent{}, fmt.Errorf("%w: decode email payload: %v", ErrBadRequest, err)
	}
	messageID := strings.TrimSpace(payload.MessageID)
	sourceID := messageID
	if sourceID == "" {
		sourceID = strings.TrimSpace(payload.From)
	}
	ev := ChannelEvent{
		ID:       messageID,
		Channel:  c.Name(),
		SourceID: sourceID,
		Actor:    strings.TrimSpace(payload.From),
		Subject:  strings.TrimSpace(payload.Subject),
		Body:     payload.Text,
	}
	return finalize(ev, channelNow(c.now), body), nil
}
