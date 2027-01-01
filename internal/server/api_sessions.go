package server

import (
	"errors"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/w0l6/better-screen-linux/internal/store"
)

var (
	sessionNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	envKeyRe      = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
)

// sessionView est une session vue par un utilisateur : on y ajoute son niveau
// d'accès.
type sessionView struct {
	store.Session
	Level int `json:"level"`
}

func (s *Server) view(u store.User, x store.Session) sessionView {
	return sessionView{Session: x, Level: s.st.Level(u, x.ID)}
}

// loadSession charge la session de l'URL et vérifie le niveau d'accès. Une
// session invisible pour l'utilisateur répond « introuvable ».
func (s *Server) loadSession(w http.ResponseWriter, r *http.Request, need int) (store.Session, int, bool) {
	id, ok := pathID(r)
	if !ok {
		writeError(w, http.StatusNotFound, "Session introuvable.")
		return store.Session{}, 0, false
	}
	x, err := s.st.SessionByID(id)
	if err != nil {
		if !notFoundOr(w, err, "Session introuvable.") {
			s.internalError(w, err)
		}
		return x, 0, false
	}
	lvl := s.st.Level(currentUser(r), id)
	if lvl < store.LevelView {
		writeError(w, http.StatusNotFound, "Session introuvable.")
		return x, lvl, false
	}
	if lvl < need {
		writeError(w, http.StatusForbidden, levelMessage(need))
		return x, lvl, false
	}
	return x, lvl, true
}

func levelMessage(need int) string {
	switch need {
	case store.LevelRead:
		return "Vous n'avez pas le droit de lire cette session."
	case store.LevelWrite:
		return "Vous n'avez pas le droit d'écrire dans cette session."
	default:
		return "Vous n'avez pas le droit de contrôler cette session."
	}
}

