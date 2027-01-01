package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/fstest"

	"github.com/w0l6/better-screen-linux/internal/auth"
	"github.com/w0l6/better-screen-linux/internal/config"
	"github.com/w0l6/better-screen-linux/internal/store"
	"github.com/w0l6/better-screen-linux/internal/supervisor"
)

type fakeSup struct {
	mu      sync.Mutex
	running map[int64]bool
	inputs  [][]byte
}

func (f *fakeSup) Start(id int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.running[id] = true
	return nil
}
func (f *fakeSup) Stop(id int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.running[id] = false
	return nil
}
func (f *fakeSup) Restart(id int64) error { return f.Start(id) }
func (f *fakeSup) Running(id int64) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.running[id]
}
func (f *fakeSup) Input(id int64, d []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.inputs = append(f.inputs, d)
	return nil
}
func (f *fakeSup) Resize(int64, int, int) error              { return nil }
func (f *fakeSup) Signal(int64, syscall.Signal) error        { return nil }
func (f *fakeSup) Clear(int64) error                         { return nil }
func (f *fakeSup) Subscribe(int64) (*supervisor.Sub, []byte) { return supervisor.NewSub(), nil }
func (f *fakeSup) Unsubscribe(_ int64, s *supervisor.Sub)    { s.Close() }
func (f *fakeSup) Forget(int64)                              {}

type fakeUsers struct{}

func (fakeUsers) Exists(n string) bool { return n == "root" || n == "deploy" || n == "www" }
func (fakeUsers) Names() []string      { return []string{"deploy", "www", "root"} }

type env struct {
	t   *testing.T
	srv *httptest.Server
	st  *store.Store
	sup *fakeSup
}

