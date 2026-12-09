package web

import (
	"context"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"perco-meal/internal/config"
)

const (
	cookieName  = "pm_session"
	sessionLife = 30 * 24 * time.Hour // the entrance board logs in once and keeps running
	pbkdfIter   = 210_000
)

// HashPassword returns "pbkdf2$<iterations>$<salt>$<key>" for config.yaml (users[].password_hash).
func HashPassword(pw string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key, err := pbkdf2.Key(sha256.New, pw, salt, pbkdfIter, 32)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("pbkdf2$%d$%s$%s", pbkdfIter, hex.EncodeToString(salt), hex.EncodeToString(key)), nil
}

// CheckPassword compares a password with a HashPassword result in constant time.
func CheckPassword(hash, pw string) bool {
	p := strings.Split(hash, "$")
	if len(p) != 4 || p[0] != "pbkdf2" {
		return false
	}
	iter, err := strconv.Atoi(p[1])
	salt, err2 := hex.DecodeString(p[2])
	want, err3 := hex.DecodeString(p[3])
	if err != nil || err2 != nil || err3 != nil || iter < 1 || len(want) == 0 {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, pw, salt, iter, len(want))
	return err == nil && subtle.ConstantTimeCompare(got, want) == 1
}

// auth issues and checks session cookies: base64(login) | expiry | HMAC. The HMAC also covers the
// password hash, so changing a password in config.yaml signs that user out everywhere.
type auth struct {
	cfg    *config.Config
	secret []byte
	now    func() time.Time
}

type ctxKey struct{}

// openAccess is the user of a config without users: no login, every canteen, admin rights (the old behaviour).
var openAccess = config.User{Login: "", Admin: true}

func (a *auth) enabled() bool { return len(a.cfg.Users) > 0 }

func (a *auth) sign(u config.User, exp int64) string {
	m := hmac.New(sha256.New, a.secret)
	fmt.Fprintf(m, "%s|%d|%s", u.Login, exp, u.PasswordHash)
	return hex.EncodeToString(m.Sum(nil))
}

func (a *auth) cookie(u config.User) *http.Cookie {
	exp := a.now().Add(sessionLife)
	v := base64.RawURLEncoding.EncodeToString([]byte(u.Login)) + "|" + strconv.FormatInt(exp.Unix(), 10) + "|" + a.sign(u, exp.Unix())
	return &http.Cookie{Name: cookieName, Value: v, Path: "/", Expires: exp, HttpOnly: true, SameSite: http.SameSiteStrictMode}
}

var errNoSession = errors.New("нужно войти")

// user returns who sent the request.
func (a *auth) user(r *http.Request) (config.User, error) {
	if !a.enabled() {
		return openAccess, nil
	}
	c, err := r.Cookie(cookieName)
	if err != nil {
		return config.User{}, errNoSession
	}
	p := strings.Split(c.Value, "|")
	if len(p) != 3 {
		return config.User{}, errNoSession
	}
	login, err := base64.RawURLEncoding.DecodeString(p[0])
	exp, err2 := strconv.ParseInt(p[1], 10, 64)
	if err != nil || err2 != nil || a.now().Unix() > exp {
		return config.User{}, errNoSession
	}
	u, ok := a.cfg.User(string(login))
	if !ok || !hmac.Equal([]byte(p[2]), []byte(a.sign(u, exp))) {
		return config.User{}, errNoSession
	}
	return u, nil
}

// require rejects API calls without a valid session and puts the user into the request context.
func (a *auth) require(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, err := a.user(r)
		if err != nil {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": err.Error()})
			return
		}
		h.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, u)))
	})
}

func userOf(r *http.Request) config.User {
	u, _ := r.Context().Value(ctxKey{}).(config.User)
	return u
}

// canteens resolves ?canteen=2 or ?canteen=2,3 against what the user may see; no parameter means all of them.
func (a *auth) canteens(r *http.Request) ([]int, error) {
	allowed := a.cfg.Allowed(userOf(r))
	q := r.URL.Query().Get("canteen")
	if q == "" || q == "all" {
		return allowed, nil
	}
	var out []int
	for _, s := range strings.Split(q, ",") {
		id, err := strconv.Atoi(strings.TrimSpace(s))
		if err != nil || !slices.Contains(allowed, id) {
			return nil, fmt.Errorf("нет доступа к столовой %q", s)
		}
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out, nil
}

// actor names the user in the audit log.
func actor(r *http.Request) string {
	if u := userOf(r); u.Login != "" {
		return u.Login + " (" + clientIP(r) + ")"
	}
	return "дашборд " + clientIP(r)
}
