package supervisor

import "sync"

// Kinds de messages envoyés aux abonnés.
const (
	KindOutput = 'o' // sortie en direct
	KindReset  = 'r' // historique complet : le client efface et réaffiche
	KindStatus = 's' // l'état a changé
)

type Msg struct {
	Kind byte
	Data []byte
}

// Sub est un abonnement à la sortie d'une session.
type Sub struct {
	C    chan Msg
	once sync.Once
}

// NewSub crée un abonnement (utile aussi aux tests).
func NewSub() *Sub { return &Sub{C: make(chan Msg, 1024)} }

// Close ferme l'abonnement ; les appels suivants ne font rien.
func (s *Sub) Close() { s.once.Do(func() { close(s.C) }) }

func (s *Sub) close() { s.Close() }
