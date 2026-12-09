// Package store garde l'état durable de bscreen dans SQLite : comptes,
// sessions, droits, connexions web, journal d'audit.
package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// Niveaux d'accès à une session. Chaque niveau inclut les précédents.
const (
	LevelNone    = 0
	LevelView    = 1 // voir la session dans la liste
	LevelRead    = 2 // regarder le terminal
	LevelWrite   = 3 // taper dans le terminal
	LevelControl = 4 // démarrer, arrêter, modifier, supprimer
)

// AllSessions est l'identifiant de session utilisé par un droit qui vaut pour
// toutes les sessions, y compris celles créées plus tard.
const AllSessions int64 = 0

// Politiques de redémarrage.
const (
	RestartNever     = "never"
	RestartOnFailure = "on-failure"
	RestartAlways    = "always"
)

// États d'une session.
const (
	StateStopped    = "stopped"    // arrêtée par quelqu'un, ou jamais lancée
	StateRunning    = "running"    // le programme tourne
	StateExited     = "exited"     // le programme s'est terminé (code 0, ou pas de relance prévue)
	StateRestarting = "restarting" // le programme a planté, relance prévue
	StateCrashloop  = "crashloop"  // trop d'échecs d'affilée, relances suspendues
)

var ErrNotFound = errors.New("introuvable")

type User struct {
	ID        int64      `json:"id"`
	Username  string     `json:"username"`
	PassHash  string     `json:"-"`
	IsAdmin   bool       `json:"is_admin"`
	CanLaunch bool       `json:"can_launch"`
	LaunchAs  []string   `json:"launch_as"`
	Disabled  bool       `json:"disabled"`
	CreatedAt time.Time  `json:"created_at"`
	LastLogin *time.Time `json:"last_login,omitempty"`
}

type Session struct {
	ID         int64      `json:"id"`
	Name       string     `json:"name"`
	Command    string     `json:"command"`
	Cwd        string     `json:"cwd"`
	RunAs      string     `json:"run_as"`
	Env        []string   `json:"env"`
	Restart    string     `json:"restart"`
	Autostart  bool       `json:"autostart"`
	Scrollback int        `json:"scrollback_mb"`
	CreatedBy  int64      `json:"created_by"`
	CreatedAt  time.Time  `json:"created_at"`
	State      string     `json:"state"`
	ExitCode   *int       `json:"exit_code,omitempty"`
	PID        int        `json:"pid,omitempty"`
	StartedAt  *time.Time `json:"started_at,omitempty"`
}

type Grant struct {
	UserID    int64 `json:"user_id"`
	SessionID int64 `json:"session_id"`
	Level     int   `json:"level"`
}

type WebSession struct {
	UserID   int64
	Created  time.Time
	LastSeen time.Time
}

type AuditEntry struct {
	ID     int64     `json:"id"`
	Time   time.Time `json:"time"`
	User   string    `json:"user"`
	IP     string    `json:"ip"`
	Action string    `json:"action"`
	Target string    `json:"target"`
	Detail string    `json:"detail"`
}

type Store struct {
	db *sql.DB
}

const schema = `
CREATE TABLE IF NOT EXISTS users (
	id         INTEGER PRIMARY KEY,
	username   TEXT NOT NULL UNIQUE,
	pass_hash  TEXT NOT NULL,
	is_admin   INTEGER NOT NULL DEFAULT 0,
	can_launch INTEGER NOT NULL DEFAULT 0,
	launch_as  TEXT NOT NULL DEFAULT '[]',
	disabled   INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL,
	last_login INTEGER
);
CREATE TABLE IF NOT EXISTS sessions (
	id         INTEGER PRIMARY KEY,
	name       TEXT NOT NULL UNIQUE,
	command    TEXT NOT NULL DEFAULT '',
	cwd        TEXT NOT NULL DEFAULT '',
	run_as     TEXT NOT NULL,
	env        TEXT NOT NULL DEFAULT '[]',
	restart    TEXT NOT NULL DEFAULT 'on-failure',
	autostart  INTEGER NOT NULL DEFAULT 1,
	scrollback INTEGER NOT NULL DEFAULT 5,
	created_by INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL,
	state      TEXT NOT NULL DEFAULT 'stopped',
	exit_code  INTEGER,
	pid        INTEGER NOT NULL DEFAULT 0,
	started_at INTEGER
);
CREATE TABLE IF NOT EXISTS grants (
	user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	session_id INTEGER NOT NULL,
	level      INTEGER NOT NULL,
	PRIMARY KEY (user_id, session_id)
);
CREATE TABLE IF NOT EXISTS web_sessions (
	token_hash TEXT PRIMARY KEY,
	user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	created_at INTEGER NOT NULL,
	last_seen  INTEGER NOT NULL,
	ip         TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS audit (
	id     INTEGER PRIMARY KEY,
	ts     INTEGER NOT NULL,
	user   TEXT NOT NULL DEFAULT '',
	ip     TEXT NOT NULL DEFAULT '',
	action TEXT NOT NULL,
	target TEXT NOT NULL DEFAULT '',
	detail TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS meta (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
`

