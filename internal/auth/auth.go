// Package auth: password hashing, JWT sessions, TOTP 2FA, brute-force limiting
// and the HTTP middleware. Same session model as h-ui (JWT in an HttpOnly cookie).
package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/skip2/go-qrcode"
	"golang.org/x/crypto/bcrypt"

	"mas-panel/internal/store"
)

var (
	ErrBadCredentials = errors.New("invalid username or password")
	ErrLocked         = errors.New("account temporarily locked, try again later")
	Err2FARequired    = errors.New("2FA code required")
	ErrBad2FA         = errors.New("invalid 2FA code")
	ErrDisabled       = errors.New("account disabled")
)

type Claims struct {
	UID  string `json:"uid"`
	Usr  string `json:"usr"`
	Role string `json:"role"`
	jwt.RegisteredClaims
}

func IssueToken(secret, uid, usr, role string, hours int) (string, error) {
	now := time.Now()
	c := Claims{
		UID: uid, Usr: usr, Role: role,
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   usr,
			ID:        store.RandomSecret(8),
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(time.Duration(hours) * time.Hour)),
			Issuer:    "mas-panel",
		},
	}
	return jwt.NewWithClaims(jwt.SigningMethodHS256, c).SignedString([]byte(secret))
}

func ParseToken(secret, raw string) (*Claims, error) {
	c := &Claims{}
	t, err := jwt.ParseWithClaims(raw, c, func(t *jwt.Token) (any, error) {
		if t.Method.Alg() != "HS256" {
			return nil, errors.New("unexpected signing method")
		}
		return []byte(secret), nil
	}, jwt.WithValidMethods([]string{"HS256"}), jwt.WithIssuer("mas-panel"))
	if err != nil || !t.Valid {
		return nil, errors.New("invalid or expired token")
	}
	return c, nil
}

const CookieName = "mas_panel_token"

func SetTokenCookie(w http.ResponseWriter, token string, hours int, secure bool) {
	http.SetCookie(w, &http.Cookie{
		Name: CookieName, Value: token, Path: "/",
		HttpOnly: true, Secure: secure, SameSite: http.SameSiteLaxMode,
		MaxAge: hours * 3600,
	})
}

func ClearTokenCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name: CookieName, Value: "", Path: "/",
		HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: -1,
	})
}

func TokenFromRequest(r *http.Request) string {
	if c, err := r.Cookie(CookieName); err == nil && c.Value != "" {
		return c.Value
	}
	h := r.Header.Get("Authorization")
	if strings.HasPrefix(strings.ToLower(h), "bearer ") {
		return strings.TrimSpace(h[7:])
	}
	return ""
}

// ---------- TOTP (RFC 6238, SHA1 / 6 digits / 30s) ----------

func NewTOTPSecret() (string, error) {
	b := make([]byte, 20)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b), nil
}

func OTPAuthURI(issuer, account, secret string) string {
	return fmt.Sprintf("otpauth://totp/%s:%s?secret=%s&issuer=%s&algorithm=SHA1&digits=6&period=30",
		urlEscape(issuer), urlEscape(account), secret, urlEscape(issuer))
}

func urlEscape(s string) string {
	return strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
}

func QRDataURI(uri string) (string, error) {
	png, err := qrcode.Encode(uri, qrcode.Medium, 256)
	if err != nil {
		return "", err
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(png), nil
}

func totpAt(secret string, step int64) (string, error) {
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ToUpper(strings.TrimSpace(secret)))
	if err != nil {
		return "", err
	}
	buf := make([]byte, 8)
	binary.BigEndian.PutUint64(buf, uint64(step))
	mac := hmac.New(sha1.New, key)
	_, _ = mac.Write(buf)
	sum := mac.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	bin := (uint32(sum[off]&0x7f) << 24) | (uint32(sum[off+1]) << 16) | (uint32(sum[off+2]) << 8) | uint32(sum[off+3])
	return fmt.Sprintf("%06d", bin%1000000), nil
}

// VerifyTOTP accepts the current step and +/-1 step to tolerate clock skew.
func VerifyTOTP(secret, code string) bool {
	code = strings.TrimSpace(code)
	if len(code) != 6 {
		return false
	}
	now := time.Now().Unix() / 30
	for d := int64(-1); d <= 1; d++ {
		want, err := totpAt(secret, now+d)
		if err == nil && subtle.ConstantTimeCompare([]byte(want), []byte(code)) == 1 {
			return true
		}
	}
	return false
}

// ---------- per-IP limiter (in-memory sliding window) ----------

type IPLimiter struct {
	mu      sync.Mutex
	entries map[string][]time.Time
	limit   int
	window  time.Duration
}

func NewIPLimiter(limit int, window time.Duration) *IPLimiter {
	return &IPLimiter{entries: map[string][]time.Time{}, limit: limit, window: window}
}

