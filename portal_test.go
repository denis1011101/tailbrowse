package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"
)

func TestProfileAccess(t *testing.T) {
	dir := t.TempDir()
	db, err := openDB(filepath.Join(dir, "accounts.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	const password = "only-a-test-password"
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	if err := storeUser(db, "tester", hash, []string{"personal"}); err != nil {
		t.Fatal(err)
	}

	origin, err := url.Parse("https://tailbrowse.test")
	if err != nil {
		t.Fatal(err)
	}
	app, err := newApplication(db, []profile{{ID: "personal", Title: "Personal"}, {ID: "work", Title: "Work"}}, origin, dir, dir)
	if err != nil {
		t.Fatal(err)
	}
	handler := app.routes()

	request := func(method, path, requestOrigin string, cookie *http.Cookie, upgrade bool) *httptest.ResponseRecorder {
		t.Helper()
		form := url.Values{"login": {"tester"}, "password": {password}}
		req := httptest.NewRequest(method, origin.String()+path, strings.NewReader(form.Encode()))
		if method == "POST" {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		if requestOrigin != "" {
			req.Header.Set("Origin", requestOrigin)
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		if upgrade {
			req.Header.Set("Connection", "Upgrade")
			req.Header.Set("Upgrade", "websocket")
		}
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		return res
	}

	login := request("POST", "/login", origin.String(), nil, false)
	if login.Code != http.StatusSeeOther {
		t.Fatalf("login returned %d", login.Code)
	}
	cookies := login.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].Secure || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode {
		t.Fatalf("unexpected session cookie: %v", cookies)
	}
	cookie := cookies[0]

	list := request("GET", "/", "", cookie, false)
	if list.Code != http.StatusOK || !strings.Contains(list.Body.String(), "/profiles/personal") ||
		strings.Contains(list.Body.String(), "/profiles/work") {
		t.Fatalf("unexpected profile list (%d): %s", list.Code, list.Body.String())
	}

	for _, tc := range []struct {
		name, path, origin string
		cookie             *http.Cookie
		upgrade            bool
		want               int
	}{
		{"profile page", "/profiles/personal", "", cookie, false, http.StatusOK},
		{"other profile page", "/profiles/work", "", cookie, false, http.StatusNotFound},
		{"no session", "/profiles/personal/ws", origin.String(), nil, true, http.StatusUnauthorized},
		{"other origin", "/profiles/personal/ws", "https://other.test", cookie, true, http.StatusForbidden},
		{"other profile", "/profiles/work/ws", origin.String(), cookie, true, http.StatusNotFound},
		{"authorized reaches socket", "/profiles/personal/ws", origin.String(), cookie, true, http.StatusBadGateway},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if res := request("GET", tc.path, tc.origin, tc.cookie, tc.upgrade); res.Code != tc.want {
				t.Fatalf("got %d, want %d", res.Code, tc.want)
			}
		})
	}

	if res := request("POST", "/logout", origin.String(), cookie, false); res.Code != http.StatusSeeOther {
		t.Fatalf("logout returned %d", res.Code)
	}
	if res := request("GET", "/profiles/personal/ws", origin.String(), cookie, true); res.Code != http.StatusUnauthorized {
		t.Fatalf("logged-out session returned %d", res.Code)
	}
}
