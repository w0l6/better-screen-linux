// Package proto définit le protocole binaire entre un shim (qui tient le PTY
// d'une session) et ses clients : le service bscreen et `bscreen attach`.
//
// Chaque message est une trame : 1 octet de type, 4 octets de longueur
// (big endian), puis la charge utile.
package proto

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"
)

// Types de trames.
const (
	// Client vers shim.
	MsgInput  byte = 'i' // octets tapés au clavier
	MsgResize byte = 'r' // cols (u16), rows (u16)
	MsgSignal byte = 's' // numéro de signal (u8), envoyé au groupe du processus
	MsgClear  byte = 'c' // vide l'écran chez tous les clients ; le fichier d'historique garde tout

	// Shim vers client.
	MsgInfo    byte = 'n' // JSON Info, envoyé à la connexion
	MsgBacklog byte = 'b' // historique d'affichage, envoyé une fois après Info
	MsgOutput  byte = 'o' // sortie du terminal en direct
	MsgExit    byte = 'x' // code de sortie (i32), juste avant la fermeture
)

// ClearScreen replace le curseur en haut, efface l'écran puis les lignes
// défilées. Ajoutée à l'historique, elle masque ce qui précède à chaque relecture
// sans rien supprimer du fichier.
const ClearScreen = "\x1b[H\x1b[2J\x1b[3J"

// MaxFrame borne la taille d'une trame pour qu'un pair défaillant ne puisse
// pas faire allouer une mémoire arbitraire.
const MaxFrame = 8 << 20

// Info décrit le processus tenu par un shim.
type Info struct {
	PID     int       `json:"pid"`
	Started time.Time `json:"started"`
	Cols    int       `json:"cols"`
	Rows    int       `json:"rows"`
}

// Conn encadre une connexion au socket d'un shim. Les écritures sont
// sérialisées ; les lectures doivent venir d'un seul goroutine.
type Conn struct {
	c  net.Conn
	mu sync.Mutex
}

func NewConn(c net.Conn) *Conn { return &Conn{c: c} }

func (c *Conn) Close() error { return c.c.Close() }

// Write envoie une trame.
func (c *Conn) Write(typ byte, payload []byte) error {
	if len(payload) > MaxFrame {
		return fmt.Errorf("trame trop grande : %d octets", len(payload))
	}
	var hdr [5]byte
	hdr[0] = typ
	binary.BigEndian.PutUint32(hdr[1:], uint32(len(payload)))
	c.mu.Lock()
	defer c.mu.Unlock()
	_ = c.c.SetWriteDeadline(time.Now().Add(10 * time.Second))
	if _, err := c.c.Write(hdr[:]); err != nil {
		return err
	}
	if len(payload) > 0 {
		if _, err := c.c.Write(payload); err != nil {
			return err
		}
	}
	return nil
}

// Read lit la trame suivante.
func (c *Conn) Read() (byte, []byte, error) {
	var hdr [5]byte
	if _, err := io.ReadFull(c.c, hdr[:]); err != nil {
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(hdr[1:])
	if n > MaxFrame {
		return 0, nil, errors.New("trame trop grande")
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(c.c, buf); err != nil {
		return 0, nil, err
	}
	return hdr[0], buf, nil
}

// Helpers d'encodage.

func EncodeResize(cols, rows int) []byte {
	b := make([]byte, 4)
	binary.BigEndian.PutUint16(b[0:], uint16(clamp(cols, 1, 1000)))
	binary.BigEndian.PutUint16(b[2:], uint16(clamp(rows, 1, 1000)))
	return b
}

func DecodeResize(b []byte) (cols, rows int, ok bool) {
	if len(b) != 4 {
		return 0, 0, false
	}
	return int(binary.BigEndian.Uint16(b[0:])), int(binary.BigEndian.Uint16(b[2:])), true
}

func EncodeExit(code int) []byte {
	b := make([]byte, 4)
	binary.BigEndian.PutUint32(b, uint32(int32(code)))
	return b
}

func DecodeExit(b []byte) int {
	if len(b) != 4 {
		return -1
	}
	return int(int32(binary.BigEndian.Uint32(b)))
}

func EncodeInfo(i Info) []byte {
	b, _ := json.Marshal(i)
	return b
}

func DecodeInfo(b []byte) (Info, error) {
	var i Info
	err := json.Unmarshal(b, &i)
	return i, err
}

func clamp(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
