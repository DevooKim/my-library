// Package auth implements the single-password login: signed, expiring
// HttpOnly session cookies and a login attempt limiter.
package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	CookieName        = "my_library_session"
	DefaultTTL        = 30 * 24 * time.Hour
	MinPasswordLength = 8
	MinSecretLength   = 32
	// MinTokenLength applies to API_TOKEN when it is set.
	MinTokenLength = 32
)

var (
	ErrBadPassword = errors.New("wrong password")
	ErrConfig      = errors.New("invalid auth configuration")
	// ErrUnauthorized means the request carried no valid session or API token.
	ErrUnauthorized = errors.New("unauthorized")
)

// LimitedError means login attempts are blocked for RetryAfter.
type LimitedError struct{ RetryAfter time.Duration }

func (e *LimitedError) Error() string { return "too many login attempts" }

// SecureMode decides the cookie Secure flag. Proxy headers are never trusted.
type SecureMode string

const (
	SecureAuto   SecureMode = "auto"  // Secure only when the server itself terminated TLS
	SecureAlways SecureMode = "true"  // behind an HTTPS proxy
	SecureNever  SecureMode = "false" // plain HTTP only
)

type Config struct {
	Password string
	Secret   string
	// APIToken enables "Authorization: Bearer <token>" for scripts such as an
	// iPhone shortcut. Empty disables Bearer authentication.
	APIToken string
	Secure   SecureMode
	TTL      time.Duration
	Now      func() time.Time
}

// FromEnv reads APP_PASSWORD, SESSION_SECRET, COOKIE_SECURE and the optional
// API_TOKEN. It fails when a value is missing or too short, so production
// never runs without login. Errors name variables, never values.
func FromEnv(getenv func(string) string) (Config, error) {
	cfg := Config{Password: getenv("APP_PASSWORD"), Secret: getenv("SESSION_SECRET"), Secure: SecureMode(getenv("COOKIE_SECURE")),
		APIToken: strings.TrimSpace(getenv("API_TOKEN"))}
	if cfg.Secure == "" {
		cfg.Secure = SecureAuto
	}
	return cfg, cfg.validate()
}

func (c Config) validate() error {
	switch {
	case len(c.Password) < MinPasswordLength:
		return fmt.Errorf("%w: APP_PASSWORD must be set (at least %d characters)", ErrConfig, MinPasswordLength)
	case len(c.Secret) < MinSecretLength:
		return fmt.Errorf("%w: SESSION_SECRET must be set (at least %d characters)", ErrConfig, MinSecretLength)
	case c.APIToken != "" && len(c.APIToken) < MinTokenLength:
		return fmt.Errorf("%w: API_TOKEN must be empty or at least %d characters", ErrConfig, MinTokenLength)
	}
	switch c.Secure {
	case SecureAuto, SecureAlways, SecureNever:
	default:
		return fmt.Errorf("%w: COOKIE_SECURE must be auto, true or false", ErrConfig)
	}
	return nil
}

// Guard verifies passwords and sessions. It is safe for concurrent use.
type Guard struct {
	passwordHash [32]byte
	key          []byte
	secure       SecureMode
	ttl          time.Duration
	now          func() time.Time
	limiter      *limiter
	tokenHash    [32]byte // sha256(API_TOKEN); the token itself is not kept
	hasToken     bool

	mu      sync.Mutex
	revoked map[string]time.Time // nonce -> expiry; forgotten on restart
}

func New(cfg Config) (*Guard, error) {
	if cfg.Secure == "" {
		cfg.Secure = SecureAuto
	}
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	if cfg.TTL <= 0 {
		cfg.TTL = DefaultTTL
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	g := &Guard{
		passwordHash: sha256.Sum256([]byte(cfg.Password)),
		secure:       cfg.Secure, ttl: cfg.TTL, now: cfg.Now,
		limiter: newLimiter(cfg.Now), revoked: map[string]time.Time{},
	}
	if cfg.APIToken != "" {
		g.tokenHash, g.hasToken = sha256.Sum256([]byte(cfg.APIToken)), true
	}
	// Changing either the password or the secret invalidates every session.
	mac := hmac.New(sha256.New, []byte(cfg.Secret))
	mac.Write([]byte("my-library session v1\x00"))
	mac.Write(g.passwordHash[:])
	g.key = mac.Sum(nil)
	return g, nil
}

// Session is a verified cookie.
type Session struct {
	Value   string
	Nonce   string
	Expires time.Time
	Issued  time.Time
}

// Login checks the password in constant time and returns a new session cookie.
func (g *Guard) Login(remoteAddr string, tls bool, password string) (*http.Cookie, error) {
	client := clientKey(remoteAddr)
	if wait := g.limiter.blocked(client); wait > 0 {
		return nil, &LimitedError{RetryAfter: wait}
	}
	given := sha256.Sum256([]byte(password))
	if subtle.ConstantTimeCompare(given[:], g.passwordHash[:]) != 1 {
		if wait := g.limiter.fail(client); wait > 0 {
			return nil, &LimitedError{RetryAfter: wait}
		}
		return nil, ErrBadPassword
	}
	g.limiter.succeed(client)
	return g.issue(tls)
}

func (g *Guard) issue(tls bool) (*http.Cookie, error) {
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return nil, fmt.Errorf("session nonce: %w", err)
	}
	now := g.now()
	exp := now.Add(g.ttl)
	payload := strings.Join([]string{"v1", strconv.FormatInt(now.Unix(), 10), strconv.FormatInt(exp.Unix(), 10), hex.EncodeToString(nonce)}, ".")
	value := base64.RawURLEncoding.EncodeToString([]byte(payload)) + "." + base64.RawURLEncoding.EncodeToString(g.sign(payload))
	return g.cookie(value, exp, tls), nil
}

