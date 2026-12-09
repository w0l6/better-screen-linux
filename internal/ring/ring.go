// Package ring fournit un tampon circulaire d'octets : il garde les N
// derniers octets écrits, pour l'historique d'affichage d'un terminal.
package ring

import "sync"

type Buffer struct {
	mu   sync.Mutex
	buf  []byte
	size int
	pos  int  // prochaine position d'écriture
	full bool // le tampon a déjà fait un tour
}

func New(size int) *Buffer {
	if size < 1024 {
		size = 1024
	}
	return &Buffer{buf: make([]byte, size), size: size}
}

func (b *Buffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := len(p)
	if n >= b.size {
		copy(b.buf, p[n-b.size:])
		b.pos = 0
		b.full = true
		return n, nil
	}
	k := copy(b.buf[b.pos:], p)
	if k < n {
		copy(b.buf, p[k:])
		b.full = true
	}
	b.pos = (b.pos + n) % b.size
	if b.pos == 0 && n > 0 {
		b.full = true
	}
	return n, nil
}

// Bytes renvoie une copie du contenu, du plus ancien au plus récent.
func (b *Buffer) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.full {
		out := make([]byte, b.pos)
		copy(out, b.buf[:b.pos])
		return out
	}
	out := make([]byte, b.size)
	k := copy(out, b.buf[b.pos:])
	copy(out[k:], b.buf[:b.pos])
	return out
}

// Reset remplace le contenu par p (en gardant la fin si p est trop long).
func (b *Buffer) Reset(p []byte) {
	b.mu.Lock()
	b.pos, b.full = 0, false
	b.mu.Unlock()
	_, _ = b.Write(p)
}
