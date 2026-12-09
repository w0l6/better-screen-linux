package auth

import (
	"strings"
	"testing"
	"time"
)

func TestHashAndVerify(t *testing.T) {
	h, err := HashPassword("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, "$argon2id$v=19$m=65536,t=3,p=2$") {
		t.Fatalf("format inattendu : %s", h)
	}
	if !VerifyPassword(h, "correct horse battery") {
		t.Fatal("le bon mot de passe doit passer")
	}
	if VerifyPassword(h, "correct horse batterie") {
		t.Fatal("un mauvais mot de passe doit échouer")
	}
	if VerifyPassword("n'importe quoi", "x") {
		t.Fatal("un hash invalide doit échouer")
	}
}

func TestGeneratePassword(t *testing.T) {
	p := GeneratePassword(24)
	if len(p) != 24 || strings.Trim(p, alphabet) != "" {
		t.Fatalf("mot de passe généré invalide : %q", p)
	}
	if p == GeneratePassword(24) {
		t.Fatal("deux mots de passe générés identiques")
	}
}

func TestToken(t *testing.T) {
	tok, h := NewToken()
	if len(tok) != 43 || HashToken(tok) != h {
		t.Fatal("jeton ou empreinte incorrects")
	}
}

func TestLimiter(t *testing.T) {
	l := NewLimiter(3, time.Minute, time.Hour)
	for i := 0; i < 2; i++ {
		l.Fail("ip")
	}
	if b, _ := l.Blocked("ip"); b {
		t.Fatal("bloqué trop tôt")
	}
	l.Fail("ip")
	if b, _ := l.Blocked("ip"); !b {
		t.Fatal("devrait être bloqué après 3 échecs")
	}
	if b, _ := l.Blocked("autre"); b {
		t.Fatal("une autre clé ne doit pas être bloquée")
	}
}
