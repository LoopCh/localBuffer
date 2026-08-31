package server

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	sessionCookie = "lb_session"
	sessionTTL    = 30 * 24 * time.Hour
)

// auth issues and validates sessions. When password is empty the whole thing is
// a no-op and every request is allowed through.
type auth struct {
	password string
	secret   []byte

	mu       sync.Mutex
	attempts map[string]*bucket // per-IP login throttling
}

type bucket struct {
	tokens float64
	last   time.Time
}

func newAuth(password, dataDir string) (*auth, error) {
	secret, err := loadOrCreateSecret(filepath.Join(dataDir, "secret.key"))
	if err != nil {
		return nil, err
	}
	return &auth{password: password, secret: secret, attempts: map[string]*bucket{}}, nil
}

// loadOrCreateSecret keeps the signing key on disk so that restarting the
// server does not log everyone out.
func loadOrCreateSecret(path string) ([]byte, error) {
	if b, err := os.ReadFile(path); err == nil && len(b) >= 32 {
		return b, nil
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read secret: %w", err)
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return nil, err
	}
	if err := os.WriteFile(path, secret, 0o600); err != nil {
		return nil, fmt.Errorf("write secret: %w", err)
	}
	return secret, nil
}

func (a *auth) required() bool { return a.password != "" }

// sign produces a "<expiry>.<mac>" token.
func (a *auth) sign(expiry time.Time) string {
	payload := strconv.FormatInt(expiry.Unix(), 10)
	mac := hmac.New(sha256.New, a.secret)
	mac.Write([]byte(payload))
	return payload + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (a *auth) validToken(token string) bool {
	payload, sig, ok := strings.Cut(token, ".")
	if !ok {
		return false
	}
	expiry, err := strconv.ParseInt(payload, 10, 64)
	if err != nil || time.Now().Unix() > expiry {
		return false
	}
	mac := hmac.New(sha256.New, a.secret)
	mac.Write([]byte(payload))
	want := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return subtle.ConstantTimeCompare([]byte(sig), []byte(want)) == 1
}

// authorized reports whether a request may touch the buffer. Besides the
// browser session cookie it accepts the password directly in a header or as
// HTTP basic auth, which is what makes `curl` and scripts usable.
func (a *auth) authorized(r *http.Request) bool {
	if !a.required() {
		return true
	}
	if c, err := r.Cookie(sessionCookie); err == nil && a.validToken(c.Value) {
		return true
	}
	if h := r.Header.Get("X-Auth-Password"); h != "" && a.checkPassword(h) {
		return true
	}
	if h := r.Header.Get("Authorization"); h != "" {
		if token, ok := strings.CutPrefix(h, "Bearer "); ok && a.checkPassword(token) {
			return true
		}
		if _, pass, ok := r.BasicAuth(); ok && a.checkPassword(pass) {
			return true
		}
	}
	// Download links opened from a QR code or shared to another app cannot
	// carry headers, so a signed token in the query string is accepted too.
	if t := r.URL.Query().Get("token"); t != "" && a.validToken(t) {
		return true
	}
	return false
}

func (a *auth) checkPassword(candidate string) bool {
	return subtle.ConstantTimeCompare([]byte(candidate), []byte(a.password)) == 1
}

// allowAttempt rate-limits password guessing to ~1 try/second per IP with a
// burst of 8.
func (a *auth) allowAttempt(ip string) bool {
	const burst = 8.0
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	b, ok := a.attempts[ip]
	if !ok {
		b = &bucket{tokens: burst, last: now}
		a.attempts[ip] = b
	}
	b.tokens = min(burst, b.tokens+now.Sub(b.last).Seconds())
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

func (a *auth) setCookie(w http.ResponseWriter, r *http.Request, secure bool) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    a.sign(time.Now().Add(sessionTTL)),
		Path:     "/",
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(sessionTTL.Seconds()),
	})
}

func (a *auth) clearCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: "", Path: "/", HttpOnly: true, MaxAge: -1,
	})
}

func clientIP(r *http.Request, trustProxy bool) string {
	if trustProxy {
		if fwd := r.Header.Get("X-Forwarded-For"); fwd != "" {
			return strings.TrimSpace(strings.Split(fwd, ",")[0])
		}
		if rip := r.Header.Get("X-Real-IP"); rip != "" {
			return strings.TrimSpace(rip)
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
