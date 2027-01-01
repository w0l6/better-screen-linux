// Package server sert l'interface web, l'API REST et les WebSockets des
// terminaux.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"syscall"
	"time"

	"github.com/w0l6/better-screen-linux/internal/auth"
	"github.com/w0l6/better-screen-linux/internal/config"
	"github.com/w0l6/better-screen-linux/internal/store"
	"github.com/w0l6/better-screen-linux/internal/supervisor"
)

const (
	cookieName  = "bscreen"
	idleTimeout = 12 * time.Hour
	cookieLife  = 7 * 24 * time.Hour
)

// Supervisor est ce dont le serveur a besoin pour piloter les sessions.
type Supervisor interface {
	Start(id int64) error
	Stop(id int64) error
	Restart(id int64) error
	Running(id int64) bool
	Input(id int64, data []byte) error
	Resize(id int64, cols, rows int) error
	Signal(id int64, sig syscall.Signal) error
	Clear(id int64) error
	Subscribe(id int64) (*supervisor.Sub, []byte)
	Unsubscribe(id int64, s *supervisor.Sub)
	Forget(id int64)
}

// LinuxUsers liste les comptes Linux utilisables pour lancer une session ;
// remplaçable dans les tests.
type LinuxUsers interface {
	Exists(name string) bool
	Names() []string
}

type Server struct {
	cfg       config.Config
	st        *store.Store
	sup       Supervisor
	users     LinuxUsers
	static    fs.FS
	version   string
	hostname  string
	startedAt time.Time
	allowed   []*net.IPNet
	ipLimit   *auth.Limiter
	userLimit *auth.Limiter
}

func New(cfg config.Config, st *store.Store, sup Supervisor, users LinuxUsers, static fs.FS, version string) *Server {
	host, _ := os.Hostname()
	s := &Server{
		cfg: cfg, st: st, sup: sup, users: users, static: static, version: version,
		hostname:  host,
		startedAt: time.Now(),
		ipLimit:   auth.NewLimiter(5, 15*time.Minute, 15*time.Minute),
		userLimit: auth.NewLimiter(5, 15*time.Minute, 15*time.Minute),
	}
	for _, c := range cfg.AllowedSubnets {
		if _, n, err := net.ParseCIDR(c); err == nil {
			s.allowed = append(s.allowed, n)
		}
	}
	return s
}

// Handler renvoie le routeur HTTP complet.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("POST /api/auth/login", s.handleLogin)
	mux.HandleFunc("POST /api/auth/logout", s.handleLogout)

	mux.Handle("GET /api/me", s.authed(s.handleMe))
	mux.Handle("POST /api/me/password", s.authed(s.handleMyPassword))
	mux.Handle("GET /api/system", s.authed(s.handleSystem))
	mux.Handle("GET /api/linux-users", s.authed(s.handleLinuxUsers))

	mux.Handle("GET /api/sessions", s.authed(s.handleListSessions))
	mux.Handle("POST /api/sessions", s.authed(s.handleCreateSession))
	mux.Handle("GET /api/sessions/{id}", s.authed(s.handleGetSession))
	mux.Handle("PATCH /api/sessions/{id}", s.authed(s.handleUpdateSession))
	mux.Handle("DELETE /api/sessions/{id}", s.authed(s.handleDeleteSession))
	mux.Handle("POST /api/sessions/{id}/{action}", s.authed(s.handleSessionAction))
	mux.Handle("GET /api/sessions/{id}/scrollback", s.authed(s.handleScrollback))

	mux.Handle("GET /api/users", s.admin(s.handleListUsers))
	mux.Handle("POST /api/users", s.admin(s.handleCreateUser))
	mux.Handle("GET /api/users/{id}", s.admin(s.handleGetUser))
	mux.Handle("PATCH /api/users/{id}", s.admin(s.handleUpdateUser))
	mux.Handle("DELETE /api/users/{id}", s.admin(s.handleDeleteUser))
	mux.Handle("POST /api/users/{id}/password", s.admin(s.handleResetPassword))
	mux.Handle("GET /api/users/{id}/grants", s.admin(s.handleGetGrants))
	mux.Handle("PUT /api/users/{id}/grants", s.admin(s.handleSetGrant))
	mux.Handle("GET /api/audit", s.admin(s.handleAudit))

	mux.Handle("GET /ws/sessions/{id}", s.authed(s.handleWS))

	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "Cette adresse d'API n'existe pas.")
	})
	if s.static != nil {
		files := http.FileServer(http.FS(s.static))
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				http.Error(w, "Méthode non autorisée.", http.StatusMethodNotAllowed)
				return
			}
			files.ServeHTTP(w, r)
		})
	}
	return s.secure(mux)
}

