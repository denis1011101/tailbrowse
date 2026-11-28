package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const sessionCookie = "__Host-tailbrowse"
const sessionLifetime = 12 * time.Hour

//go:embed web/*
var webFiles embed.FS

type application struct {
	db        *sql.DB
	origin    *url.URL
	profiles  []profile
	proxies   map[string]*httputil.ReverseProxy
	views     *template.Template
	noVNC     string
	dummyHash []byte
}

type session struct {
	login   string
	hash    [sha256.Size]byte
	expires time.Time
}

func newApplication(db *sql.DB, profiles []profile, origin *url.URL, sockets, noVNC string) (*application, error) {
	views, err := template.ParseFS(webFiles, "web/*.html")
	if err != nil {
		return nil, err
	}
	dummyHash, err := bcrypt.GenerateFromPassword([]byte("unused credential"), bcrypt.DefaultCost)
	if err != nil {
		return nil, err
	}
	app := &application{
		db: db, origin: origin, profiles: profiles, views: views, noVNC: noVNC,
		dummyHash: dummyHash, proxies: make(map[string]*httputil.ReverseProxy, len(profiles)),
	}
	for _, p := range profiles {
		socket := filepath.Join(sockets, p.ID, "browser.sock")
		app.proxies[p.ID] = browserProxy(&http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "unix", socket)
			},
			ResponseHeaderTimeout: 15 * time.Second,
		}, "browser")
	}
	return app, nil
}

func browserProxy(transport *http.Transport, host string) *httputil.ReverseProxy {
	return &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(req *httputil.ProxyRequest) {
			req.SetURL(&url.URL{Scheme: "http", Host: host})
			req.Out.URL.Path, req.Out.URL.RawPath, req.Out.URL.RawQuery = "/websockify", "", ""
			req.Out.Header.Del("Cookie")
			req.Out.Header.Del("Authorization")
		},
		ModifyResponse: func(res *http.Response) error {
			// The browser service may only open a tunnel or return an error status.
			res.Header.Del("Set-Cookie")
			if res.StatusCode == http.StatusSwitchingProtocols {
				return nil
			}
			return fmt.Errorf("browser returned HTTP %d", res.StatusCode)
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if r.Context().Err() == nil {
				log.Printf("browser connection: %v", err)
				http.Error(w, "Браузер недоступен", http.StatusBadGateway)
			}
		},
	}
}

func (app *application) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", app.index)
	mux.HandleFunc("GET /login", app.loginPage)
	mux.HandleFunc("POST /login", app.login)
	mux.HandleFunc("POST /logout", app.logout)
	mux.HandleFunc("GET /profiles/{id}", app.profilePage)
	mux.HandleFunc("GET /profiles/{id}/ws", app.websocket)

	web, _ := fs.Sub(webFiles, "web")
	mux.HandleFunc("GET /assets/portal.css", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFileFS(w, r, web, "portal.css")
	})
	mux.HandleFunc("GET /assets/browser.js", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFileFS(w, r, web, "browser.js")
	})
	mux.Handle("GET /novnc/", http.StripPrefix("/novnc/", http.FileServer(http.Dir(app.noVNC))))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.EqualFold(r.Host, app.origin.Host) {
			http.Error(w, "Неверный хост", http.StatusBadRequest)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self' wss://"+app.origin.Host+"; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
		mux.ServeHTTP(w, r)
	})
}

func (app *application) render(w http.ResponseWriter, status int, name string, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := app.views.ExecuteTemplate(w, name, data); err != nil {
		log.Printf("render %s: %v", name, err)
	}
}

