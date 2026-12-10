// Package auth verifies bearer tokens. The service is a resource server: it
// never issues tokens, it only checks tokens signed with the shared secret.
package auth

import (
	"errors"
	"fmt"
	"strings"

	"github.com/golang-jwt/jwt/v5"
)

const (
	// MinSecretBytes is the smallest HS256 secret accepted. A shorter key is
	// cheap to brute-force offline, so a misconfigured deployment fails fast.
	MinSecretBytes = 32
	// maxUserIDLength bounds the identity copied into session and telemetry rows.
	maxUserIDLength = 256
)

// ErrInvalidToken is returned for every verification failure. Callers must not
// distinguish the reasons on the wire.
var ErrInvalidToken = errors.New("invalid token")

// Verifier checks HS256 tokens signed with the configured secret.
type Verifier struct {
	secret []byte
}

// NewVerifier builds a verifier. The secret is the shared HS256 key; tokens
// are minted outside this service (an IdP or scripts/jwt.sh).
func NewVerifier(secret string) (*Verifier, error) {
	if len(secret) < MinSecretBytes {
		return nil, fmt.Errorf("auth jwt secret must be at least %d bytes", MinSecretBytes)
	}
	return &Verifier{secret: []byte(secret)}, nil
}

// UserID verifies the token and returns its subject as the request identity.
// Only HS256 is accepted; exp is required and sub must be non-empty.
func (v *Verifier) UserID(token string) (string, error) {
	claims := jwt.MapClaims{}
	_, err := jwt.ParseWithClaims(strings.TrimSpace(token), claims, func(*jwt.Token) (any, error) {
		return v.secret, nil
	},
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithExpirationRequired(),
	)
	if err != nil {
		return "", ErrInvalidToken
	}
	sub, _ := claims["sub"].(string)
	sub = strings.TrimSpace(sub)
	if sub == "" || len(sub) > maxUserIDLength {
		return "", ErrInvalidToken
	}
	return sub, nil
}
