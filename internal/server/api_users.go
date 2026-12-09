package server

import (
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/w0l6/better-screen-linux/internal/auth"
	"github.com/w0l6/better-screen-linux/internal/store"
)

var usernameRe = regexp.MustCompile(`^[a-z_][a-z0-9_.-]{0,31}$`)

type userInput struct {
	Username  *string   `json:"username"`
	Password  *string   `json:"password"`
	IsAdmin   *bool     `json:"is_admin"`
	CanLaunch *bool     `json:"can_launch"`
	LaunchAs  *[]string `json:"launch_as"`
	Disabled  *bool     `json:"disabled"`
}

func (s *Server) cleanLaunchAs(list []string) ([]string, string) {
	out := []string{}
	seen := map[string]bool{}
	for _, a := range list {
		a = strings.TrimSpace(a)
		if a == "" || seen[a] {
			continue
		}
		if a == "root" {
			return nil, "Seuls les administrateurs peuvent lancer des sessions en root."
		}
		if !s.users.Exists(a) {
			return nil, "L'utilisateur Linux " + a + " n'existe pas sur cette machine."
		}
		seen[a] = true
		out = append(out, a)
	}
	return out, ""
}

func (s *Server) loadUser(w http.ResponseWriter, r *http.Request) (store.User, bool) {
	id, ok := pathID(r)
	if !ok {
		writeError(w, http.StatusNotFound, "Utilisateur introuvable.")
		return store.User{}, false
	}
	u, err := s.st.UserByID(id)
	if err != nil {
		if !notFoundOr(w, err, "Utilisateur introuvable.") {
			s.internalError(w, err)
		}
		return u, false
	}
	return u, true
}

func (s *Server) handleListUsers(w http.ResponseWriter, r *http.Request) {
	users, err := s.st.ListUsers()
	if err != nil {
		s.internalError(w, err)
		return
	}
	if users == nil {
		users = []store.User{}
	}
	writeJSON(w, http.StatusOK, users)
}

func (s *Server) handleGetUser(w http.ResponseWriter, r *http.Request) {
	if u, ok := s.loadUser(w, r); ok {
		writeJSON(w, http.StatusOK, u)
	}
}

func (s *Server) handleCreateUser(w http.ResponseWriter, r *http.Request) {
	var in userInput
	if !readJSON(w, r, &in) {
		return
	}
	u := store.User{LaunchAs: []string{}}
	if in.Username != nil {
		u.Username = strings.TrimSpace(*in.Username)
	}
	if !usernameRe.MatchString(u.Username) {
		writeError(w, http.StatusBadRequest, "Le nom doit commencer par une lettre minuscule et ne contenir que des minuscules, chiffres, point, tiret ou souligné (32 caractères au plus).")
		return
	}
	password, generated := "", false
	if in.Password != nil && *in.Password != "" {
		password = *in.Password
		if err := auth.ValidatePassword(password); err != nil {
			writeError(w, http.StatusBadRequest, capitalize(err.Error())+".")
			return
		}
	} else {
		password, generated = auth.GeneratePassword(20), true
	}
	if in.IsAdmin != nil {
		u.IsAdmin = *in.IsAdmin
	}
	if in.CanLaunch != nil {
		u.CanLaunch = *in.CanLaunch
	}
	if in.LaunchAs != nil {
		list, msg := s.cleanLaunchAs(*in.LaunchAs)
		if msg != "" {
			writeError(w, http.StatusBadRequest, msg)
			return
		}
		u.LaunchAs = list
	}
	hash, err := auth.HashPassword(password)
	if err != nil {
		s.internalError(w, err)
		return
	}
	u.PassHash = hash
	if err := s.st.CreateUser(&u); err != nil {
		writeError(w, http.StatusConflict, capitalize(err.Error())+".")
		return
	}
	s.audit(r, "user_created", u.Username, "")
	out := map[string]any{"user": u}
	if generated {
		out["password"] = password
	}
	writeJSON(w, http.StatusCreated, out)
}

