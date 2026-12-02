package middleware

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// SessionCookieName is the cookie that carries a browser session.
const SessionCookieName = "morse_session"

// DefaultSessionTTL is how long a browser session stays valid after login.
const DefaultSessionTTL = 30 * 24 * time.Hour

// sessionVersion prefixes every token so the format can change later
// without old tokens being misparsed.
const sessionVersion = "v1"

// When a login is required, mirroring Sonarr's "Authentication Required".
const (
	// AuthDisabledForLocal lets requests from local addresses through
	// without credentials; everyone else must log in. The default.
	AuthDisabledForLocal = "disabled_for_local"
	// AuthEnabled requires a login from every address.
	AuthEnabled = "enabled"
)

// ParseAuthRequired validates an auth.required value from config or the
// environment. Case and surrounding space are ignored; empty means the
// default (AuthDisabledForLocal). Anything else is an error, so a typo
// like "Enable" can't silently leave the local bypass on.
func ParseAuthRequired(v string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", AuthDisabledForLocal:
		return AuthDisabledForLocal, nil
	case AuthEnabled:
		return AuthEnabled, nil
	default:
		return "", fmt.Errorf("auth.required must be %q or %q, got %q", AuthEnabled, AuthDisabledForLocal, v)
	}
}

// AuthSettings is the user-editable part of authentication.
type AuthSettings struct {
	// Required is AuthDisabledForLocal or AuthEnabled. An unrecognised
	// value is treated as AuthEnabled (fail closed).
	Required string
	// Username and PasswordHash (from HashPassword) are the login for
	// the browser UI. Both empty means no login is set up yet.
	Username     string
	PasswordHash string
}

// CredentialsConfigured reports whether a username and password are set.
func (s AuthSettings) CredentialsConfigured() bool {
	return s.Username != "" && s.PasswordHash != ""
}

// LoginRequiredEverywhere reports whether local addresses must log in
// too. AuthEnabled without credentials would lock everyone out, so it
// falls back to letting local addresses through.
func (s AuthSettings) LoginRequiredEverywhere() bool {
	return s.Required == AuthEnabled && s.CredentialsConfigured()
}

// Auth authenticates API requests. A request is accepted when it carries
// any of:
//
//   - a valid X-Api-Key header (scripts, Pulse, other services),
//   - a valid session cookie issued by Login (the browser UI), or
//   - nothing, when it comes from a local address and the settings don't
//     require a login there (AuthDisabledForLocal, the default). This
//     is how Sonarr works: on your own network the UI just opens.
//
// Sec-Fetch-Site is deliberately NOT a credential: any non-browser client
// can set it to "same-origin". It is only used as a CSRF check on
// cookie and local requests, where the browser guarantees its value.
//
// Sessions are stateless HMAC-signed tokens. The signing key is derived
// from the API key and the password hash, so rotating the API key or
// changing the password invalidates every session.
type Auth struct {
	apiKey []byte
	ttl    time.Duration
	now    func() time.Time

	mu       sync.RWMutex
	settings AuthSettings
	signKey  []byte
	trust    NetworkTrust

	limiter *loginLimiter
}

// NewAuth builds an Auth for the given API key and settings. An empty API
// key rejects every request (fail closed).
func NewAuth(apiKey string, settings AuthSettings) *Auth {
	a := &Auth{
		apiKey: []byte(apiKey),
		ttl:    DefaultSessionTTL,
		now:    time.Now,
	}
	a.limiter = newLoginLimiter(func() time.Time { return a.now() })
	a.SetSettings(settings)
	return a
}

// SetNetworkTrust sets which proxies are trusted and which extra host
// names may use the local bypass (server.trusted_proxies,
// server.allowed_hosts).
func (a *Auth) SetNetworkTrust(t NetworkTrust) {
	a.mu.Lock()
	a.trust = t
	a.mu.Unlock()
}

func (a *Auth) networkTrust() NetworkTrust {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.trust
}

// Settings returns the current authentication settings.
func (a *Auth) Settings() AuthSettings {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.settings
}