func (l *IPLimiter) Allow(ip string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	arr := l.entries[ip]
	kept := arr[:0]
	for _, t := range arr {
		if now.Sub(t) < l.window {
			kept = append(kept, t)
		}
	}
	if len(kept) >= l.limit {
		l.entries[ip] = kept
		return false
	}
	l.entries[ip] = append(kept, now)
	return true
}

func ClientIP(r *http.Request) string {
	if x := r.Header.Get("X-Forwarded-For"); x != "" {
		return strings.TrimSpace(strings.Split(x, ",")[0])
	}
	if x := r.Header.Get("X-Real-IP"); x != "" {
		return x
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// ---------- service ----------

type Auth struct {
	Store   *store.Store
	Limiter *IPLimiter
}

type ctxKey string

const userCtxKey ctxKey = "auth-user"

func UserFromContext(r *http.Request) (store.User, bool) {
	u, ok := r.Context().Value(userCtxKey).(store.User)
	return u, ok
}

// Authenticate checks password, lockout, 2FA and persists login metadata.
func (a *Auth) Authenticate(username, password, totp, ip string) (store.User, string, error) {
	st := a.Store.Get()
	var found *store.User
	for i := range st.Users {
		if strings.EqualFold(st.Users[i].Username, username) {
			found = &st.Users[i]
			break
		}
	}
	if found == nil {
		return store.User{}, "", ErrBadCredentials
	}
	if !found.Enabled {
		return store.User{}, "", ErrDisabled
	}
	if found.LockedUntil > time.Now().Unix() {
		return store.User{}, "", fmt.Errorf("%w (until %s)", ErrLocked,
			time.Unix(found.LockedUntil, 0).Format("2006-01-02 15:04:05"))
	}
	if bcrypt.CompareHashAndPassword([]byte(found.PasswordHash), []byte(password)) != nil {
		a.recordFailure(username, st.Security.MaxFailures, st.Security.LockMinutes)
		return store.User{}, "", ErrBadCredentials
	}
	if found.TOTPEnabled || st.Security.Enforce2FA {
		if totp == "" {
			return store.User{}, "", Err2FARequired
		}
		if found.TOTPSecret == "" || !VerifyTOTP(found.TOTPSecret, totp) {
			a.recordFailure(username, st.Security.MaxFailures, st.Security.LockMinutes)
			return store.User{}, "", ErrBad2FA
		}
	}
	uid := found.ID
	usr := found.Username
	role := found.Role
	_ = a.Store.Update(func(s *store.State) error {
		for i := range s.Users {
			if s.Users[i].ID == uid {
				s.Users[i].FailedCount = 0
				s.Users[i].LockedUntil = 0
				s.Users[i].LastLoginAt = time.Now().Unix()
				s.Users[i].LastLoginIP = ip
			}
		}
		return nil
	})
	token, err := IssueToken(st.Security.JWTSecret, uid, usr, role, st.Security.SessionHours)
	if err != nil {
		return store.User{}, "", err
	}
	u := a.userByID(uid)
	return u, token, nil
}

func (a *Auth) recordFailure(username string, maxFailures, lockMinutes int) {
	_ = a.Store.Update(func(s *store.State) error {
		for i := range s.Users {
			if strings.EqualFold(s.Users[i].Username, username) {
				s.Users[i].FailedCount++
				if s.Users[i].FailedCount >= maxFailures {
					s.Users[i].LockedUntil = time.Now().Add(time.Duration(lockMinutes) * time.Minute).Unix()
					s.Users[i].FailedCount = 0
				}
			}
		}
		return nil
	})
}

func (a *Auth) userByID(id string) store.User {
	for _, u := range a.Store.Get().Users {
		if u.ID == id {
			return u
		}
	}
	return store.User{}
}

// Require resolves the token on every request, so disabling a user or rotating
// the JWT secret invalidates existing sessions immediately.
func (a *Auth) Require(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		raw := TokenFromRequest(r)
		if raw == "" {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
			return
		}
		st := a.Store.Get()
		c, err := ParseToken(st.Security.JWTSecret, raw)
		if err != nil {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "session expired"})
			return
		}
		u, ok := a.userByIDOK(c.UID)
		if !ok || !u.Enabled {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "account unavailable"})
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), userCtxKey, u)))
	}
}

func (a *Auth) userByIDOK(id string) (store.User, bool) {
	for _, u := range a.Store.Get().Users {
		if u.ID == id {
			return u, true
		}
	}
	return store.User{}, false
}

func (a *Auth) AdminOnly(next http.HandlerFunc) http.HandlerFunc {
	return a.Require(func(w http.ResponseWriter, r *http.Request) {
		u, _ := UserFromContext(r)
		if u.Role != "admin" {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "admin only"})
			return
		}
		next(w, r)
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