func (app *application) loginPage(w http.ResponseWriter, r *http.Request) {
	if _, ok := app.signedIn(w, r); ok {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	app.render(w, http.StatusOK, "login.html", false)
}

func (app *application) login(w http.ResponseWriter, r *http.Request) {
	if !app.sameOrigin(r) {
		http.Error(w, "Источник запроса отклонён", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Не удалось прочитать форму", http.StatusBadRequest)
		return
	}
	login := r.PostForm.Get("login")
	password := r.PostForm.Get("password")
	hash := app.dummyHash
	var stored []byte
	err := app.db.QueryRowContext(r.Context(), "SELECT password_hash FROM users WHERE login = ?", login).Scan(&stored)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		internalError(w, err)
		return
	}
	if err == nil {
		hash = stored
	}
	passwordMatches := bcrypt.CompareHashAndPassword(hash, []byte(password)) == nil
	if err != nil || !passwordMatches {
		app.render(w, http.StatusUnauthorized, "login.html", true)
		return
	}

	token := rand.Text()
	digest := sha256.Sum256([]byte(token))
	expires := time.Now().Add(sessionLifetime)
	err = app.saveSession(r.Context(), digest, login, hash, expires)
	if errors.Is(err, errCredentialsChanged) {
		app.render(w, http.StatusUnauthorized, "login.html", true)
		return
	}
	if err != nil {
		internalError(w, err)
		return
	}
	app.setCookie(w, token, int(sessionLifetime.Seconds()))
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

var errCredentialsChanged = errors.New("credentials changed")

func (app *application) saveSession(ctx context.Context, digest [sha256.Size]byte, login string, hash []byte, expires time.Time) error {
	tx, err := app.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE expires_at <= ?", time.Now().Unix()); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `
		INSERT INTO sessions
		SELECT ?, login, ? FROM users WHERE login = ? AND password_hash = ?
	`, digest[:], expires.Unix(), login, hash)
	if err != nil {
		return err
	}
	inserted, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if inserted != 1 {
		return errCredentialsChanged
	}
	return tx.Commit()
}

func (app *application) logout(w http.ResponseWriter, r *http.Request) {
	if !app.sameOrigin(r) {
		http.Error(w, "Источник запроса отклонён", http.StatusForbidden)
		return
	}
	if cookie, err := r.Cookie(sessionCookie); err == nil {
		digest := sha256.Sum256([]byte(cookie.Value))
		if _, err := app.db.ExecContext(r.Context(), "DELETE FROM sessions WHERE token_hash = ?", digest[:]); err != nil {
			internalError(w, err)
			return
		}
	}
	app.setCookie(w, "", -1)
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func (app *application) signedIn(w http.ResponseWriter, r *http.Request) (session, bool) {
	cookie, err := r.Cookie(sessionCookie)
	if err != nil {
		return session{}, false
	}
	s := session{hash: sha256.Sum256([]byte(cookie.Value))}
	var expires int64
	err = app.db.QueryRowContext(r.Context(), "SELECT login, expires_at FROM sessions WHERE token_hash = ? AND expires_at > ?",
		s.hash[:], time.Now().Unix()).Scan(&s.login, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return session{}, false
	}
	if err != nil {
		log.Printf("read session: %v", err)
		return session{}, false
	}
	s.expires = time.Unix(expires, 0)
	return s, true
}

func (app *application) sameOrigin(r *http.Request) bool {
	return r.Header.Get("Origin") == app.origin.String()
}

func (app *application) setCookie(w http.ResponseWriter, token string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: token, Path: "/", MaxAge: maxAge,
		Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode,
	})
}

func (app *application) index(w http.ResponseWriter, r *http.Request) {
	s, ok := app.signedIn(w, r)
	if !ok {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	rows, err := app.db.QueryContext(r.Context(), "SELECT profile FROM grants WHERE login = ?", s.login)
	if err != nil {
		internalError(w, err)
		return
	}
	defer rows.Close()
	granted := make(map[string]bool)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			internalError(w, err)
			return
		}
		granted[id] = true
	}
	if err := rows.Err(); err != nil {
		internalError(w, err)
		return
	}
	visible := make([]profile, 0, len(granted))
	for _, p := range app.profiles {
		if granted[p.ID] {
			visible = append(visible, p)
		}
	}
	app.render(w, http.StatusOK, "profiles.html", struct {
		Login    string
		Profiles []profile
	}{s.login, visible})
}

func (app *application) profilePage(w http.ResponseWriter, r *http.Request) {
	s, ok := app.signedIn(w, r)
	if !ok {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	id := r.PathValue("id")
	if !app.allowed(w, r, s, id) {
		return
	}
	for _, p := range app.profiles {
		if p.ID == id {
			app.render(w, http.StatusOK, "browser.html", p)
			return
		}
	}
}

func (app *application) allowed(w http.ResponseWriter, r *http.Request, s session, id string) bool {
	if app.proxies[id] == nil {
		http.NotFound(w, r)
		return false
	}
	ok, err := app.activeGrant(r.Context(), s, id)
	if err != nil {
		internalError(w, err)
		return false
	}
	if !ok {
		http.NotFound(w, r)
	}
	return ok
}

func (app *application) activeGrant(ctx context.Context, s session, id string) (bool, error) {
	var allowed bool
	err := app.db.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM sessions JOIN grants ON sessions.login = grants.login
			WHERE sessions.token_hash = ? AND sessions.expires_at > ? AND grants.profile = ?
		)
	`, s.hash[:], time.Now().Unix(), id).Scan(&allowed)
	return allowed, err
}

func (app *application) websocket(w http.ResponseWriter, r *http.Request) {
	s, ok := app.signedIn(w, r)
	if !ok {
		http.Error(w, "Войди, чтобы открыть браузер", http.StatusUnauthorized)
		return
	}
	if !app.sameOrigin(r) || !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		http.Error(w, "Подключение отклонено", http.StatusForbidden)
		return
	}
	id := r.PathValue("id")
	if !app.allowed(w, r, s, id) {
		return
	}

	ctx, cancel := context.WithDeadline(r.Context(), s.expires)
	defer cancel()
	go func() {
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if ok, err := app.activeGrant(ctx, s, id); err != nil || !ok {
					cancel()
					return
				}
			}
		}
	}()
	app.proxies[id].ServeHTTP(w, r.WithContext(ctx))
}

func internalError(w http.ResponseWriter, err error) {
	log.Printf("portal: %v", err)
	http.Error(w, "Ошибка сервера", http.StatusInternalServerError)
}
