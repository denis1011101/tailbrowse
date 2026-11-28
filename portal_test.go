package main

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

func TestProfileAccess(t *testing.T) {
	dir := t.TempDir()
	// Unix socket paths are short even when the test runner uses a long TMPDIR.
	socketDir, err := os.MkdirTemp("/tmp", "tb-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(socketDir); err != nil {
			t.Error(err)
		}
	})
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
	app, err := newApplication(db, []profile{{ID: "personal", Title: "Personal"}, {ID: "work", Title: "Work"}}, origin, socketDir, dir)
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

	signIn := func(t *testing.T) *http.Cookie {
		t.Helper()
		login := request("POST", "/login", origin.String(), nil, false)
		if login.Code != http.StatusSeeOther {
			t.Fatalf("login returned %d", login.Code)
		}
		cookies := login.Result().Cookies()
		if len(cookies) != 1 || !cookies[0].Secure || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode {
			t.Fatalf("unexpected session cookie: %v", cookies)
		}
		return cookies[0]
	}
	cookie := signIn(t)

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
	} {
		t.Run(tc.name, func(t *testing.T) {
			if res := request("GET", tc.path, tc.origin, tc.cookie, tc.upgrade); res.Code != tc.want {
				t.Fatalf("got %d, want %d", res.Code, tc.want)
			}
		})
	}

	t.Run("logout closes only its own websocket", func(t *testing.T) {
		startTestBrowser(t, filepath.Join(socketDir, "personal", "browser.sock"))
		portal := httptest.NewServer(handler)
		t.Cleanup(portal.Close)

		controlCookie := signIn(t)
		if controlCookie.Value == cookie.Value {
			t.Fatal("logins returned the same session token")
		}
		addr := portal.Listener.Addr().String()
		controlConn, controlReader := openTestWebSocket(t, addr, origin.String(), controlCookie)
		conn, reader := openTestWebSocket(t, addr, origin.String(), cookie)
		requireWebSocketPong(t, conn, reader)

		if res := request("POST", "/logout", origin.String(), cookie, false); res.Code != http.StatusSeeOther {
			t.Fatalf("logout returned %d", res.Code)
		}
		if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(io.Discard, reader); err != nil {
			t.Fatalf("WebSocket did not close after logout: %v", err)
		}
		if res := request("GET", "/profiles/personal/ws", origin.String(), cookie, true); res.Code != http.StatusUnauthorized {
			t.Fatalf("logged-out session returned %d", res.Code)
		}
		requireWebSocketPong(t, controlConn, controlReader)
		if res := request("GET", "/profiles/personal", "", controlCookie, false); res.Code != http.StatusOK {
			t.Fatalf("second session lost access after logout: HTTP %d", res.Code)
		}
	})
}

const (
	// The WebSocket handshake example from RFC 6455.
	testWebSocketKey    = "dGhlIHNhbXBsZSBub25jZQ=="
	testWebSocketAccept = "s3pPLMBiTxaQ9kYGzzhZRbK+xOo="
	testRFBGreeting     = "\x82\x0cRFB 003.008\n"

	// The client sends a masked empty ping, and the server answers with an unmasked empty pong.
	testWebSocketPing = "\x89\x80\x01\x02\x03\x04"
	testWebSocketPong = "\x8a\x00"
)

func openTestWebSocket(t *testing.T, addr, origin string, cookie *http.Cookie) (net.Conn, *bufio.Reader) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}

	upgrade := httptest.NewRequest("GET", origin+"/profiles/personal/ws", nil)
	upgrade.Header.Set("Origin", origin)
	upgrade.Header.Set("Connection", "Upgrade")
	upgrade.Header.Set("Upgrade", "websocket")
	upgrade.Header.Set("Sec-WebSocket-Version", "13")
	upgrade.Header.Set("Sec-WebSocket-Key", testWebSocketKey)
	upgrade.AddCookie(cookie)
	if err := upgrade.Write(conn); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(conn)
	response, err := http.ReadResponse(reader, upgrade)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusSwitchingProtocols || response.Header.Get("Sec-WebSocket-Accept") != testWebSocketAccept {
		t.Fatalf("WebSocket handshake returned %s with accept %q", response.Status, response.Header.Get("Sec-WebSocket-Accept"))
	}
	frame := make([]byte, len(testRFBGreeting))
	if _, err := io.ReadFull(reader, frame); err != nil || string(frame) != testRFBGreeting {
		t.Fatalf("read browser greeting %q: %v", frame, err)
	}
	return conn, reader
}

func requireWebSocketPong(t *testing.T, conn net.Conn, reader *bufio.Reader) {
	t.Helper()
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(conn, testWebSocketPing); err != nil {
		t.Fatalf("write WebSocket ping: %v", err)
	}
	frame := make([]byte, len(testWebSocketPong))
	if _, err := io.ReadFull(reader, frame); err != nil || string(frame) != testWebSocketPong {
		t.Fatalf("read WebSocket pong %q: %v", frame, err)
	}
}

func startTestBrowser(t *testing.T, socket string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(socket), 0700); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	backend := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/websockify" || r.Header.Get("Sec-WebSocket-Key") != testWebSocketKey {
			http.Error(w, "unexpected WebSocket request", http.StatusBadRequest)
			return
		}
		conn, stream, err := http.NewResponseController(w).Hijack()
		if err != nil {
			http.Error(w, "could not upgrade connection", http.StatusInternalServerError)
			return
		}
		defer conn.Close()
		fmt.Fprintf(stream, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Accept: %s\r\n\r\n%s",
			testWebSocketAccept, testRFBGreeting)
		if err := stream.Flush(); err != nil {
			return
		}
		frame := make([]byte, len(testWebSocketPing))
		for {
			if _, err := io.ReadFull(stream, frame); err != nil || string(frame) != testWebSocketPing {
				return
			}
			if _, err := io.WriteString(conn, testWebSocketPong); err != nil {
				return
			}
		}
	})}
	t.Cleanup(func() { backend.Close() })
	go backend.Serve(listener)
}
