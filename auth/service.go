// Package auth authenticates web users with single-use magic links and bearer sessions.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	mathrand "math/rand/v2"
	"net/mail"
	"strings"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

const (
	magicLinkLifetime = 15 * time.Minute
	sessionLifetime   = 30 * 24 * time.Hour
)

// pruneOneIn is the inverse of the probability that a RequestMagicLink or VerifyMagicLink call
// prunes expired rows.
//
// Pruning takes the database write lock (the pool has a single connection), and both calls are
// reachable with arbitrary input (junk tokens, repeated requests), so pruning on every call would
// let a flood of requests force an extra write per request. Running it on roughly 1 in pruneOneIn
// calls cuts that cost by the same factor. Table growth is bounded only in expectation, not in the
// worst case: stale rows are removed after about pruneOneIn calls on average, but any given call
// is independent, so for a low-traffic household a stale row can linger for a long time. That is
// harmless, because such rows are already unusable (expired or used) and are rejected by the
// lookups regardless of whether they have been deleted.
const pruneOneIn = 32

// shouldPrune decides whether this call prunes. It is a variable so tests can make it deterministic.
var shouldPrune = func() bool { return mathrand.IntN(pruneOneIn) == 0 }

var (
	// ErrInvalidInput identifies malformed input that callers can safely report.
	ErrInvalidInput = errors.New("invalid auth input")
	// ErrIdentityNotFound identifies an email that is not linked to a member.
	ErrIdentityNotFound = errors.New("web identity not found")
	// ErrMemberNotFound identifies a member that does not belong to the given household.
	ErrMemberNotFound = errors.New("auth member not found")
	// ErrEmailAlreadyLinked identifies an email that is already linked to a member.
	ErrEmailAlreadyLinked = errors.New("email already linked")
	// ErrMemberAlreadyLinked identifies a member that already has a different email linked.
	ErrMemberAlreadyLinked = errors.New("member already has a linked email")
	// ErrInvalidMagicLink identifies an unknown, expired, or already-used magic link.
	ErrInvalidMagicLink = errors.New("invalid magic link")
	// ErrInvalidSession identifies an unknown or expired web session.
	ErrInvalidSession = errors.New("invalid web session")
	// ErrInternal identifies an auth storage or token-generation failure.
	ErrInternal = errors.New("auth internal error")
)

// Service provides web authentication operations backed by a database.
type Service struct {
	database *sql.DB
}

// Session is a newly issued bearer session.
type Session struct {
	Token     string
	ExpiresAt time.Time
}

// Principal identifies the household member authenticated by a session.
type Principal struct {
	HouseholdID string
	MemberID    string
}

// NewService creates an authentication service backed by database.
func NewService(database *sql.DB) *Service {
	return &Service{database: database}
}

// LinkEmail associates one normalized email address with a household member.
func (s *Service) LinkEmail(ctx context.Context, householdID, memberID, email string) error {
	email, err := normalizeEmail(email)
	if err != nil {
		return err
	}
	if strings.TrimSpace(householdID) == "" || strings.TrimSpace(memberID) == "" {
		return fmt.Errorf("%w: household and member are required", ErrInvalidInput)
	}

	result, err := s.database.ExecContext(ctx, `
		INSERT INTO web_identity (email, member_id)
		SELECT ?, id FROM member WHERE household_id = ? AND id = ?
	`, email, householdID, memberID)
	if err != nil {
		if isConstraintViolation(err) {
			return s.classifyLinkConflict(ctx, memberID, email, err)
		}
		return fmt.Errorf("%w: link email: %v", ErrInternal, err)
	}
	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("%w: inspect email link: %v", ErrInternal, err)
	}
	if rowsAffected == 0 {
		return fmt.Errorf("%w: %q", ErrMemberNotFound, memberID)
	}
	return nil
}

