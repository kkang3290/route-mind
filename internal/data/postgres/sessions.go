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
func (m *Managed) LoginSession(parent context.Context, epoch string, lifetime, idle time.Duration, uid, hash string) (string, cp.Session, error) {
	if !hashPattern.MatchString(epoch) || lifetime < 5*time.Minute || lifetime > 24*time.Hour || idle < time.Minute || idle > lifetime {
		return "", cp.Session{}, llm.Invalid("invalid admin session policy")
	}
	token := llm.NewAttemptID() + llm.NewAttemptID()
	s := cp.Session{UserID: uid, ID: cp.NewID("session"), CSRFToken: sessionCSRF(token, epoch)}
	e := m.tx(parent, func(ctx context.Context, tx pgx.Tx) error {
		if uid == "" {
			var activated bool
			if e := tx.QueryRow(ctx, "SELECT platform_initialized FROM "+m.table("gateway_state")+" WHERE id=1 FOR SHARE").Scan(&activated); e != nil {
				return e
			}
			if activated {
				return badLogin()
			}
		} else {
			var ok bool
			if e := tx.QueryRow(ctx, "SELECT enabled AND password_hash=$2 FROM "+m.table("gateway_users")+" WHERE id=$1 FOR SHARE", uid, hash).Scan(&ok); e != nil || !ok {
				return badLogin()
			}
		}
		if e := tx.QueryRow(ctx, "INSERT INTO "+m.table("gateway_sessions")+" (user_id,id,digest,csrf_digest,credential_epoch,expires_at,idle_until) VALUES(nullif($7,''),$1,$2,$3,$4,clock_timestamp()+$5*interval '1 second',clock_timestamp()+$6*interval '1 second') RETURNING expires_at", s.ID, cp.Digest(token), cp.Digest(s.CSRFToken), epoch, int64(lifetime.Seconds()), int64(idle.Seconds()), uid).Scan(&s.ExpiresAt); e != nil {
			return e
		}
		return audit(ctx, tx, m.table("gateway_audit"), s.ID, "auth.login", "admin", map[string]any{})
	})
	if e != nil {
		return "", cp.Session{}, e
	}
	if e = m.loadAccess(parent, &s); e != nil {
		return "", cp.Session{}, e
	}
	return token, s, nil
}
func (m *Managed) Session(parent context.Context, token, epoch, csrf string, idle time.Duration) (cp.Session, error) {
	var s cp.Session
	if !hashPattern.MatchString(token) || !hashPattern.MatchString(epoch) || idle < time.Minute || idle > 24*time.Hour {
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
	digest, csrfDigest := cp.Digest(token), cp.Digest(computed)
	var idleUntil, dbNow time.Time
	e := m.db.QueryRow(ctx, "SELECT id,expires_at,idle_until,coalesce(user_id,''),clock_timestamp() FROM "+m.table("gateway_sessions")+" WHERE digest=$1 AND credential_epoch=$2 AND csrf_digest=$3 AND NOT revoked AND idle_until>clock_timestamp() AND expires_at>clock_timestamp()", digest, epoch, csrfDigest).Scan(&s.ID, &s.ExpiresAt, &idleUntil, &s.UserID, &dbNow)
	if errors.Is(e, pgx.ErrNoRows) {
		return s, llm.Failure("unauthorized", "invalid or expired admin session", 401)
	}
	if e != nil {
		return s, managedErr(e)
	}
	// Throttle idle_until extensions to avoid serializing parallel SPA reads on
	// the same session row while preserving exact idle expiry semantics.
	target := dbNow.Add(idle)
	if target.After(s.ExpiresAt) {
		target = s.ExpiresAt
	}
	throttle := min(time.Minute, idle/4)
	if target.Sub(idleUntil) >= throttle {
		if _, e = m.db.Exec(ctx, "UPDATE "+m.table("gateway_sessions")+" SET idle_until=LEAST(expires_at,clock_timestamp()+$4*interval '1 second') WHERE digest=$1 AND credential_epoch=$2 AND csrf_digest=$3 AND NOT revoked AND idle_until>clock_timestamp() AND expires_at>clock_timestamp()", digest, epoch, csrfDigest, int64(idle.Seconds())); e != nil {
			return s, managedErr(e)
		}
	}
	s.CSRFToken = computed
	e = m.loadAccess(ctx, &s)
	return s, e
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

// LoginFailures checks or atomically records a failed verification. Successful
// sign-ins never compete for the counter row.
func (m *Managed) LoginFailures(ctx context.Context, key string, limit int, record bool) error {
	if !hashPattern.MatchString(key) || limit < 1 {
		return llm.Invalid("invalid login limiter scope")
	}
	table := m.table("gateway_login_attempts")
	const window = `to_timestamp(floor(extract(epoch FROM clock_timestamp())/900)*900)`
	var blocked bool
	if record {
		err := m.db.QueryRow(ctx, `INSERT INTO `+table+` AS l(scope,window_start,attempts) VALUES($1,`+window+`,1)
 ON CONFLICT(scope,window_start) DO UPDATE SET attempts=l.attempts+1 WHERE l.attempts<$2 RETURNING false`, key, limit).Scan(&blocked)
		if errors.Is(err, pgx.ErrNoRows) {
			blocked = true
		} else if err != nil {
			return managedErr(err)
		}
	} else {
		if err := m.db.QueryRow(ctx, `SELECT EXISTS(SELECT FROM `+table+` WHERE scope=$1 AND window_start=`+window+` AND attempts>=$2)`, key, limit).Scan(&blocked); err != nil {
			return managedErr(err)
		}
	}
	if blocked {
		return &llm.Error{Control: true, Code: "rate_limited", Message: "too many failed sign-in attempts", Status: 429, RetryAfter: "900"}
	}
	return nil
}