func setup(t *testing.T) *env {
	t.Helper()
	dir := t.TempDir()
	cfg := config.Default()
	cfg.DataDir = dir
	st, err := store.Open(filepath.Join(dir, "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	sup := &fakeSup{running: map[int64]bool{}}
	static := fstest.MapFS{"index.html": {Data: []byte("<!doctype html>bscreen")}}
	s := New(cfg, st, sup, fakeUsers{}, static, "test")
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	e := &env{t: t, srv: srv, st: st, sup: sup}
	e.user("admin", "admin-password-123", true)
	return e
}

func (e *env) user(name, pass string, admin bool) store.User {
	h, err := auth.HashPassword(pass)
	if err != nil {
		e.t.Fatal(err)
	}
	u := store.User{Username: name, PassHash: h, IsAdmin: admin}
	if err := e.st.CreateUser(&u); err != nil {
		e.t.Fatal(err)
	}
	return u
}

type client struct {
	e *env
	c *http.Client
}

func (e *env) client() *client {
	jar, _ := cookiejar.New(nil)
	return &client{e: e, c: &http.Client{Jar: jar}}
}

func (c *client) do(method, path string, body any, origin bool) (int, map[string]any) {
	c.e.t.Helper()
	var r *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	} else {
		r = bytes.NewReader(nil)
	}
	req, _ := http.NewRequest(method, c.e.srv.URL+path, r)
	req.Header.Set("Content-Type", "application/json")
	if origin {
		req.Header.Set("Origin", c.e.srv.URL)
	}
	res, err := c.c.Do(req)
	if err != nil {
		c.e.t.Fatal(err)
	}
	defer res.Body.Close()
	var out map[string]any
	var raw json.RawMessage
	if json.NewDecoder(res.Body).Decode(&raw) == nil {
		_ = json.Unmarshal(raw, &out)
		if out == nil {
			out = map[string]any{"list": raw}
		}
	}
	return res.StatusCode, out
}

func (c *client) login(user, pass string) int {
	code, _ := c.do("POST", "/api/auth/login", map[string]string{"username": user, "password": pass}, true)
	return code
}

func TestLoginAndOrigin(t *testing.T) {
	e := setup(t)
	c := e.client()
	if code, _ := c.do("GET", "/api/me", nil, false); code != 401 {
		t.Fatalf("me sans connexion : %d", code)
	}
	if code, _ := c.do("POST", "/api/auth/login", map[string]string{"username": "admin", "password": "admin-password-123"}, false); code != 403 {
		t.Fatalf("connexion sans Origin : %d, 403 attendu", code)
	}
	if code := c.login("admin", "mauvais"); code != 401 {
		t.Fatalf("mauvais mot de passe : %d", code)
	}
	if code := c.login("admin", "admin-password-123"); code != 200 {
		t.Fatalf("connexion : %d", code)
	}
	code, me := c.do("GET", "/api/me", nil, false)
	if code != 200 || me["user"].(map[string]any)["username"] != "admin" {
		t.Fatalf("me : %d %v", code, me)
	}
	if _, has := me["user"].(map[string]any)["pass_hash"]; has {
		t.Fatal("le hash du mot de passe ne doit jamais sortir")
	}
	c.do("POST", "/api/auth/logout", nil, true)
	if code, _ := c.do("GET", "/api/me", nil, false); code != 401 {
		t.Fatalf("me après déconnexion : %d", code)
	}
}

func TestLoginLimiter(t *testing.T) {
	e := setup(t)
	c := e.client()
	for i := 0; i < 5; i++ {
		c.login("admin", "faux")
	}
	if code := c.login("admin", "admin-password-123"); code != 429 {
		t.Fatalf("après 5 échecs : %d, 429 attendu", code)
	}
}

func TestPermissions(t *testing.T) {
	e := setup(t)
	admin := e.client()
	admin.login("admin", "admin-password-123")

	code, x := admin.do("POST", "/api/sessions", map[string]any{"name": "api", "command": "node server.js", "run_as": "deploy"}, true)
	if code != 201 {
		t.Fatalf("création : %d %v", code, x)
	}
	id := int64(x["id"].(float64))
	if !e.sup.Running(id) {
		t.Fatal("la session devrait être lancée")
	}
	if code, _ := admin.do("POST", "/api/sessions", map[string]any{"name": "api", "run_as": "deploy"}, true); code != 409 {
		t.Fatalf("nom en double : %d", code)
	}
	if code, _ := admin.do("POST", "/api/sessions", map[string]any{"name": "a b", "run_as": "deploy"}, true); code != 400 {
		t.Fatalf("nom invalide : %d", code)
	}

	m := e.user("mathieu", "mathieu-password-1", false)
	mc := e.client()
	if mc.login("mathieu", "mathieu-password-1") != 200 {
		t.Fatal("connexion mathieu")
	}
	path := "/api/sessions/" + itoa(id)

	// Sans droit : la session n'existe pas pour lui.
	if code, _ := mc.do("GET", path, nil, false); code != 404 {
		t.Fatalf("sans droit : %d", code)
	}
	if code, l := mc.do("GET", "/api/sessions", nil, false); code != 200 || string(l["list"].(json.RawMessage)) != "[]" {
		t.Fatalf("liste sans droit : %d %v", code, l)
	}
	if code, _ := mc.do("GET", "/api/users", nil, false); code != 403 {
		t.Fatalf("liste des utilisateurs par un non-admin : %d", code)
	}

	// Lecture seule.
	admin.do("PUT", "/api/users/"+itoa(m.ID)+"/grants", map[string]any{"session_id": id, "level": store.LevelRead}, true)
	if code, _ := mc.do("GET", path, nil, false); code != 200 {
		t.Fatalf("lecture : %d", code)
	}
	if code, _ := mc.do("POST", path+"/stop", nil, true); code != 403 {
		t.Fatalf("arrêt en lecture seule : %d", code)
	}
	if code, _ := mc.do("POST", path+"/clear", nil, true); code != 403 {
		t.Fatalf("effacer en lecture seule : %d", code)
	}

	// Écriture : il peut vider la console, pas arrêter.
	admin.do("PUT", "/api/users/"+itoa(m.ID)+"/grants", map[string]any{"session_id": id, "level": store.LevelWrite}, true)
	if code, _ := mc.do("POST", path+"/clear", nil, true); code != 200 {
		t.Fatalf("effacer avec écriture : %d", code)
	}
	if code, _ := mc.do("POST", path+"/stop", nil, true); code != 403 {
		t.Fatalf("arrêt avec écriture : %d", code)
	}

	// Contrôle via « toutes les sessions », mais pas le droit de changer la
	// commande (il n'a pas le droit de lancer sous deploy).
	admin.do("PUT", "/api/users/"+itoa(m.ID)+"/grants", map[string]any{"session_id": 0, "level": store.LevelControl}, true)
	if code, _ := mc.do("POST", path+"/stop", nil, true); code != 200 {
		t.Fatalf("arrêt avec contrôle : %d", code)
	}
	if code, _ := mc.do("PATCH", path, map[string]any{"command": "rm -rf /"}, true); code != 403 {
		t.Fatalf("changer la commande sans droit de lancement : %d", code)
	}
	if code, _ := mc.do("PATCH", path, map[string]any{"autostart": false}, true); code != 200 {
		t.Fatalf("changer l'option de démarrage : %d", code)
	}

	// Lancement : jamais en root, seulement sous ses comptes.
	if code, _ := mc.do("POST", "/api/sessions", map[string]any{"name": "w", "run_as": "www"}, true); code != 403 {
		t.Fatalf("création sans can_launch : %d", code)
	}
	if code, _ := admin.do("PATCH", "/api/users/"+itoa(m.ID), map[string]any{"can_launch": true, "launch_as": []string{"root"}}, true); code != 400 {
		t.Fatalf("launch_as root : %d", code)
	}
	admin.do("PATCH", "/api/users/"+itoa(m.ID), map[string]any{"can_launch": true, "launch_as": []string{"www"}}, true)
	if code, _ := mc.do("POST", "/api/sessions", map[string]any{"name": "w", "run_as": "root"}, true); code != 403 {
		t.Fatalf("création en root : %d", code)
	}
	if code, _ := mc.do("POST", "/api/sessions", map[string]any{"name": "w", "run_as": "www", "start": false}, true); code != 201 {
		t.Fatalf("création sous www : %d", code)
	}

	// Désactivation : ses connexions sont fermées.
	admin.do("PATCH", "/api/users/"+itoa(m.ID), map[string]any{"disabled": true}, true)
	if code, _ := mc.do("GET", "/api/me", nil, false); code != 401 {
		t.Fatalf("compte désactivé : %d", code)
	}
}

func TestLastAdmin(t *testing.T) {
	e := setup(t)
	admin := e.client()
	admin.login("admin", "admin-password-123")
	u, _ := e.st.UserByName("admin")
	if code, _ := admin.do("PATCH", "/api/users/"+itoa(u.ID), map[string]any{"is_admin": false}, true); code != 409 {
		t.Fatalf("retirer le dernier admin : %d", code)
	}
	if code, _ := admin.do("DELETE", "/api/users/"+itoa(u.ID), nil, true); code != 409 {
		t.Fatalf("se supprimer soi-même : %d", code)
	}
}

func TestRemoteIPRefused(t *testing.T) {
	e := setup(t)
	s := New(config.Default(), e.st, e.sup, fakeUsers{}, nil, "test")
	h := s.Handler()
	req := httptest.NewRequest("GET", "/api/me", nil)
	req.RemoteAddr = "8.8.8.8:1234"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 403 || !strings.Contains(w.Body.String(), "réseau local") {
		t.Fatalf("IP publique : %d", w.Code)
	}
}

func itoa(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}