func (s *Server) handleUpdateUser(w http.ResponseWriter, r *http.Request) {
	u, ok := s.loadUser(w, r)
	if !ok {
		return
	}
	var in userInput
	if !readJSON(w, r, &in) {
		return
	}
	wasActiveAdmin := u.IsAdmin && !u.Disabled
	if in.IsAdmin != nil {
		u.IsAdmin = *in.IsAdmin
	}
	if in.CanLaunch != nil {
		u.CanLaunch = *in.CanLaunch
	}
	if in.Disabled != nil {
		if *in.Disabled && u.ID == currentUser(r).ID {
			writeError(w, http.StatusConflict, "Vous ne pouvez pas désactiver votre propre compte.")
			return
		}
		u.Disabled = *in.Disabled
	}
	if in.LaunchAs != nil {
		list, msg := s.cleanLaunchAs(*in.LaunchAs)
		if msg != "" {
			writeError(w, http.StatusBadRequest, msg)
			return
		}
		u.LaunchAs = list
	}
	if wasActiveAdmin && (!u.IsAdmin || u.Disabled) {
		if n, _ := s.st.CountActiveAdmins(); n <= 1 {
			writeError(w, http.StatusConflict, "Il doit rester au moins un administrateur actif.")
			return
		}
	}
	if err := s.st.UpdateUser(u); err != nil {
		s.internalError(w, err)
		return
	}
	if u.Disabled {
		s.st.DeleteUserWebSessions(u.ID, "")
	}
	s.audit(r, "user_updated", u.Username, "")
	writeJSON(w, http.StatusOK, u)
}

func (s *Server) handleDeleteUser(w http.ResponseWriter, r *http.Request) {
	u, ok := s.loadUser(w, r)
	if !ok {
		return
	}
	if u.ID == currentUser(r).ID {
		writeError(w, http.StatusConflict, "Vous ne pouvez pas supprimer votre propre compte.")
		return
	}
	if u.IsAdmin && !u.Disabled {
		if n, _ := s.st.CountActiveAdmins(); n <= 1 {
			writeError(w, http.StatusConflict, "Il doit rester au moins un administrateur actif.")
			return
		}
	}
	if err := s.st.DeleteUser(u.ID); err != nil {
		s.internalError(w, err)
		return
	}
	s.audit(r, "user_deleted", u.Username, "")
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleResetPassword génère un nouveau mot de passe, affiché une seule fois.
func (s *Server) handleResetPassword(w http.ResponseWriter, r *http.Request) {
	u, ok := s.loadUser(w, r)
	if !ok {
		return
	}
	password := auth.GeneratePassword(20)
	hash, err := auth.HashPassword(password)
	if err != nil {
		s.internalError(w, err)
		return
	}
	if err := s.st.SetPassword(u.ID, hash); err != nil {
		s.internalError(w, err)
		return
	}
	except := ""
	if u.ID == currentUser(r).ID {
		except = currentToken(r)
	}
	s.st.DeleteUserWebSessions(u.ID, except)
	s.audit(r, "password_reset", u.Username, "")
	writeJSON(w, http.StatusOK, map[string]string{"password": password})
}

func (s *Server) handleGetGrants(w http.ResponseWriter, r *http.Request) {
	u, ok := s.loadUser(w, r)
	if !ok {
		return
	}
	grants, err := s.st.GrantsForUser(u.ID)
	if err != nil {
		s.internalError(w, err)
		return
	}
	if grants == nil {
		grants = []store.Grant{}
	}
	writeJSON(w, http.StatusOK, grants)
}

func (s *Server) handleSetGrant(w http.ResponseWriter, r *http.Request) {
	u, ok := s.loadUser(w, r)
	if !ok {
		return
	}
	var in struct {
		SessionID int64 `json:"session_id"`
		Level     int   `json:"level"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.Level < store.LevelNone || in.Level > store.LevelControl {
		writeError(w, http.StatusBadRequest, "Niveau d'accès inconnu.")
		return
	}
	target := "toutes les sessions"
	if in.SessionID != store.AllSessions {
		x, err := s.st.SessionByID(in.SessionID)
		if err != nil {
			if !notFoundOr(w, err, "Session introuvable.") {
				s.internalError(w, err)
			}
			return
		}
		target = x.Name
	}
	if err := s.st.SetGrant(u.ID, in.SessionID, in.Level); err != nil {
		s.internalError(w, err)
		return
	}
	s.audit(r, "grant_changed", u.Username, target+" → niveau "+strconv.Itoa(in.Level))
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleAudit(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	entries, err := s.st.ListAudit(limit)
	if err != nil {
		s.internalError(w, err)
		return
	}
	if entries == nil {
		entries = []store.AuditEntry{}
	}
	writeJSON(w, http.StatusOK, entries)
}