func (s *Server) handleListSessions(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	all, err := s.st.ListSessions()
	if err != nil {
		s.internalError(w, err)
		return
	}
	out := []sessionView{}
	for _, x := range all {
		if v := s.view(u, x); v.Level >= store.LevelView {
			out = append(out, v)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleGetSession(w http.ResponseWriter, r *http.Request) {
	x, lvl, ok := s.loadSession(w, r, store.LevelView)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, sessionView{Session: x, Level: lvl})
}

type sessionInput struct {
	Name       *string   `json:"name"`
	Command    *string   `json:"command"`
	Cwd        *string   `json:"cwd"`
	RunAs      *string   `json:"run_as"`
	Env        *[]string `json:"env"`
	Restart    *string   `json:"restart"`
	Autostart  *bool     `json:"autostart"`
	Scrollback *int      `json:"scrollback_mb"`
	Start      *bool     `json:"start"`
}

// apply recopie les champs fournis et valide le résultat.
func (in sessionInput) apply(x *store.Session) error {
	if in.Name != nil {
		x.Name = strings.TrimSpace(*in.Name)
	}
	if in.Command != nil {
		x.Command = strings.TrimSpace(*in.Command)
	}
	if in.Cwd != nil {
		x.Cwd = strings.TrimSpace(*in.Cwd)
	}
	if in.RunAs != nil {
		x.RunAs = strings.TrimSpace(*in.RunAs)
	}
	if in.Env != nil {
		x.Env = []string{}
		for _, e := range *in.Env {
			if e = strings.TrimSpace(e); e != "" {
				x.Env = append(x.Env, e)
			}
		}
	}
	if in.Restart != nil {
		x.Restart = *in.Restart
	}
	if in.Autostart != nil {
		x.Autostart = *in.Autostart
	}
	if in.Scrollback != nil {
		x.Scrollback = *in.Scrollback
	}

	switch {
	case !sessionNameRe.MatchString(x.Name):
		return errors.New("Le nom doit faire 1 à 64 caractères : lettres, chiffres, point, tiret ou souligné, sans espace.")
	case len(x.Command) > 4096 || strings.ContainsRune(x.Command, 0):
		return errors.New("La commande est invalide.")
	case x.Cwd != "" && (!path.IsAbs(x.Cwd) || len(x.Cwd) > 4096 || strings.ContainsRune(x.Cwd, 0)):
		return errors.New("Le dossier doit être un chemin absolu, par exemple /srv/api.")
	case x.RunAs == "":
		return errors.New("Choisissez l'utilisateur Linux qui fera tourner la session.")
	case x.Restart != store.RestartNever && x.Restart != store.RestartOnFailure && x.Restart != store.RestartAlways:
		return errors.New("Politique de relance inconnue.")
	case x.Scrollback < 1 || x.Scrollback > 100:
		return errors.New("L'historique gardé doit faire entre 1 et 100 Mo.")
	case len(x.Env) > 100:
		return errors.New("Trop de variables d'environnement (100 au plus).")
	}
	for _, e := range x.Env {
		k, v, ok := strings.Cut(e, "=")
		if !ok || !envKeyRe.MatchString(k) || strings.ContainsAny(v, "\x00\n") {
			return errors.New("Variable d'environnement invalide : " + e + ". Format attendu : NOM=valeur.")
		}
	}
	return nil
}

// mayRunAs dit si l'utilisateur peut faire tourner une session sous ce
// compte Linux. Seul un administrateur peut choisir root ou un compte hors de
// sa liste.
func mayRunAs(u store.User, account string) bool {
	if u.IsAdmin {
		return true
	}
	return u.CanLaunch && account != "root" && slices.Contains(u.LaunchAs, account)
}

func (s *Server) handleCreateSession(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	if !u.IsAdmin && !u.CanLaunch {
		writeError(w, http.StatusForbidden, "Vous n'avez pas le droit de créer des sessions.")
		return
	}
	var in sessionInput
	if !readJSON(w, r, &in) {
		return
	}
	x := store.Session{Restart: store.RestartOnFailure, Autostart: true, Scrollback: 5, CreatedBy: u.ID, Env: []string{}}
	if err := in.apply(&x); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !mayRunAs(u, x.RunAs) {
		writeError(w, http.StatusForbidden, "Vous ne pouvez pas lancer de session en tant que "+x.RunAs+".")
		return
	}
	if !s.users.Exists(x.RunAs) {
		writeError(w, http.StatusBadRequest, "L'utilisateur Linux "+x.RunAs+" n'existe pas sur cette machine.")
		return
	}
	if err := s.st.CreateSession(&x); err != nil {
		writeError(w, http.StatusConflict, capitalize(err.Error())+".")
		return
	}
	if !u.IsAdmin {
		_ = s.st.SetGrant(u.ID, x.ID, store.LevelControl)
	}
	s.audit(r, "session_created", x.Name, x.Command)
	if in.Start == nil || *in.Start {
		if err := s.sup.Start(x.ID); err != nil {
			writeError(w, http.StatusInternalServerError, "Session créée, mais le lancement a échoué : "+err.Error())
			return
		}
		s.audit(r, "session_started", x.Name, "")
	}
	x, _ = s.st.SessionByID(x.ID)
	writeJSON(w, http.StatusCreated, s.view(u, x))
}

func (s *Server) handleUpdateSession(w http.ResponseWriter, r *http.Request) {
	x, _, ok := s.loadSession(w, r, store.LevelControl)
	if !ok {
		return
	}
	u := currentUser(r)
	var in sessionInput
	if !readJSON(w, r, &in) {
		return
	}
	oldRunAs := x.RunAs
	if err := in.apply(&x); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	// Changer ce que lance une session revient à lancer du code sous son
	// compte : il faut avoir le droit de lancer sous l'ancien et le nouveau.
	changesExec := in.Command != nil || in.Cwd != nil || in.Env != nil || in.RunAs != nil
	if changesExec && (!mayRunAs(u, oldRunAs) || !mayRunAs(u, x.RunAs)) {
		writeError(w, http.StatusForbidden, "Seul un administrateur peut modifier la commande d'une session qui tourne en tant que "+oldRunAs+".")
		return
	}
	if in.RunAs != nil && !s.users.Exists(x.RunAs) {
		writeError(w, http.StatusBadRequest, "L'utilisateur Linux "+x.RunAs+" n'existe pas sur cette machine.")
		return
	}
	if err := s.st.UpdateSessionConfig(x); err != nil {
		writeError(w, http.StatusConflict, capitalize(err.Error())+".")
		return
	}
	s.audit(r, "session_updated", x.Name, "")
	writeJSON(w, http.StatusOK, s.view(u, x))
}

func (s *Server) handleDeleteSession(w http.ResponseWriter, r *http.Request) {
	x, _, ok := s.loadSession(w, r, store.LevelControl)
	if !ok {
		return
	}
	if s.sup.Running(x.ID) {
		writeError(w, http.StatusConflict, "Arrêtez la session avant de la supprimer.")
		return
	}
	_ = s.sup.Stop(x.ID) // annule une relance programmée
	if err := s.st.DeleteSession(x.ID); err != nil {
		s.internalError(w, err)
		return
	}
	s.sup.Forget(x.ID)
	s.audit(r, "session_deleted", x.Name, "")
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

var signals = map[string]syscall.Signal{
	"INT": syscall.SIGINT, "TERM": syscall.SIGTERM, "KILL": syscall.SIGKILL, "HUP": syscall.SIGHUP,
}

func (s *Server) handleSessionAction(w http.ResponseWriter, r *http.Request) {
	action := r.PathValue("action")
	need := store.LevelControl
	if action == "clear" {
		need = store.LevelWrite // comme taper « clear » dans le terminal
	}
	x, _, ok := s.loadSession(w, r, need)
	if !ok {
		return
	}
	var err error
	switch action {
	case "start":
		err = s.sup.Start(x.ID)
	case "stop":
		err = s.sup.Stop(x.ID)
	case "restart":
		err = s.sup.Restart(x.ID)
	case "clear":
		err = s.sup.Clear(x.ID)
	case "signal":
		var in struct {
			Signal string `json:"signal"`
		}
		if !readJSON(w, r, &in) {
			return
		}
		sig, known := signals[in.Signal]
		if !known {
			writeError(w, http.StatusBadRequest, "Signal inconnu. Valeurs possibles : INT, TERM, KILL, HUP.")
			return
		}
		err = s.sup.Signal(x.ID, sig)
		action = "signal_" + in.Signal
	default:
		writeError(w, http.StatusNotFound, "Action inconnue.")
		return
	}
	if err != nil {
		writeError(w, http.StatusConflict, capitalize(err.Error())+".")
		return
	}
	s.audit(r, "session_"+action, x.Name, "")
	x, _ = s.st.SessionByID(x.ID)
	writeJSON(w, http.StatusOK, s.view(currentUser(r), x))
}

func (s *Server) handleScrollback(w http.ResponseWriter, r *http.Request) {
	x, _, ok := s.loadSession(w, r, store.LevelRead)
	if !ok {
		return
	}
	f, err := os.Open(filepath.Join(s.cfg.SessionDir(x.ID), "output.log"))
	if err != nil {
		writeError(w, http.StatusNotFound, "Cette session n'a pas encore d'historique.")
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="`+x.Name+`.log"`)
	var mod time.Time
	if st, err := f.Stat(); err == nil {
		mod = st.ModTime()
	}
	http.ServeContent(w, r, x.Name+".log", mod, f)
}
