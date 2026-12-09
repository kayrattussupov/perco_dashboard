package web

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"perco-meal/internal/config"
	"perco-meal/internal/engine"
	"perco-meal/internal/store"
)

func TestPasswordHash(t *testing.T) {
	h, err := HashPassword("секрет")
	if err != nil {
		t.Fatal(err)
	}
	if !CheckPassword(h, "секрет") || CheckPassword(h, "секрет2") || CheckPassword("plain", "plain") {
		t.Fatal("CheckPassword")
	}
}

func newServer(t *testing.T, users bool) *httptest.Server {
	t.Helper()
	cfg := &config.Config{DB: filepath.Join(t.TempDir(), "perco-meal.db"), UTCOffsetHours: 5,
		Canteens: []config.Canteen{
			{ID: 1, Name: "Столовая №1", DeviceIDs: []int{2}, Meals: []config.Meal{{Key: "b", Name: "Завтрак", TemplateID: 3}}},
			{ID: 2, Name: "Столовая №2", DeviceIDs: []int{7}, Meals: []config.Meal{{Key: "b", Name: "Завтрак", TemplateID: 3}}},
			{ID: 3, Name: "Столовая №3", DeviceIDs: []int{9}, Meals: []config.Meal{{Key: "b", Name: "Завтрак", TemplateID: 3}}},
		}}
	cfg.Blocking.AdminPIN = "1234"
	if users {
		h, _ := HashPassword("pw")
		cfg.Users = []config.User{
			{Login: "admin", PasswordHash: h, Admin: true},
			{Login: "user1", PasswordHash: h, Canteens: []int{1}},
			{Login: "user2", PasswordHash: h, Canteens: []int{2, 3}},
		}
	}
	st, err := store.Open(cfg.DB)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	h, err := Handler(engine.New(cfg, nil, st, log.New(io.Discard, "", 0)), log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}

type client struct {
	t      *testing.T
	base   string
	cookie *http.Cookie
}

func (c *client) do(method, path, body string) (int, string) {
	c.t.Helper()
	req, _ := http.NewRequest(method, c.base+path, strings.NewReader(body))
	if c.cookie != nil {
		req.AddCookie(c.cookie)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	for _, ck := range res.Cookies() {
		if ck.Name == cookieName {
			c.cookie = ck
		}
	}
	return res.StatusCode, string(b)
}

func login(t *testing.T, srv *httptest.Server, user string) *client {
	c := &client{t: t, base: srv.URL}
	if code, body := c.do("POST", "/api/login", `{"login":"`+user+`","password":"pw"}`); code != 200 {
		t.Fatalf("login %s: %d %s", user, code, body)
	}
	return c
}

func canteenIDs(t *testing.T, body string) []int {
	var v struct{ Canteens []struct{ ID int } }
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatal(err, body)
	}
	var out []int
	for _, c := range v.Canteens {
		out = append(out, c.ID)
	}
	return out
}

func TestAuthRequired(t *testing.T) {
	srv := newServer(t, true)
	anon := &client{t: t, base: srv.URL}
	for _, p := range []string{"/api/today", "/api/me", "/api/blocking", "/api/report.csv", "/api/photo/1"} {
		if code, _ := anon.do("GET", p, ""); code != http.StatusUnauthorized {
			t.Errorf("%s without login: %d", p, code)
		}
	}
	if code, _ := anon.do("GET", "/", ""); code != 200 {
		t.Errorf("page itself must load to show the login form: %d", code)
	}
	if code, _ := anon.do("POST", "/api/login", `{"login":"user1","password":"bad"}`); code != http.StatusForbidden {
		t.Errorf("bad password: %d", code)
	}
	forged := &client{t: t, base: srv.URL, cookie: &http.Cookie{Name: cookieName, Value: "dXNlcjE|9999999999|00"}}
	if code, _ := forged.do("GET", "/api/today", ""); code != http.StatusUnauthorized {
		t.Errorf("forged cookie: %d", code)
	}
}

func TestCanteenAccess(t *testing.T) {
	srv := newServer(t, true)
	u1, u2, adm := login(t, srv, "user1"), login(t, srv, "user2"), login(t, srv, "admin")

	if _, body := u1.do("GET", "/api/today", ""); !equal(canteenIDs(t, body), 1) {
		t.Errorf("user1 today: %s", body)
	}
	if code, _ := u1.do("GET", "/api/today?canteen=2", ""); code != http.StatusForbidden {
		t.Errorf("user1 canteen 2: %d", code)
	}
	if code, _ := u1.do("GET", "/api/report.csv?canteen=3", ""); code != http.StatusForbidden {
		t.Errorf("user1 report canteen 3: %d", code)
	}
	if _, body := u2.do("GET", "/api/today", ""); !equal(canteenIDs(t, body), 2, 3) {
		t.Errorf("user2 today: %s", body)
	}
	if _, body := u2.do("GET", "/api/today?canteen=3", ""); !equal(canteenIDs(t, body), 3) {
		t.Errorf("user2 canteen 3: %s", body)
	}
	if _, body := u2.do("GET", "/api/me", ""); !strings.Contains(body, `"login":"user2"`) || !equal(canteenIDs(t, body), 2, 3) {
		t.Errorf("user2 me: %s", body)
	}
	if _, body := adm.do("GET", "/api/today", ""); !equal(canteenIDs(t, body), 1, 2, 3) {
		t.Errorf("admin today: %s", body)
	}
	if code, body := u2.do("GET", "/api/report.csv", ""); code != 200 || !strings.Contains(body, "Столовая") {
		t.Errorf("user2 report: %d %s", code, body)
	}

	// The blocking mode is plant-wide: only the admin switches it, operators get 403 even with the PIN.
	if code, _ := u1.do("POST", "/api/blocking/mode", `{"mode":"off","pin":"1234"}`); code != http.StatusForbidden {
		t.Errorf("user1 mode: %d", code)
	}
	if code, _ := u1.do("POST", "/api/blocking/release-all", `{"pin":"1234"}`); code != http.StatusForbidden {
		t.Errorf("user1 release-all: %d", code)
	}
	if code, body := adm.do("POST", "/api/blocking/mode", `{"mode":"off","pin":"1234"}`); code != 200 {
		t.Errorf("admin mode: %d %s", code, body)
	}

	u1.do("POST", "/api/logout", "")
	if code, _ := u1.do("GET", "/api/today", ""); code != http.StatusUnauthorized {
		t.Errorf("after logout: %d", code)
	}
}

// Without users in config.yaml the dashboard stays open, as before the update.
func TestNoUsersIsOpen(t *testing.T) {
	srv := newServer(t, false)
	anon := &client{t: t, base: srv.URL}
	code, body := anon.do("GET", "/api/today", "")
	if code != 200 || !equal(canteenIDs(t, body), 1, 2, 3) {
		t.Fatalf("open today: %d %s", code, body)
	}
	if _, body := anon.do("GET", "/api/me", ""); !strings.Contains(body, `"auth":false`) {
		t.Fatalf("me: %s", body)
	}
}

func equal(got []int, want ...int) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}