// RequestMagicLink creates a short-lived bearer token for the member linked to email. The caller
// is responsible for delivering the returned token to that email address.
func (s *Service) RequestMagicLink(ctx context.Context, email string) (string, error) {
	email, err := normalizeEmail(email)
	if err != nil {
		return "", err
	}
	token, tokenHash, err := newToken()
	if err != nil {
		return "", fmt.Errorf("%w: create magic-link token: %v", ErrInternal, err)
	}
	now := time.Now().UTC()
	s.maybePruneExpired(ctx, now)
	result, err := s.database.ExecContext(ctx, `
		INSERT INTO magic_link (token_hash, member_id, created_at, expires_at)
		SELECT ?, member_id, ?, ? FROM web_identity WHERE email = ?
	`, tokenHash, now.Unix(), now.Add(magicLinkLifetime).Unix(), email)
	if err != nil {
		return "", fmt.Errorf("%w: create magic link: %v", ErrInternal, err)
	}
	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return "", fmt.Errorf("%w: inspect magic-link creation: %v", ErrInternal, err)
	}
	if rowsAffected == 0 {
		return "", fmt.Errorf("%w: %q", ErrIdentityNotFound, email)
	}
	return token, nil
}

// VerifyMagicLink atomically consumes a magic link and returns a new authenticated session.
func (s *Service) VerifyMagicLink(ctx context.Context, token string) (Session, error) {
	if token == "" {
		return Session{}, ErrInvalidMagicLink
	}
	sessionToken, sessionHash, err := newToken()
	if err != nil {
		return Session{}, fmt.Errorf("%w: create session token: %v", ErrInternal, err)
	}
	now := time.Now().UTC()
	expiresAt := time.Unix(now.Add(sessionLifetime).Unix(), 0).UTC()

	s.maybePruneExpired(ctx, now)

	tx, err := s.database.BeginTx(ctx, nil)
	if err != nil {
		return Session{}, fmt.Errorf("%w: begin verification: %v", ErrInternal, err)
	}
	defer tx.Rollback()

	var memberID string
	err = tx.QueryRowContext(ctx, `
		UPDATE magic_link
		SET used_at = ?
		WHERE token_hash = ? AND used_at IS NULL AND created_at <= ? AND expires_at > ?
		RETURNING member_id
	`, now.Unix(), hashToken(token), now.Unix(), now.Unix()).Scan(&memberID)
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, ErrInvalidMagicLink
	}
	if err != nil {
		return Session{}, fmt.Errorf("%w: consume magic link: %v", ErrInternal, err)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO web_session (token_hash, member_id, created_at, expires_at)
		VALUES (?, ?, ?, ?)
	`, sessionHash, memberID, now.Unix(), expiresAt.Unix()); err != nil {
		return Session{}, fmt.Errorf("%w: create session: %v", ErrInternal, err)
	}
	if err := tx.Commit(); err != nil {
		return Session{}, fmt.Errorf("%w: commit verification: %v", ErrInternal, err)
	}

	return Session{Token: sessionToken, ExpiresAt: expiresAt}, nil
}

// maybePruneExpired prunes on a sample of calls (see pruneOneIn). Pruning is housekeeping, so a
// failure must not fail an otherwise valid request or login (or turn the correct
// ErrInvalidMagicLink into ErrInternal); it is logged and ignored.
func (s *Service) maybePruneExpired(ctx context.Context, now time.Time) {
	if !shouldPrune() {
		return
	}
	if err := s.pruneExpired(ctx, now); err != nil {
		// A cancelled context also fails the caller's next database call, which reports the real
		// outcome, so don't log the same cancellation twice.
		if ctx.Err() == nil {
			log.Printf("auth: %v", err)
		}
	}
}

// The prune statements, each shaped so an index can serve it (tests plan these exact strings).
// SQLite cannot serve "used_at IS NOT NULL OR expires_at <= ?" with single-column indexes, so
// magic links are pruned with two statements: expired links use magic_link_expires_at and used
// links use the partial index magic_link_used.
const (
	pruneExpiredLinksSQL = `DELETE FROM magic_link WHERE expires_at <= ?`
	pruneUsedLinksSQL    = `DELETE FROM magic_link WHERE used_at IS NOT NULL`
	pruneSessionsSQL     = `DELETE FROM web_session WHERE expires_at <= ?`
)

// pruneExpired deletes magic links that were used or have expired and sessions that have
// expired, so those tables do not grow without bound. It runs opportunistically on a sample of
// requests and verifications (see pruneOneIn); callers treat its failure as non-fatal. Each
// statement is attempted independently: a failure on one does not skip the others, and all
// failures are returned joined.
func (s *Service) pruneExpired(ctx context.Context, now time.Time) error {
	var errs []error
	if _, err := s.database.ExecContext(ctx, pruneExpiredLinksSQL, now.Unix()); err != nil {
		errs = append(errs, fmt.Errorf("prune magic links (expired): %w", err))
	}
	if _, err := s.database.ExecContext(ctx, pruneUsedLinksSQL); err != nil {
		errs = append(errs, fmt.Errorf("prune magic links (used): %w", err))
	}
	if _, err := s.database.ExecContext(ctx, pruneSessionsSQL, now.Unix()); err != nil {
		errs = append(errs, fmt.Errorf("prune sessions: %w", err))
	}
	return errors.Join(errs...)
}

// ResolveSession returns the household and member authenticated by an unexpired session token.
func (s *Service) ResolveSession(ctx context.Context, token string) (Principal, error) {
	if token == "" {
		return Principal{}, ErrInvalidSession
	}
	var principal Principal
	err := s.database.QueryRowContext(ctx, `
		SELECT member.household_id, member.id
		FROM web_session
		JOIN member ON member.id = web_session.member_id
		WHERE web_session.token_hash = ? AND web_session.expires_at > ?
	`, hashToken(token), time.Now().UTC().Unix()).Scan(&principal.HouseholdID, &principal.MemberID)
	if errors.Is(err, sql.ErrNoRows) {
		return Principal{}, ErrInvalidSession
	}
	if err != nil {
		return Principal{}, fmt.Errorf("%w: resolve session: %v", ErrInternal, err)
	}
	return principal, nil
}

// RevokeSession deletes the web session identified by token, if it exists.
func (s *Service) RevokeSession(ctx context.Context, token string) error {
	if token == "" {
		return nil
	}
	if _, err := s.database.ExecContext(ctx, `
		DELETE FROM web_session WHERE token_hash = ?
	`, hashToken(token)); err != nil {
		return fmt.Errorf("%w: revoke session: %v", ErrInternal, err)
	}
	return nil
}

// isConstraintViolation reports whether err is any SQLite constraint failure (primary key, unique,
// check, ...). The primary result code is the low byte of the extended code.
func isConstraintViolation(err error) bool {
	var sqliteErr *sqlite.Error
	return errors.As(err, &sqliteErr) && sqliteErr.Code()&0xff == sqlite3.SQLITE_CONSTRAINT
}

// classifyLinkConflict explains a constraint failure from LinkEmail by looking at the stored link
// rather than parsing driver messages, so it keeps working if the schema's constraints change.
// SQLite reports only one violated constraint, so re-linking an existing pair surfaces as a
// conflict on whichever constraint it checks first. Linking the same email to the same member
// again is idempotent and succeeds.
func (s *Service) classifyLinkConflict(ctx context.Context, memberID, email string, cause error) error {
	var linkedMember string
	err := s.database.QueryRowContext(ctx,
		`SELECT member_id FROM web_identity WHERE email = ?`, email).Scan(&linkedMember)
	switch {
	case err == nil && linkedMember == memberID:
		return nil
	case err == nil:
		return fmt.Errorf("%w: %q", ErrEmailAlreadyLinked, email)
	case !errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf("%w: inspect email link: %v", ErrInternal, err)
	}

	var linkedEmail string
	err = s.database.QueryRowContext(ctx,
		`SELECT email FROM web_identity WHERE member_id = ?`, memberID).Scan(&linkedEmail)
	switch {
	case err == nil:
		return fmt.Errorf("%w: member %q is linked to a different email", ErrMemberAlreadyLinked, memberID)
	case !errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf("%w: inspect member link: %v", ErrInternal, err)
	}
	// A constraint failed but neither link conflicts (for example a CHECK); that is a real failure.
	return fmt.Errorf("%w: link email: %v", ErrInternal, cause)
}

// NormalizeEmail validates and normalizes an email address for web identity matching.
func NormalizeEmail(value string) (string, error) {
	return normalizeEmail(value)
}

func normalizeEmail(value string) (string, error) {
	value = strings.TrimSpace(value)
	address, err := mail.ParseAddress(value)
	if err != nil || !strings.EqualFold(address.Address, value) {
		return "", fmt.Errorf("%w: valid email is required", ErrInvalidInput)
	}
	return strings.ToLower(address.Address), nil
}

func newToken() (string, []byte, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", nil, err
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	return token, hashToken(token), nil
}

func hashToken(token string) []byte {
	hash := sha256.Sum256([]byte(token))
	return hash[:]
}
