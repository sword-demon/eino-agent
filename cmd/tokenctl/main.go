// Command tokenctl manages token revocations in the service's SQLite database.
// It is the only writer of the revocation tables: the server just reads them.
//
//	tokenctl revoke-token <token> [--expires RFC3339]
//	tokenctl revoke-user <sub> [--at RFC3339]
//	tokenctl list
//	tokenctl prune
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"eino-agent/internal/auth"
	"eino-agent/internal/config"
	"eino-agent/internal/store"
)

const usage = `usage: tokenctl <revoke-token|revoke-user|list|prune> [args]

  revoke-token <token> [--expires RFC3339]  blacklist one token; the expiry defaults to the token's exp claim
  revoke-user <sub> [--at RFC3339]          deny every token of a user issued before --at (default: now)
  list                                      show the current revocations
  prune                                     delete blacklist rows whose token already expired
`

// usageError marks a bad invocation: exit code 2, as opposed to a runtime
// failure (exit code 1).
type usageError struct{ err error }

func (e *usageError) Error() string { return e.err.Error() }

func (e *usageError) Unwrap() error { return e.err }

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "tokenctl: %v\n", err)
		os.Exit(exitCode(err))
	}
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var badUsage *usageError
	if errors.As(err, &badUsage) {
		return 2
	}
	return 1
}

// run validates the invocation, then opens the database and executes it. The
// argument parsing happens before any configuration is loaded: a missing or
// malformed argument is a usage error even on a host that has no model key.
func run(args []string, out, errOut io.Writer) error {
	if len(args) == 0 {
		fmt.Fprint(errOut, usage)
		return &usageError{errors.New("a subcommand is required")}
	}
	action, err := parseAction(args[0], args[1:])
	if err != nil {
		var badUsage *usageError
		if errors.As(err, &badUsage) {
			fmt.Fprint(errOut, usage)
		}
		return err
	}

	// LoadStorage shares the server's config resolution but skips the runtime
	// validation, so revoking a token does not require a model key.
	cfg, err := config.LoadStorage()
	if err != nil {
		return err
	}
	st, err := store.Open(cfg.SQLite.Path, cfg.SQLite.BusyTimeout)
	if err != nil {
		return err
	}
	defer func() {
		if err := st.Close(); err != nil {
			fmt.Fprintf(errOut, "tokenctl: close store: %v\n", err)
		}
	}()

	return action(&command{store: st, out: out, errOut: errOut, now: time.Now})
}

// parseAction validates one subcommand's arguments and returns the work to run
// once the store is open.
func parseAction(name string, args []string) (func(*command) error, error) {
	switch name {
	case "revoke-token":
		input, err := parseRevokeTokenArgs(args)
		if err != nil {
			return nil, err
		}
		return func(c *command) error { return c.revokeToken(input) }, nil
	case "revoke-user":
		input, err := parseRevokeUserArgs(args)
		if err != nil {
			return nil, err
		}
		return func(c *command) error { return c.revokeUser(input) }, nil
	case "list":
		if len(args) != 0 {
			return nil, &usageError{errors.New("list takes no arguments")}
		}
		return func(c *command) error { return c.list() }, nil
	case "prune":
		if len(args) != 0 {
			return nil, &usageError{errors.New("prune takes no arguments")}
		}
		return func(c *command) error { return c.pruneCmd() }, nil
	default:
		return nil, &usageError{fmt.Errorf("unknown subcommand %q", name)}
	}
}

// revokeTokenInput is a validated revoke-token invocation.
type revokeTokenInput struct {
	token string
	// expires is the raw --expires value; empty means "use the token's exp".
	expires string
}

// revokeUserInput is a validated revoke-user invocation.
type revokeUserInput struct {
	userID string
	// at is the raw --at value; empty means "now".
	at string
}

func parseRevokeTokenArgs(args []string) (revokeTokenInput, error) {
	positional, flags, err := parseArgs(args, "expires")
	if err != nil {
		return revokeTokenInput{}, &usageError{err}
	}
	if len(positional) != 1 {
		return revokeTokenInput{}, &usageError{errors.New("revoke-token requires exactly one token")}
	}
	return revokeTokenInput{token: positional[0], expires: flags["expires"]}, nil
}

func parseRevokeUserArgs(args []string) (revokeUserInput, error) {
	positional, flags, err := parseArgs(args, "at")
	if err != nil {
		return revokeUserInput{}, &usageError{err}
	}
	if len(positional) != 1 {
		return revokeUserInput{}, &usageError{errors.New("revoke-user requires exactly one user id")}
	}
	userID := strings.TrimSpace(positional[0])
	if userID == "" {
		return revokeUserInput{}, &usageError{errors.New("revoke-user requires a non-empty user id")}
	}
	return revokeUserInput{userID: userID, at: flags["at"]}, nil
}

// parseArgs splits a subcommand's arguments into positional values and the
// known flags. The standard flag package stops parsing at the first positional
// argument, which would leave `revoke-token <token> --expires ...` with the
// flag inside Args(); operators write flags on both sides, so both work here.
// Both "--flag value" and "--flag=value" are accepted.
func parseArgs(args []string, known ...string) (positional []string, flags map[string]string, err error) {
	allowed := make(map[string]bool, len(known))
	for _, name := range known {
		allowed[name] = true
	}
	flags = make(map[string]string, len(known))
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !strings.HasPrefix(arg, "--") {
			positional = append(positional, arg)
			continue
		}
		name, value, hasValue := strings.Cut(strings.TrimPrefix(arg, "--"), "=")
		if !allowed[name] {
			return nil, nil, fmt.Errorf("unknown flag --%s", name)
		}
		if !hasValue {
			if i+1 >= len(args) {
				return nil, nil, fmt.Errorf("--%s requires a value", name)
			}
			i++
			value = args[i]
		}
		flags[name] = value
	}
	return positional, flags, nil
}