// ---------- intergiciels ----------

type ctxKey int

const (
	keyUser ctxKey = iota
	keyToken
)

// secure filtre les IP, vérifie l'origine des requêtes qui modifient et pose
// les en-têtes de sécurité.
func (s *Server) secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip := clientIP(r)
		if !s.ipAllowed(ip) {
			http.Error(w, "bscreen n'est accessible que depuis le réseau local.", http.StatusForbidden)
			return
		}
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self' ws: wss:; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if !sameOrigin(r) {
				writeError(w, http.StatusForbidden, "Requête refusée : origine inconnue.")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func sameOrigin(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" {
		return false
	}
	u, err := url.Parse(o)
	return err == nil && u.Host == r.Host
}

func clientIP(r *http.Request) net.IP {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	return net.ParseIP(host)
}

func (s *Server) ipAllowed(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if !s.cfg.PrivateOnly {
		return true
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() {
		return true
	}
	for _, n := range s.allowed {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// authed exige une connexion valide.
func (s *Server) authed(h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(cookieName)
		if err != nil || c.Value == "" {
			writeError(w, http.StatusUnauthorized, "Connectez-vous pour continuer.")
			return
		}
		hash := auth.HashToken(c.Value)
		ws, err := s.st.WebSession(hash, idleTimeout)
		if err != nil {
			clearCookie(w)
			writeError(w, http.StatusUnauthorized, "Votre connexion a expiré. Reconnectez-vous.")
			return
		}
		u, err := s.st.UserByID(ws.UserID)
		if err != nil || u.Disabled {
			s.st.DeleteWebSession(hash)
			clearCookie(w)
			writeError(w, http.StatusUnauthorized, "Ce compte n'est plus actif.")
			return
		}
		ctx := context.WithValue(r.Context(), keyUser, u)
		ctx = context.WithValue(ctx, keyToken, hash)
		h(w, r.WithContext(ctx))
	})
}

// admin exige un administrateur.
func (s *Server) admin(h http.HandlerFunc) http.Handler {
	return s.authed(func(w http.ResponseWriter, r *http.Request) {
		if !currentUser(r).IsAdmin {
			writeError(w, http.StatusForbidden, "Réservé aux administrateurs.")
			return
		}
		h(w, r)
	})
}

func currentUser(r *http.Request) store.User {
	u, _ := r.Context().Value(keyUser).(store.User)
	return u
}

func currentToken(r *http.Request) string {
	t, _ := r.Context().Value(keyToken).(string)
	return t
}

// ---------- utilitaires ----------

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "Requête illisible.")
		return false
	}
	return true
}

func pathID(r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id, err == nil && id > 0
}

func (s *Server) audit(r *http.Request, action, target, detail string) {
	ip := ""
	if x := clientIP(r); x != nil {
		ip = x.String()
	}
	s.st.Audit(currentUser(r).Username, ip, action, target, detail)
}

func (s *Server) internalError(w http.ResponseWriter, err error) {
	log.Printf("erreur interne : %v", err)
	writeError(w, http.StatusInternalServerError, "Erreur interne du serveur. Consultez journalctl -u bscreen.")
}

func notFoundOr(w http.ResponseWriter, err error, msg string) bool {
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, msg)
		return true
	}
	return false
}

func setCookie(w http.ResponseWriter, token string) {
	http.SetCookie(w, &http.Cookie{
		Name: cookieName, Value: token, Path: "/",
		MaxAge: int(cookieLife.Seconds()), HttpOnly: true, SameSite: http.SameSiteStrictMode,
	})
}

func clearCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteStrictMode})
}

// PurgeLoop efface régulièrement les connexions expirées.
func (s *Server) PurgeLoop(ctx context.Context) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		s.st.PurgeWebSessions(idleTimeout)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