// SetSettings replaces the authentication settings. Changing the password
// hash logs out every existing session.
func (a *Auth) SetSettings(s AuthSettings) {
	if req, err := ParseAuthRequired(s.Required); err == nil {
		s.Required = req
	} else {
		s.Required = AuthEnabled // fail closed
	}
	mac := hmac.New(sha256.New, a.apiKey)
	mac.Write([]byte("morse-session-" + sessionVersion + "\x00" + s.PasswordHash))
	a.mu.Lock()
	a.settings = s
	a.signKey = mac.Sum(nil)
	a.mu.Unlock()
}

type authMethod int

const (
	authNone authMethod = iota
	authAPIKey
	authSession
	authLocal
)

// String is the method name reported by GET /api/v1/auth/status.
func (m authMethod) String() string {
	switch m {
	case authAPIKey:
		return "api_key"
	case authSession:
		return "session"
	case authLocal:
		return "local"
	default:
		return "none"
	}
}

func (a *Auth) authenticate(r *http.Request) authMethod {
	if len(a.apiKey) == 0 {
		return authNone
	}
	if key := r.Header.Get("X-Api-Key"); key != "" {
		if subtle.ConstantTimeCompare([]byte(key), a.apiKey) == 1 {
			return authAPIKey
		}
		return authNone
	}
	if c, err := r.Cookie(SessionCookieName); err == nil && a.verifyToken(c.Value) {
		return authSession
	}
	if !a.Settings().LoginRequiredEverywhere() && a.networkTrust().localBypassAllowed(r) {
		return authLocal
	}
	return authNone
}

type authMethodKey struct{}

// AuthMethod reports how the request in ctx was authenticated by
// Middleware: "api_key", "session", "local", or "" if it wasn't.
func AuthMethod(ctx context.Context) string {
	if m, ok := ctx.Value(authMethodKey{}).(authMethod); ok {
		return m.String()
	}
	return ""
}

// Middleware rejects requests that are not authenticated. Mount it on the
// route group that holds every protected route, not as a global
// path-prefix filter, so a route can't slip past it through path tricks.
func (a *Auth) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m := a.authenticate(r)
		withMethod := r.WithContext(context.WithValue(r.Context(), authMethodKey{}, m))
		switch m {
		case authAPIKey:
			next.ServeHTTP(w, withMethod)
		case authSession, authLocal:
			// Both are "ambient" credentials a browser supplies on its
			// own, so a page on another site must not be able to ride
			// them.
			if !crossSiteSafe(r) {
				writeAuthError(w, http.StatusForbidden, "Cross-site request rejected.")
				return
			}
			next.ServeHTTP(w, withMethod)
		default:
			writeAuthError(w, http.StatusUnauthorized, "Authentication required: log in or provide a valid X-Api-Key header.")
		}
	})
}

// crossSiteSafe is the CSRF check for cookie and local-bypass requests.
// SameSite=Strict already stops browsers attaching the cookie to
// cross-site requests, but the local bypass has no cookie, so this is the
// only thing stopping a web page on a LAN machine from using it.
//
// Browsers only send Sec-Fetch-Site to secure origins (HTTPS or
// localhost), so over plain http://<LAN-IP> it is usually absent. Then
// Origin decides, for EVERY method: a WebSocket handshake is a GET, and
// browsers always send Origin on it. A request with no Origin at all
// isn't a cross-site browser request (top-level navigations and
// same-origin GETs omit it; non-browser clients aren't ambient).
func crossSiteSafe(r *http.Request) bool {
	switch r.Header.Get("Sec-Fetch-Site") {
	case "same-origin", "none":
		return true
	case "":
		origin := r.Header.Get("Origin")
		if origin == "" {
			return true
		}
		u, err := url.Parse(origin)
		return err == nil && u.Host != "" && strings.EqualFold(u.Host, r.Host)
	default: // "same-site", "cross-site", or anything unexpected
		return false
	}
}

// StatusHandler tells the UI whether it is signed in and whether a login
// form makes sense. Unauthenticated.
//
//	GET /api/v1/auth/status
func (a *Auth) StatusHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s := a.Settings()
		method := a.authenticate(r)
		if method == authLocal && !crossSiteSafe(r) {
			method = authNone
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"authenticated":          method != authNone,
			"method":                 method.String(),
			"required":               s.Required,
			"credentials_configured": s.CredentialsConfigured(),
		})
	}
}