// command carries everything the subcommands need, so each one is testable
// against a temporary database without touching config or the process clock.
type command struct {
	store  *store.Store
	out    io.Writer
	errOut io.Writer
	now    func() time.Time
}

func (c *command) revokeToken(input revokeTokenInput) error {
	claims, err := unverifiedClaims(input.token)
	if err != nil {
		return &usageError{fmt.Errorf("read token: %w", err)}
	}
	now := c.now().UTC()
	expiresAt, err := resolveExpiry(input.expires, claims)
	if err != nil {
		return &usageError{err}
	}
	// An expiry that has already passed would be pruned away by the write's own
	// prune, so the command would report success and revoke nothing.
	if !expiresAt.After(now) {
		if input.expires != "" {
			return &usageError{errors.New("--expires must be in the future")}
		}
		return &usageError{errors.New("token already expired; pass a future --expires")}
	}
	userID := claimsUserID(claims)

	hash := auth.HashToken(input.token)
	if err := c.store.RevokeToken(context.Background(), hash, userID, expiresAt, now); err != nil {
		return err
	}
	owner := "unknown user"
	if userID != "" {
		owner = userID
	}
	fmt.Fprintf(c.out, "revoked token %s (%s), expires %s\n",
		shortHash(hash), owner, expiresAt.Format(time.RFC3339))
	return c.prune(now)
}

func (c *command) revokeUser(input revokeUserInput) error {
	now := c.now().UTC()
	cutoff := now.Truncate(time.Second)
	if input.at != "" {
		parsed, err := time.Parse(time.RFC3339, input.at)
		if err != nil {
			return &usageError{fmt.Errorf("--at: %w", err)}
		}
		cutoff = parsed.UTC().Truncate(time.Second)
	}

	if err := c.store.RevokeUserBefore(context.Background(), input.userID, cutoff, now); err != nil {
		return err
	}
	fmt.Fprintf(c.out, "revoked tokens of %q issued before %s\n", input.userID, cutoff.Format(time.RFC3339))
	return c.prune(now)
}

func (c *command) list() error {
	tokens, users, err := c.store.ListRevocations(context.Background())
	if err != nil {
		return err
	}
	if len(tokens) == 0 && len(users) == 0 {
		fmt.Fprintln(c.out, "no revocations")
		return nil
	}
	if len(tokens) > 0 {
		fmt.Fprintln(c.out, "revoked tokens:")
		for _, token := range tokens {
			fmt.Fprintf(c.out, "  %s  user=%s  expires=%s  revoked=%s\n",
				shortHash(token.TokenHash),
				valueOrDash(token.UserID),
				token.ExpiresAt.UTC().Format(time.RFC3339),
				token.RevokedAt.UTC().Format(time.RFC3339))
		}
	}
	if len(users) > 0 {
		fmt.Fprintln(c.out, "user cutoffs:")
		for _, user := range users {
			fmt.Fprintf(c.out, "  %s  before=%s  revoked=%s\n",
				user.UserID,
				user.RevokedBefore.UTC().Format(time.RFC3339),
				user.RevokedAt.UTC().Format(time.RFC3339))
		}
	}
	return nil
}

func (c *command) pruneCmd() error {
	pruned, err := c.store.PruneRevocations(context.Background(), c.now().UTC())
	if err != nil {
		return err
	}
	fmt.Fprintf(c.out, "pruned %d expired token revocation(s)\n", pruned)
	return nil
}

// prune drops expired blacklist rows after a write (D8). The CLI is the only
// writer, so this is the whole maintenance story apart from the server's
// startup sweep.
func (c *command) prune(now time.Time) error {
	if _, err := c.store.PruneRevocations(context.Background(), now); err != nil {
		return err
	}
	return nil
}

// unverifiedClaims reads the token payload without checking the signature.
// Revocation is keyed by the token hash, so sub and exp are metadata here,
// never proof of anything.
func unverifiedClaims(token string) (jwt.MapClaims, error) {
	claims := jwt.MapClaims{}
	parser := jwt.NewParser(jwt.WithoutClaimsValidation())
	if _, _, err := parser.ParseUnverified(strings.TrimSpace(token), claims); err != nil {
		return nil, err
	}
	return claims, nil
}

// resolveExpiry prefers --expires and otherwise takes the token's own exp. The
// expiry only decides when the row may be pruned, so an unverified value is
// safe; a missing one is not, because the row would be pruned immediately.
func resolveExpiry(flagValue string, claims jwt.MapClaims) (time.Time, error) {
	if flagValue != "" {
		parsed, err := time.Parse(time.RFC3339, flagValue)
		if err != nil {
			return time.Time{}, fmt.Errorf("--expires: %w", err)
		}
		return parsed.UTC(), nil
	}
	if exp, err := claims.GetExpirationTime(); err == nil && exp != nil {
		return exp.Time.UTC(), nil
	}
	return time.Time{}, errors.New("token has no exp claim; pass --expires")
}

func claimsUserID(claims jwt.MapClaims) string {
	sub, _ := claims.GetSubject()
	return strings.TrimSpace(sub)
}

func shortHash(hash string) string {
	if len(hash) <= 12 {
		return hash
	}
	return hash[:12]
}

func valueOrDash(value string) string {
	if value == "" {
		return "-"
	}
	return value
}
