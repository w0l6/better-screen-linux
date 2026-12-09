package server

import (
	"fmt"
	"math"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/w0l6/better-screen-linux/internal/auth"
	"github.com/w0l6/better-screen-linux/internal/store"
)

const badCredentials = "Nom d'utilisateur ou mot de passe incorrect."

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	in.Username = strings.TrimSpace(in.Username)
	ip := clientIP(r).String()
	ipKey, userKey := "ip:"+ip, "user:"+strings.ToLower(in.Username)
	for _, k := range []string{ipKey, userKey} {
		var blocked bool
		var until time.Time
		if k == ipKey {
			blocked, until = s.ipLimit.Blocked(k)
		} else {
			blocked, until = s.userLimit.Blocked(k)
		}
		if blocked {
			min := int(math.Ceil(time.Until(until).Minutes()))
			writeError(w, http.StatusTooManyRequests, fmt.Sprintf("Trop de tentatives. Réessayez dans %d min.", min))
			return
		}
	}

	u, err := s.st.UserByName(in.Username)
	ok := false
	if err == nil {
		ok = auth.VerifyPassword(u.PassHash, in.Password)
	} else {
		auth.BurnTime(in.Password)
	}
	if !ok || u.Disabled {
		s.ipLimit.Fail(ipKey)
		s.userLimit.Fail(userKey)
		s.st.Audit(in.Username, ip, "login_failed", "", "")
		writeError(w, http.StatusUnauthorized, badCredentials)
		return
	}
	s.ipLimit.Reset(ipKey)
	s.userLimit.Reset(userKey)

	token, hash := auth.NewToken()
	if err := s.st.CreateWebSession(hash, u.ID, ip); err != nil {
		s.internalError(w, err)
		return
	}
	s.st.TouchLogin(u.ID)
	s.st.Audit(u.Username, ip, "login", "", "")
	setCookie(w, token)
	writeJSON(w, http.StatusOK, map[string]any{"user": u})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(cookieName); err == nil {
		s.st.DeleteWebSession(auth.HashToken(c.Value))
	}
	clearCookie(w)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"user":     currentUser(r),
		"hostname": s.hostname,
		"version":  s.version,
	})
}

func (s *Server) handleMyPassword(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Current string `json:"current"`
		New     string `json:"new"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	u := currentUser(r)
	if !auth.VerifyPassword(u.PassHash, in.Current) {
		writeError(w, http.StatusBadRequest, "Le mot de passe actuel est incorrect.")
		return
	}
	if err := auth.ValidatePassword(in.New); err != nil {
		writeError(w, http.StatusBadRequest, capitalize(err.Error())+".")
		return
	}
	hash, err := auth.HashPassword(in.New)
	if err != nil {
		s.internalError(w, err)
		return
	}
	if err := s.st.SetPassword(u.ID, hash); err != nil {
		s.internalError(w, err)
		return
	}
	s.st.DeleteUserWebSessions(u.ID, currentToken(r))
	s.audit(r, "password_changed", u.Username, "")
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleSystem(w http.ResponseWriter, r *http.Request) {
	sessions, _ := s.st.ListSessions()
	u := currentUser(r)
	counts := map[string]int{}
	for _, x := range sessions {
		if s.st.Level(u, x.ID) >= store.LevelView {
			counts[x.State]++
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"hostname":        s.hostname,
		"version":         s.version,
		"daemon_started":  s.startedAt,
		"machine_booted":  bootTime(),
		"allowed_subnets": s.cfg.AllowedSubnets,
		"listen":          s.cfg.Listen,
		"counts":          counts,
	})
}

func (s *Server) handleLinuxUsers(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	switch {
	case u.IsAdmin:
		writeJSON(w, http.StatusOK, s.users.Names())
	case u.CanLaunch:
		writeJSON(w, http.StatusOK, u.LaunchAs)
	default:
		writeError(w, http.StatusForbidden, "Vous ne pouvez pas créer de session.")
	}
}

// bootTime lit l'heure de démarrage de la machine dans /proc/stat.
func bootTime() *time.Time {
	b, err := os.ReadFile("/proc/stat")
	if err != nil {
		return nil
	}
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "btime "); ok {
			if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil {
				t := time.Unix(n, 0)
				return &t
			}
		}
	}
	return nil
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	r := []rune(s)
	return strings.ToUpper(string(r[0])) + string(r[1:])
}
