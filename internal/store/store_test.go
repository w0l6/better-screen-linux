package store

import (
	"path/filepath"
	"testing"
	"time"
)

func openTest(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestUsersAndLevels(t *testing.T) {
	s := openTest(t)
	admin := &User{Username: "admin", PassHash: "x", IsAdmin: true}
	mathieu := &User{Username: "mathieu", PassHash: "x", CanLaunch: true, LaunchAs: []string{"www-data"}}
	for _, u := range []*User{admin, mathieu} {
		if err := s.CreateUser(u); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.CreateUser(&User{Username: "admin", PassHash: "y"}); err == nil {
		t.Fatal("un doublon de nom devrait être refusé")
	}

	api := &Session{Name: "api-prod", Command: "node server.js", RunAs: "www-data", Restart: RestartOnFailure, Scrollback: 5}
	mc := &Session{Name: "minecraft", RunAs: "minecraft", Restart: RestartAlways, Scrollback: 5}
	for _, x := range []*Session{api, mc} {
		if err := s.CreateSession(x); err != nil {
			t.Fatal(err)
		}
	}

	m, _ := s.UserByName("mathieu")
	if got := s.Level(m, api.ID); got != LevelNone {
		t.Fatalf("sans droit : niveau %d", got)
	}
	s.SetGrant(m.ID, api.ID, LevelRead)
	if got := s.Level(m, api.ID); got != LevelRead {
		t.Fatalf("droit lire : niveau %d", got)
	}
	s.SetGrant(m.ID, AllSessions, LevelView)
	if got := s.Level(m, mc.ID); got != LevelView {
		t.Fatalf("droit sur toutes : niveau %d", got)
	}
	if got := s.Level(m, api.ID); got != LevelRead {
		t.Fatalf("le droit le plus haut doit gagner : niveau %d", got)
	}
	a, _ := s.UserByName("admin")
	if got := s.Level(a, mc.ID); got != LevelControl {
		t.Fatalf("admin : niveau %d", got)
	}
	m.Disabled = true
	if got := s.Level(m, api.ID); got != LevelNone {
		t.Fatalf("compte désactivé : niveau %d", got)
	}
	s.SetGrant(m.ID, api.ID, LevelNone)
	m.Disabled = false
	if got := s.Level(m, api.ID); got != LevelView {
		t.Fatalf("après retrait : niveau %d", got)
	}

	if n, _ := s.CountActiveAdmins(); n != 1 {
		t.Fatalf("admins actifs : %d", n)
	}
	if err := s.DeleteSession(api.ID); err != nil {
		t.Fatal(err)
	}
	gs, _ := s.GrantsForUser(m.ID)
	if len(gs) != 1 || gs[0].SessionID != AllSessions {
		t.Fatalf("les droits de la session supprimée doivent partir : %+v", gs)
	}
}

func TestSessionStateAndWebSessions(t *testing.T) {
	s := openTest(t)
	x := &Session{Name: "bot", RunAs: "bot", Env: []string{"A=1"}, Restart: RestartNever, Autostart: true, Scrollback: 5}
	if err := s.CreateSession(x); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	code := 3
	if err := s.SetSessionState(x.ID, StateExited, 0, &now, &code); err != nil {
		t.Fatal(err)
	}
	got, err := s.SessionByName("bot")
	if err != nil {
		t.Fatal(err)
	}
	if got.State != StateExited || got.ExitCode == nil || *got.ExitCode != 3 || !got.Autostart || got.Env[0] != "A=1" {
		t.Fatalf("session relue incorrecte : %+v", got)
	}

	u := &User{Username: "marie", PassHash: "x"}
	s.CreateUser(u)
	s.CreateWebSession("h1", u.ID, "192.168.1.10")
	if _, err := s.WebSession("h1", time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := s.WebSession("h1", -time.Second); err != ErrNotFound {
		t.Fatal("une connexion inactive trop longtemps doit expirer")
	}
	if _, err := s.WebSession("h1", time.Hour); err != ErrNotFound {
		t.Fatal("la connexion expirée doit être supprimée")
	}

	s.Audit("admin", "192.168.1.2", "login", "", "")
	entries, _ := s.ListAudit(10)
	if len(entries) != 1 || entries[0].Action != "login" {
		t.Fatalf("audit : %+v", entries)
	}
}
