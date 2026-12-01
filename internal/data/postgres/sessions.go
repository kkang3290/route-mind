package postgres

import (
	"context"
	"crypto/subtle"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	cp "github.com/kkang3290/route-mind/internal/controlplane"
	"github.com/kkang3290/route-mind/pkg/llm"
)

func sessionCSRF(token, epoch string) string {
	return cp.Digest("route-mind/csrf/v1:" + token + ":" + epoch)
}
func (m *Managed) CreateSession(parent context.Context, epoch string, lifetime, idle time.Duration) (string, cp.Session, error) {
	if !hashPattern.MatchString(epoch) || lifetime < 5*time.Minute || lifetime > 24*time.Hour || idle < time.Minute || idle > lifetime {
		return "", cp.Session{}, llm.Invalid("invalid admin session policy")
	}
	token := llm.NewAttemptID() + llm.NewAttemptID()
	s := cp.Session{ID: cp.NewID("session"), CSRFToken: sessionCSRF(token, epoch)}
	e := m.tx(parent, func(ctx context.Context, tx pgx.Tx) error {
		if e := tx.QueryRow(ctx, "INSERT INTO "+m.table("gateway_sessions")+" (id,digest,csrf_digest,credential_epoch,expires_at,idle_until) VALUES($1,$2,$3,$4,clock_timestamp()+$5*interval '1 second',clock_timestamp()+$6*interval '1 second') RETURNING expires_at", s.ID, cp.Digest(token), cp.Digest(s.CSRFToken), epoch, int64(lifetime.Seconds()), int64(idle.Seconds())).Scan(&s.ExpiresAt); e != nil {
			return e
		}
		return audit(ctx, tx, m.table("gateway_audit"), s.ID, "auth.login", "admin", map[string]any{})
	})
	if e != nil {
		return "", cp.Session{}, e
	}
	return token, s, nil
}
func (m *Managed) Session(parent context.Context, token, epoch, csrf string, idle time.Duration) (cp.Session, error) {
	var s cp.Session
	if len(token) != 64 || !hashPattern.MatchString(token) || !hashPattern.MatchString(epoch) || idle < time.Minute || idle > 24*time.Hour {
		return s, llm.Failure("unauthorized", "invalid or expired admin session", 401)
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	// CSRF validation is part of the guarded UPDATE: rejected requests do not
	// extend an idle session. Its reload value derives from the opaque cookie.
	computed := sessionCSRF(token, epoch)
	if csrf != "" && subtle.ConstantTimeCompare([]byte(computed), []byte(csrf)) != 1 {
		return s, llm.Failure("permission_denied", "invalid CSRF token", 403)
	}
	e := m.db.QueryRow(ctx, "UPDATE "+m.table("gateway_sessions")+" SET idle_until=LEAST(expires_at,clock_timestamp()+$4*interval '1 second') WHERE digest=$1 AND credential_epoch=$2 AND csrf_digest=$3 AND NOT revoked AND idle_until>clock_timestamp() AND expires_at>clock_timestamp() RETURNING id,expires_at", cp.Digest(token), epoch, cp.Digest(computed), int64(idle.Seconds())).Scan(&s.ID, &s.ExpiresAt)
	if errors.Is(e, pgx.ErrNoRows) {
		return s, llm.Failure("unauthorized", "invalid or expired admin session", 401)
	}
	if e != nil {
		return s, managedErr(e)
	}
	s.CSRFToken = computed
	return s, nil
}
func (m *Managed) RevokeSession(parent context.Context, token, epoch string) error {
	return m.tx(parent, func(ctx context.Context, tx pgx.Tx) error {
		var id string
		e := tx.QueryRow(ctx, "UPDATE "+m.table("gateway_sessions")+" SET revoked=true WHERE digest=$1 AND credential_epoch=$2 RETURNING id", cp.Digest(token), epoch).Scan(&id)
		if errors.Is(e, pgx.ErrNoRows) {
			return nil
		}
		if e != nil {
			return e
		}
		return audit(ctx, tx, m.table("gateway_audit"), id, "auth.logout", "admin", map[string]any{})
	})
}
func (m *Managed) AllowLogin(parent context.Context, addressDigest string) error {
	if !hashPattern.MatchString(addressDigest) {
		return llm.Invalid("invalid login limiter scope")
	}
	denied := false
	e := m.tx(parent, func(ctx context.Context, tx pgx.Tx) error {
		for _, scope := range []struct {
			id    string
			limit int
		}{{"global", 100}, {"ip:" + addressDigest, 10}} {
			var attempts int
			e := tx.QueryRow(ctx, "INSERT INTO "+m.table("gateway_login_attempts")+" AS l (scope,window_start,attempts) VALUES($1,to_timestamp(floor(extract(epoch FROM clock_timestamp())/900)*900),1) ON CONFLICT(scope,window_start) DO UPDATE SET attempts=l.attempts+1 WHERE l.attempts<$2 RETURNING attempts", scope.id, scope.limit).Scan(&attempts)
			if errors.Is(e, pgx.ErrNoRows) {
				denied = true
				continue
			}
			if e != nil {
				return e
			}
		}
		return nil
	})
	if e != nil {
		return e
	}
	if denied {
		return &llm.Error{Control: true, Code: "rate_limited", Message: "too many admin login attempts", Status: 429, RetryAfter: "900"}
	}
	return nil
}
