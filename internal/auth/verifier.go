// Package auth verifies bearer tokens. The service is a resource server: it
// never issues tokens, it only checks tokens signed with the shared secret.
package auth

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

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

// Claims are the verified token fields the service acts on. IssuedAt is the
// zero time when the token carries no iat: the field is optional on the wire
// but matters for user-level revocation.
type Claims struct {
	UserID    string
	IssuedAt  time.Time
	ExpiresAt time.Time
}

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
	claims, err := v.Verify(token)
	if err != nil {
		return "", err
	}
	return claims.UserID, nil
}

// Verify checks the signature, algorithm, exp and sub, and returns the fields
// the middleware needs. Every failure is ErrInvalidToken so callers cannot tell
// a bad signature from an expired token.
func (v *Verifier) Verify(token string) (Claims, error) {
	claims := jwt.MapClaims{}
	_, err := jwt.ParseWithClaims(strings.TrimSpace(token), claims, func(*jwt.Token) (any, error) {
		return v.secret, nil
	},
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithExpirationRequired(),
	)
	if err != nil {
		return Claims{}, ErrInvalidToken
	}
	sub, _ := claims["sub"].(string)
	sub = strings.TrimSpace(sub)
	if sub == "" || len(sub) > maxUserIDLength {
		return Claims{}, ErrInvalidToken
	}
	return Claims{
		UserID:    sub,
		IssuedAt:  numericDateClaim(claims, "iat"),
		ExpiresAt: numericDateClaim(claims, "exp"),
	}, nil
}

// numericDateClaim reads a NumericDate claim. A missing or malformed value is
// the zero time: iat is optional, and exp has already been enforced by the
// parser.
func numericDateClaim(claims jwt.MapClaims, key string) time.Time {
	seconds, ok := claims[key].(float64)
	if !ok || seconds <= 0 {
		return time.Time{}
	}
	return time.Unix(int64(seconds), 0).UTC()
}

// HashToken is the blacklist key for a token: the lowercase hex SHA-256 of the
// token without surrounding whitespace. Only this hash is stored, so the
// database never holds a usable credential.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(token)))
	return hex.EncodeToString(sum[:])
}