// Open ouvre (et crée si besoin) la base.
func Open(path string) (*Store, error) {
	dsn := "file:" + path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("création du schéma : %w", err)
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

// ---------- utilitaires ----------

func now() int64 { return time.Now().Unix() }

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func tptr(v sql.NullInt64) *time.Time {
	if !v.Valid {
		return nil
	}
	t := time.Unix(v.Int64, 0)
	return &t
}

func jsonList(v []string) string {
	if v == nil {
		v = []string{}
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func parseList(s string) []string {
	var v []string
	_ = json.Unmarshal([]byte(s), &v)
	if v == nil {
		v = []string{}
	}
	return v
}

type scanner interface{ Scan(...any) error }

// ---------- utilisateurs ----------

const userCols = `id, username, pass_hash, is_admin, can_launch, launch_as, disabled, created_at, last_login`

func scanUser(r scanner) (User, error) {
	var u User
	var isAdmin, canLaunch, disabled int
	var launchAs string
	var created int64
	var last sql.NullInt64
	err := r.Scan(&u.ID, &u.Username, &u.PassHash, &isAdmin, &canLaunch, &launchAs, &disabled, &created, &last)
	if errors.Is(err, sql.ErrNoRows) {
		return u, ErrNotFound
	}
	if err != nil {
		return u, err
	}
	u.IsAdmin, u.CanLaunch, u.Disabled = isAdmin == 1, canLaunch == 1, disabled == 1
	u.LaunchAs = parseList(launchAs)
	u.CreatedAt = time.Unix(created, 0)
	u.LastLogin = tptr(last)
	return u, nil
}

func (s *Store) CreateUser(u *User) error {
	res, err := s.db.Exec(`INSERT INTO users (username, pass_hash, is_admin, can_launch, launch_as, disabled, created_at) VALUES (?,?,?,?,?,?,?)`,
		u.Username, u.PassHash, b2i(u.IsAdmin), b2i(u.CanLaunch), jsonList(u.LaunchAs), b2i(u.Disabled), now())
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return fmt.Errorf("le nom %q est déjà pris", u.Username)
		}
		return err
	}
	u.ID, _ = res.LastInsertId()
	return nil
}

func (s *Store) UserByID(id int64) (User, error) {
	return scanUser(s.db.QueryRow(`SELECT `+userCols+` FROM users WHERE id = ?`, id))
}

func (s *Store) UserByName(name string) (User, error) {
	return scanUser(s.db.QueryRow(`SELECT `+userCols+` FROM users WHERE username = ?`, name))
}

func (s *Store) ListUsers() ([]User, error) {
	rows, err := s.db.Query(`SELECT ` + userCols + ` FROM users ORDER BY is_admin DESC, username`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// UpdateUser enregistre les champs modifiables (pas le mot de passe).
func (s *Store) UpdateUser(u User) error {
	_, err := s.db.Exec(`UPDATE users SET is_admin=?, can_launch=?, launch_as=?, disabled=? WHERE id=?`,
		b2i(u.IsAdmin), b2i(u.CanLaunch), jsonList(u.LaunchAs), b2i(u.Disabled), u.ID)
	return err
}

func (s *Store) SetPassword(id int64, hash string) error {
	_, err := s.db.Exec(`UPDATE users SET pass_hash=? WHERE id=?`, hash, id)
	return err
}

func (s *Store) TouchLogin(id int64) {
	_, _ = s.db.Exec(`UPDATE users SET last_login=? WHERE id=?`, now(), id)
}

func (s *Store) DeleteUser(id int64) error {
	_, err := s.db.Exec(`DELETE FROM users WHERE id=?`, id)
	return err
}

// CountActiveAdmins compte les administrateurs non désactivés.
func (s *Store) CountActiveAdmins() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM users WHERE is_admin=1 AND disabled=0`).Scan(&n)
	return n, err
}

// ---------- sessions ----------

const sessionCols = `id, name, command, cwd, run_as, env, restart, autostart, scrollback, created_by, created_at, state, exit_code, pid, started_at`

func scanSession(r scanner) (Session, error) {
	var x Session
	var env string
	var autostart int
	var created int64
	var exit sql.NullInt64
	var started sql.NullInt64
	err := r.Scan(&x.ID, &x.Name, &x.Command, &x.Cwd, &x.RunAs, &env, &x.Restart, &autostart, &x.Scrollback,
		&x.CreatedBy, &created, &x.State, &exit, &x.PID, &started)
	if errors.Is(err, sql.ErrNoRows) {
		return x, ErrNotFound
	}
	if err != nil {
		return x, err
	}
	x.Env = parseList(env)
	x.Autostart = autostart == 1
	x.CreatedAt = time.Unix(created, 0)
	if exit.Valid {
		c := int(exit.Int64)
		x.ExitCode = &c
	}
	x.StartedAt = tptr(started)
	return x, nil
}

func (s *Store) CreateSession(x *Session) error {
	res, err := s.db.Exec(`INSERT INTO sessions (name, command, cwd, run_as, env, restart, autostart, scrollback, created_by, created_at, state) VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
		x.Name, x.Command, x.Cwd, x.RunAs, jsonList(x.Env), x.Restart, b2i(x.Autostart), x.Scrollback, x.CreatedBy, now(), StateStopped)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return fmt.Errorf("une session %q existe déjà", x.Name)
		}
		return err
	}
	x.ID, _ = res.LastInsertId()
	x.State = StateStopped
	return nil
}

