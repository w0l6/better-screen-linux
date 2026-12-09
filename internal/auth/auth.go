// Package auth regroupe le hachage des mots de passe, la génération de
// secrets et la limitation des tentatives de connexion.
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/argon2"
)

// Paramètres Argon2id : 64 Mio, 3 passes, 2 fils.
const (
	argonTime    = 3
	argonMemory  = 64 * 1024
	argonThreads = 2
	argonKeyLen  = 32
	saltLen      = 16
)

// MinPasswordLen est la longueur minimale d'un mot de passe choisi.
const MinPasswordLen = 12

// HashPassword renvoie le hash au format PHC : $argon2id$v=19$m=..,t=..,p=..$sel$hash
func HashPassword(password string) (string, error) {
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key := argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	b64 := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, argonMemory, argonTime, argonThreads, b64.EncodeToString(salt), b64.EncodeToString(key)), nil
}

// VerifyPassword compare un mot de passe à un hash, en temps constant.
func VerifyPassword(hash, password string) bool {
	parts := strings.Split(hash, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false
	}
	var version int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil || version != argon2.Version {
		return false
	}
	var mem uint32
	var t uint32
	var p uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &mem, &t, &p); err != nil {
		return false
	}
	b64 := base64.RawStdEncoding
	salt, err := b64.DecodeString(parts[4])
	if err != nil {
		return false
	}
	want, err := b64.DecodeString(parts[5])
	if err != nil {
		return false
	}
	got := argon2.IDKey([]byte(password), salt, t, mem, p, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1
}

// dummyHash sert à garder un temps de réponse constant quand le compte
// n'existe pas.
var dummyHash, _ = HashPassword("bscreen-compte-inexistant")

// BurnTime fait le même travail qu'une vérification réelle.
func BurnTime(password string) { VerifyPassword(dummyHash, password) }

const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"

// GeneratePassword tire un mot de passe aléatoire de n caractères parmi 62
// (24 caractères ≈ 143 bits d'entropie).
func GeneratePassword(n int) string {
	out := make([]byte, n)
	max := big.NewInt(int64(len(alphabet)))
	for i := range out {
		v, err := rand.Int(rand.Reader, max)
		if err != nil {
			panic("bscreen : générateur aléatoire indisponible : " + err.Error())
		}
		out[i] = alphabet[v.Int64()]
	}
	return string(out)
}

// NewToken renvoie un jeton de connexion (256 bits) et son empreinte, seule
// stockée en base.
func NewToken() (token, hash string) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic("bscreen : générateur aléatoire indisponible : " + err.Error())
	}
	token = base64.RawURLEncoding.EncodeToString(b)
	return token, HashToken(token)
}

func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// ValidatePassword vérifie qu'un mot de passe choisi est acceptable.
func ValidatePassword(p string) error {
	if len([]rune(p)) < MinPasswordLen {
		return fmt.Errorf("le mot de passe doit faire au moins %d caractères", MinPasswordLen)
	}
	if len(p) > 1024 {
		return errors.New("le mot de passe est trop long")
	}
	return nil
}

// Limiter bloque une clé (une IP, un compte) après trop d'échecs.
type Limiter struct {
	mu       sync.Mutex
	max      int
	window   time.Duration
	lockout  time.Duration
	failures map[string][]time.Time
	locked   map[string]time.Time
}

// NewLimiter : max échecs dans window → blocage pendant lockout.
func NewLimiter(max int, window, lockout time.Duration) *Limiter {
	return &Limiter{max: max, window: window, lockout: lockout,
		failures: map[string][]time.Time{}, locked: map[string]time.Time{}}
}

// Blocked dit si la clé est bloquée, et jusqu'à quand.
func (l *Limiter) Blocked(key string) (bool, time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	until, ok := l.locked[key]
	if !ok {
		return false, time.Time{}
	}
	if time.Now().After(until) {
		delete(l.locked, key)
		return false, time.Time{}
	}
	return true, until
}

// Fail enregistre un échec.
func (l *Limiter) Fail(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	var recent []time.Time
	for _, t := range l.failures[key] {
		if now.Sub(t) < l.window {
			recent = append(recent, t)
		}
	}
	recent = append(recent, now)
	if len(recent) >= l.max {
		l.locked[key] = now.Add(l.lockout)
		delete(l.failures, key)
		return
	}
	l.failures[key] = recent
}

// Reset efface les échecs d'une clé (après une connexion réussie).
func (l *Limiter) Reset(key string) {
	l.mu.Lock()
	delete(l.failures, key)
	l.mu.Unlock()
}
