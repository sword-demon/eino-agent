package auth

import (
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// testSecret is a throwaway fixture; real deployments inject AUTH_JWT_SECRET.
const testSecret = "test-secret-0123456789-abcdefghij" // 33 bytes

func signToken(t *testing.T, secret string, method jwt.SigningMethod, claims jwt.MapClaims) string {
	t.Helper()
	token := jwt.NewWithClaims(method, claims)
	var (
		signed string
		err    error
	)
	if method == jwt.SigningMethodNone {
		signed, err = token.SignedString(jwt.UnsafeAllowNoneSignatureType)
	} else {
		signed, err = token.SignedString([]byte(secret))
	}
	if err != nil {
		t.Fatalf("sign token: %v", err)
	}
	return signed
}

func validClaims() jwt.MapClaims {
	return jwt.MapClaims{
		"sub": "user-a",
		"iat": time.Now().Unix(),
		"exp": time.Now().Add(time.Hour).Unix(),
	}
}

func TestUserIDAcceptsValidToken(t *testing.T) {
	verifier, err := NewVerifier(testSecret)
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}
	claims := validClaims()
	claims["sub"] = " user-a "
	got, err := verifier.UserID(signToken(t, testSecret, jwt.SigningMethodHS256, claims))
	if err != nil {
		t.Fatalf("UserID: %v", err)
	}
	if got != "user-a" {
		t.Fatalf("user id = %q, want user-a", got)
	}
}

func TestUserIDRejectsBadTokens(t *testing.T) {
	verifier, err := NewVerifier(testSecret)
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}

	expired := validClaims()
	expired["exp"] = time.Now().Add(-time.Minute).Unix()
	noExp := validClaims()
	delete(noExp, "exp")
	noSub := validClaims()
	delete(noSub, "sub")
	blankSub := validClaims()
	blankSub["sub"] = "   "
	longSub := validClaims()
	longSub["sub"] = strings.Repeat("x", 257)

	cases := []struct {
		name  string
		token string
	}{
		{"wrong secret", signToken(t, "ffffffffffffffffffffffffffffffff", jwt.SigningMethodHS256, validClaims())},
		{"expired", signToken(t, testSecret, jwt.SigningMethodHS256, expired)},
		{"missing exp", signToken(t, testSecret, jwt.SigningMethodHS256, noExp)},
		{"missing sub", signToken(t, testSecret, jwt.SigningMethodHS256, noSub)},
		{"blank sub", signToken(t, testSecret, jwt.SigningMethodHS256, blankSub)},
		{"long sub", signToken(t, testSecret, jwt.SigningMethodHS256, longSub)},
		{"alg none", signToken(t, testSecret, jwt.SigningMethodNone, validClaims())},
		{"alg HS384", signToken(t, testSecret, jwt.SigningMethodHS384, validClaims())},
		{"not a jwt", "not-a-jwt"},
		{"empty", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := verifier.UserID(tc.token); err == nil {
				t.Fatalf("UserID(%q) = %q, want error", tc.name, got)
			}
		})
	}
}

func TestNewVerifierRequiresLongSecret(t *testing.T) {
	if _, err := NewVerifier(strings.Repeat("k", 31)); err == nil {
		t.Fatal("NewVerifier accepted a 31-byte secret")
	}
	if _, err := NewVerifier(""); err == nil {
		t.Fatal("NewVerifier accepted an empty secret")
	}
}