func (s *Store) SessionByID(id int64) (Session, error) {
	return scanSession(s.db.QueryRow(`SELECT `+sessionCols+` FROM sessions WHERE id=?`, id))
}

func (s *Store) SessionByName(name string) (Session, error) {
	return scanSession(s.db.QueryRow(`SELECT `+sessionCols+` FROM sessions WHERE name=?`, name))
}

func (s *Store) ListSessions() ([]Session, error) {
	rows, err := s.db.Query(`SELECT ` + sessionCols + ` FROM sessions ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Session
	for rows.Next() {
		x, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// UpdateSessionConfig enregistre la configuration (pas l'état d'exécution).
func (s *Store) UpdateSessionConfig(x Session) error {
	_, err := s.db.Exec(`UPDATE sessions SET name=?, command=?, cwd=?, run_as=?, env=?, restart=?, autostart=?, scrollback=? WHERE id=?`,
		x.Name, x.Command, x.Cwd, x.RunAs, jsonList(x.Env), x.Restart, b2i(x.Autostart), x.Scrollback, x.ID)
	if err != nil && strings.Contains(err.Error(), "UNIQUE") {
		return fmt.Errorf("une session %q existe déjà", x.Name)
	}
	return err
}

// SetSessionState enregistre l'état d'exécution.
func (s *Store) SetSessionState(id int64, state string, pid int, started *time.Time, exit *int) error {
	var st, ex any
	if started != nil {
		st = started.Unix()
	}
	if exit != nil {
		ex = *exit
	}
	_, err := s.db.Exec(`UPDATE sessions SET state=?, pid=?, started_at=?, exit_code=? WHERE id=?`, state, pid, st, ex, id)
	return err
}

func (s *Store) DeleteSession(id int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM grants WHERE session_id=?`, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM sessions WHERE id=?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

// ---------- droits ----------

func (s *Store) SetGrant(userID, sessionID int64, level int) error {
	if level <= LevelNone {
		_, err := s.db.Exec(`DELETE FROM grants WHERE user_id=? AND session_id=?`, userID, sessionID)
		return err
	}
	_, err := s.db.Exec(`INSERT INTO grants (user_id, session_id, level) VALUES (?,?,?)
		ON CONFLICT(user_id, session_id) DO UPDATE SET level=excluded.level`, userID, sessionID, level)
	return err
}

func (s *Store) GrantsForUser(userID int64) ([]Grant, error) {
	rows, err := s.db.Query(`SELECT user_id, session_id, level FROM grants WHERE user_id=?`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Grant
	for rows.Next() {
		var g Grant
		if err := rows.Scan(&g.UserID, &g.SessionID, &g.Level); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// Level renvoie le niveau d'accès effectif d'un utilisateur à une session :
// le plus haut entre son droit sur cette session et son droit sur toutes.
// Un administrateur a toujours le contrôle ; un compte désactivé, rien.
func (s *Store) Level(u User, sessionID int64) int {
	if u.Disabled {
		return LevelNone
	}
	if u.IsAdmin {
		return LevelControl
	}
	var lvl sql.NullInt64
	_ = s.db.QueryRow(`SELECT MAX(level) FROM grants WHERE user_id=? AND session_id IN (?, ?)`, u.ID, sessionID, AllSessions).Scan(&lvl)
	if !lvl.Valid {
		return LevelNone
	}
	return int(lvl.Int64)
}

// ---------- connexions web ----------

func (s *Store) CreateWebSession(tokenHash string, userID int64, ip string) error {
	t := now()
	_, err := s.db.Exec(`INSERT INTO web_sessions (token_hash, user_id, created_at, last_seen, ip) VALUES (?,?,?,?,?)`, tokenHash, userID, t, t, ip)
	return err
}

// WebSession renvoie la connexion et met à jour sa dernière activité, si elle
// n'a pas expiré faute d'activité depuis idle.
func (s *Store) WebSession(tokenHash string, idle time.Duration) (WebSession, error) {
	var w WebSession
	var created, last int64
	err := s.db.QueryRow(`SELECT user_id, created_at, last_seen FROM web_sessions WHERE token_hash=?`, tokenHash).Scan(&w.UserID, &created, &last)
	if errors.Is(err, sql.ErrNoRows) {
		return w, ErrNotFound
	}
	if err != nil {
		return w, err
	}
	w.Created, w.LastSeen = time.Unix(created, 0), time.Unix(last, 0)
	if time.Since(w.LastSeen) > idle {
		_, _ = s.db.Exec(`DELETE FROM web_sessions WHERE token_hash=?`, tokenHash)
		return w, ErrNotFound
	}
	if time.Since(w.LastSeen) > time.Minute {
		_, _ = s.db.Exec(`UPDATE web_sessions SET last_seen=? WHERE token_hash=?`, now(), tokenHash)
	}
	return w, nil
}

func (s *Store) DeleteWebSession(tokenHash string) {
	_, _ = s.db.Exec(`DELETE FROM web_sessions WHERE token_hash=?`, tokenHash)
}

// DeleteUserWebSessions ferme toutes les connexions d'un utilisateur, sauf
// exceptHash (vide pour toutes).
func (s *Store) DeleteUserWebSessions(userID int64, exceptHash string) {
	_, _ = s.db.Exec(`DELETE FROM web_sessions WHERE user_id=? AND token_hash<>?`, userID, exceptHash)
}

func (s *Store) PurgeWebSessions(idle time.Duration) {
	_, _ = s.db.Exec(`DELETE FROM web_sessions WHERE last_seen < ?`, time.Now().Add(-idle).Unix())
}

// ---------- audit ----------

func (s *Store) Audit(user, ip, action, target, detail string) {
	_, _ = s.db.Exec(`INSERT INTO audit (ts, user, ip, action, target, detail) VALUES (?,?,?,?,?,?)`, now(), user, ip, action, target, detail)
	// Garde les 10 000 dernières entrées.
	_, _ = s.db.Exec(`DELETE FROM audit WHERE id <= (SELECT MAX(id) FROM audit) - 10000`)
}

func (s *Store) ListAudit(limit int) ([]AuditEntry, error) {
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	rows, err := s.db.Query(`SELECT id, ts, user, ip, action, target, detail FROM audit ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AuditEntry
	for rows.Next() {
		var a AuditEntry
		var ts int64
		if err := rows.Scan(&a.ID, &ts, &a.User, &a.IP, &a.Action, &a.Target, &a.Detail); err != nil {
			return nil, err
		}
		a.Time = time.Unix(ts, 0)
		out = append(out, a)
	}
	return out, rows.Err()
}

// ---------- méta ----------

func (s *Store) Meta(key string) string {
	var v string
	_ = s.db.QueryRow(`SELECT value FROM meta WHERE key=?`, key).Scan(&v)
	return v
}

func (s *Store) SetMeta(key, value string) error {
	_, err := s.db.Exec(`INSERT INTO meta (key, value) VALUES (?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	return err
}