// LoginHandler exchanges a username and password for a session cookie.
//
//	POST /api/v1/auth/login  {"username": "...", "password": "..."}
func (a *Auth) LoginHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !crossSiteSafe(r) {
			writeAuthError(w, http.StatusForbidden, "Cross-site request rejected.")
			return
		}
		if ok, wait := a.limiter.allow(clientAddr(r, a.networkTrust())); !ok {
			w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
			writeAuthError(w, http.StatusTooManyRequests, "Too many login attempts. Wait a moment and try again.")
			return
		}
		var body struct {
			Username string `json:"username"`
			Password string `json:"password"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeAuthError(w, http.StatusBadRequest, "Request body must be JSON with username and password fields.")
			return
		}
		s := a.Settings()
		if len(a.apiKey) == 0 || !s.CredentialsConfigured() {
			writeAuthError(w, http.StatusUnauthorized,
				"No login is set up yet. Open Morse from your local network and set a username and password in Settings → App Settings.")
			return
		}
		// Always run the password hash so a wrong username takes as
		// long as a wrong password. Hashing is expensive, so only a few
		// run at once.
		if !a.limiter.acquireHash(r.Context()) {
			return
		}
		passOK := CheckPassword(s.PasswordHash, body.Password)
		a.limiter.releaseHash()
		userOK := subtle.ConstantTimeCompare([]byte(body.Username), []byte(s.Username)) == 1
		if !passOK || !userOK {
			writeAuthError(w, http.StatusUnauthorized, "Incorrect username or password.")
			return
		}
		token, err := a.issueToken()
		if err != nil {
			writeAuthError(w, http.StatusInternalServerError, "Could not create session.")
			return
		}
		// Secure is set only over HTTPS (isHTTPS): Morse is usually reached
		// over plain HTTP on a LAN, where a Secure cookie would never be
		// sent back and login would silently fail. HttpOnly and
		// SameSite=Strict are always set.
		http.SetCookie(w, &http.Cookie{ //nolint:gosec // G124: Secure is conditional on purpose
			Name:     SessionCookieName,
			Value:    token,
			Path:     "/",
			MaxAge:   int(a.ttl.Seconds()),
			HttpOnly: true,
			Secure:   isHTTPS(r),
			SameSite: http.SameSiteStrictMode,
		})
		w.WriteHeader(http.StatusNoContent)
	}
}

// LogoutHandler clears the session cookie. Sessions are stateless, so a
// copied cookie stays valid until it expires, the API key is rotated or
// the password changes.
//
//	POST /api/v1/auth/logout
func (a *Auth) LogoutHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Secure is set only over HTTPS (isHTTPS): Morse is usually reached
		// over plain HTTP on a LAN, where a Secure cookie would never be
		// sent back and login would silently fail. HttpOnly and
		// SameSite=Strict are always set.
		http.SetCookie(w, &http.Cookie{ //nolint:gosec // G124: Secure is conditional on purpose
			Name:     SessionCookieName,
			Value:    "",
			Path:     "/",
			MaxAge:   -1,
			HttpOnly: true,
			Secure:   isHTTPS(r),
			SameSite: http.SameSiteStrictMode,
		})
		w.WriteHeader(http.StatusNoContent)
	}
}

// issueToken returns "v1.<expiry-unix>.<nonce>.<sig>".
func (a *Auth) issueToken() (string, error) {
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	payload := sessionVersion + "." +
		strconv.FormatInt(a.now().Add(a.ttl).Unix(), 10) + "." +
		base64.RawURLEncoding.EncodeToString(nonce)
	return payload + "." + a.sign(payload), nil
}

func (a *Auth) verifyToken(token string) bool {
	if len(a.apiKey) == 0 {
		return false
	}
	i := strings.LastIndexByte(token, '.')
	if i < 0 {
		return false
	}
	payload, sig := token[:i], token[i+1:]
	if !hmac.Equal([]byte(sig), []byte(a.sign(payload))) {
		return false
	}
	parts := strings.Split(payload, ".")
	if len(parts) != 3 || parts[0] != sessionVersion {
		return false
	}
	exp, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		return false
	}
	return a.now().Unix() < exp
}

func (a *Auth) sign(payload string) string {
	a.mu.RLock()
	key := a.signKey
	a.mu.RUnlock()
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func isHTTPS(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

func writeAuthError(w http.ResponseWriter, status int, detail string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status": status,
		"title":  http.StatusText(status),
		"detail": detail,
	})
}