func (g *Guard) sign(payload string) []byte {
	mac := hmac.New(sha256.New, g.key)
	mac.Write([]byte(payload))
	return mac.Sum(nil)
}

func (g *Guard) cookie(value string, exp time.Time, tls bool) *http.Cookie {
	c := &http.Cookie{
		Name: CookieName, Value: value, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode,
		Secure: g.secure == SecureAlways || (g.secure == SecureAuto && tls),
	}
	if value == "" {
		c.MaxAge = -1
		c.Expires = time.Unix(0, 0)
	} else {
		c.MaxAge = int(exp.Sub(g.now()).Seconds())
		c.Expires = exp
	}
	return c
}

// Check verifies a cookie value: signature, expiry and logout revocation.
func (g *Guard) Check(value string) (Session, bool) {
	if g == nil || value == "" || len(value) > 512 {
		return Session{}, false
	}
	p64, s64, ok := strings.Cut(value, ".")
	if !ok {
		return Session{}, false
	}
	payloadBytes, err := base64.RawURLEncoding.DecodeString(p64)
	if err != nil {
		return Session{}, false
	}
	sig, err := base64.RawURLEncoding.DecodeString(s64)
	if err != nil || !hmac.Equal(sig, g.sign(string(payloadBytes))) {
		return Session{}, false
	}
	parts := strings.Split(string(payloadBytes), ".")
	if len(parts) != 4 || parts[0] != "v1" {
		return Session{}, false
	}
	issued, err1 := strconv.ParseInt(parts[1], 10, 64)
	expires, err2 := strconv.ParseInt(parts[2], 10, 64)
	if err1 != nil || err2 != nil {
		return Session{}, false
	}
	s := Session{Value: value, Nonce: parts[3], Issued: time.Unix(issued, 0), Expires: time.Unix(expires, 0)}
	now := g.now()
	if !now.Before(s.Expires) || s.Issued.After(now.Add(time.Minute)) {
		return Session{}, false
	}
	g.mu.Lock()
	_, gone := g.revoked[s.Nonce]
	g.mu.Unlock()
	if gone {
		return Session{}, false
	}
	return s, true
}

// FromRequest returns the request's valid session, if any: the session
// cookie, or the API token as a Bearer header when API_TOKEN is set.
func (g *Guard) FromRequest(r *http.Request) (Session, bool) {
	s, err := g.Authenticate(r)
	return s, err == nil
}

// APITokenNonce marks a Session that came from the API token, not a cookie.
const APITokenNonce = "api-token"

// Authenticate checks the session cookie first, then a Bearer token. A wrong
// token counts as a failed login for the client's limiter, so guessing it is
// as slow as guessing the password. It returns ErrUnauthorized or
// *LimitedError; neither mentions the token.
func (g *Guard) Authenticate(r *http.Request) (Session, error) {
	if g == nil {
		return Session{}, ErrUnauthorized
	}
	if c, err := r.Cookie(CookieName); err == nil {
		if s, ok := g.Check(c.Value); ok {
			return s, nil
		}
	}
	token, ok := bearer(r.Header.Get("Authorization"))
	if !ok || !g.hasToken {
		return Session{}, ErrUnauthorized
	}
	client := clientKey(r.RemoteAddr)
	if wait := g.limiter.blocked(client); wait > 0 {
		return Session{}, &LimitedError{RetryAfter: wait}
	}
	given := sha256.Sum256([]byte(token))
	if subtle.ConstantTimeCompare(given[:], g.tokenHash[:]) != 1 {
		if wait := g.limiter.fail(client); wait > 0 {
			return Session{}, &LimitedError{RetryAfter: wait}
		}
		return Session{}, ErrUnauthorized
	}
	g.limiter.succeed(client)
	now := g.now()
	return Session{Nonce: APITokenNonce, Issued: now, Expires: now.Add(time.Minute)}, nil
}

// bearer returns the token of an "Authorization: Bearer <token>" header.
func bearer(header string) (string, bool) {
	scheme, token, ok := strings.Cut(strings.TrimSpace(header), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	token = strings.TrimSpace(token)
	return token, token != "" && len(token) <= 1024
}

// Refresh returns a new cookie once less than half the lifetime remains, else nil.
// The old cookie stays valid until its own expiry so in-flight requests and
// other tabs are not logged out.
func (g *Guard) Refresh(s Session, tls bool) (*http.Cookie, error) {
	if s.Expires.Sub(g.now()) > g.ttl/2 {
		return nil, nil
	}
	return g.issue(tls)
}

// Logout revokes the session (if valid) and returns a clearing cookie.
func (g *Guard) Logout(value string, tls bool) *http.Cookie {
	if s, ok := g.Check(value); ok {
		g.revoke(s)
	}
	return g.cookie("", time.Time{}, tls)
}

func (g *Guard) revoke(s Session) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	for nonce, exp := range g.revoked {
		if !now.Before(exp) {
			delete(g.revoked, nonce)
		}
	}
	g.revoked[s.Nonce] = s.Expires
}

func clientKey(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip4 := ip.To4(); ip4 == nil {
			// Group IPv6 clients by /64 so one host cannot rotate addresses.
			return ip.Mask(net.CIDRMask(64, 128)).String()
		}
		return ip.String()
	}
	return host
}
