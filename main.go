package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"syscall"
	"time"

	_ "github.com/mattn/go-sqlite3"
	"golang.org/x/crypto/bcrypt"
	"golang.org/x/term"
)

var identifier = regexp.MustCompile("^[a-z0-9][a-z0-9_-]{0,39}$")

type profile struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		log.Fatal(err)
	}
}

func run(args []string) error {
	if len(args) == 1 && args[0] == "browser" {
		return runBrowser()
	}
	if len(args) > 0 && args[0] != "user" {
		return errors.New("usage: tailbrowse [user -login NAME -profiles ID,ID]")
	}
	profiles, err := readProfiles(env("TAILBROWSE_PROFILES", "profiles.json"))
	if err != nil {
		return err
	}
	db, err := openDB(env("TAILBROWSE_DB", "tailbrowse.sqlite3"))
	if err != nil {
		return err
	}
	defer db.Close()
	if len(args) > 0 {
		return setUserCommand(db, profiles, args[1:])
	}

	origin, err := url.Parse(os.Getenv("TAILBROWSE_ORIGIN"))
	if err != nil || origin.Scheme != "https" || origin.Hostname() == "" || origin.User != nil ||
		origin.Path != "" || origin.RawQuery != "" || origin.ForceQuery || origin.Fragment != "" {
		return errors.New("TAILBROWSE_ORIGIN must be an HTTPS origin without a trailing slash")
	}
	app, err := newApplication(db, profiles, origin, env("TAILBROWSE_SOCKETS", "/profiles"), env("TAILBROWSE_NOVNC", "/usr/share/novnc"))
	if err != nil {
		return err
	}
	return serve(&http.Server{
		Addr:              env("TAILBROWSE_LISTEN", "127.0.0.1:8080"),
		Handler:           app.routes(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		IdleTimeout:       90 * time.Second,
	})
}

func serve(server *http.Server) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	server.BaseContext = func(_ net.Listener) context.Context { return ctx }
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdown)
	}()
	log.Printf("listening on %s", server.Addr)
	err := server.ListenAndServe()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func env(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func readProfiles(path string) ([]profile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var profiles []profile
	if err := json.Unmarshal(data, &profiles); err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(profiles))
	for _, p := range profiles {
		if !identifier.MatchString(p.ID) || strings.TrimSpace(p.Title) == "" || seen[p.ID] {
			return nil, fmt.Errorf("invalid or duplicate profile %q", p.ID)
		}
		seen[p.ID] = true
	}
	if len(profiles) == 0 {
		return nil, errors.New("configure at least one browser profile")
	}
	return profiles, nil
}

func openDB(path string) (*sql.DB, error) {
	// SQLite's busy timeout also covers a concurrent invocation of the user command.
	dsn := (&url.URL{Scheme: "file", Path: path, Opaque: path,
		RawQuery: "_busy_timeout=5000&_foreign_keys=on&_journal_mode=WAL"}).String()
	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`
		CREATE TABLE IF NOT EXISTS users (
			login TEXT PRIMARY KEY, password_hash BLOB NOT NULL
		);
		CREATE TABLE IF NOT EXISTS grants (
			login TEXT REFERENCES users(login) ON DELETE CASCADE,
			profile TEXT NOT NULL, PRIMARY KEY (login, profile)
		);
		CREATE TABLE IF NOT EXISTS sessions (
			token_hash BLOB PRIMARY KEY, login TEXT NOT NULL REFERENCES users(login) ON DELETE CASCADE,
			expires_at INTEGER NOT NULL
		);
	`)
	if err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func setUserCommand(db *sql.DB, profiles []profile, args []string) error {
	flags := flag.NewFlagSet("user", flag.ContinueOnError)
	login := flags.String("login", "", "account login")
	ids := flags.String("profiles", "", "comma-separated profile IDs")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if !identifier.MatchString(*login) || flags.NArg() != 0 {
		return errors.New("supply -login with a lowercase username and -profiles with profile IDs")
	}
	available := make(map[string]bool, len(profiles))
	for _, p := range profiles {
		available[p.ID] = true
	}
	requested := strings.Split(*ids, ",")
	assigned := make(map[string]bool, len(requested))
	for _, id := range requested {
		if !available[id] || assigned[id] {
			return fmt.Errorf("unknown or repeated profile %q", id)
		}
		assigned[id] = true
	}
	fmt.Fprint(os.Stderr, "Password: ")
	password, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return fmt.Errorf("read password from terminal: %w", err)
	}
	if len(password) < 12 || len(password) > 72 {
		return errors.New("password must be 12–72 bytes")
	}
	hash, err := bcrypt.GenerateFromPassword(password, bcrypt.DefaultCost)
	clear(password)
	if err != nil {
		return err
	}
	if err := storeUser(db, *login, hash, requested); err != nil {
		return err
	}
	fmt.Printf("Saved %s (%s)\n", *login, *ids)
	return nil
}

func storeUser(db *sql.DB, login string, hash []byte, profiles []string) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec("INSERT INTO users VALUES (?, ?) ON CONFLICT(login) DO UPDATE SET password_hash = excluded.password_hash", login, hash); err != nil {
		return err
	}
	if _, err = tx.Exec("DELETE FROM grants WHERE login = ?", login); err != nil {
		return err
	}
	for _, id := range profiles {
		if _, err = tx.Exec("INSERT INTO grants VALUES (?, ?)", login, id); err != nil {
			return err
		}
	}
	if _, err = tx.Exec("DELETE FROM sessions WHERE login = ?", login); err != nil {
		return err
	}
	return tx.Commit()
}
