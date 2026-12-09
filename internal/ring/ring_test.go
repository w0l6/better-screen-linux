package ring

import (
	"bytes"
	"testing"
)

func TestBufferKeepsLastBytes(t *testing.T) {
	b := New(1024)
	if got := b.Bytes(); len(got) != 0 {
		t.Fatalf("tampon neuf non vide : %q", got)
	}
	b.Write([]byte("bonjour"))
	if got := string(b.Bytes()); got != "bonjour" {
		t.Fatalf("got %q", got)
	}

	var all []byte
	for i := 0; i < 400; i++ { // 1 207 octets : plus d'un tour
		line := []byte{byte('a' + i%26), byte('0' + i%10), '\n'}
		all = append(all, line...)
		b.Write(line)
	}
	want := append([]byte("bonjour"), all...)
	want = want[len(want)-1024:]
	if got := b.Bytes(); !bytes.Equal(got, want) {
		t.Fatalf("contenu après plusieurs tours incorrect")
	}
}

func TestBufferBigWriteAndReset(t *testing.T) {
	b := New(1024)
	big := bytes.Repeat([]byte("xyz"), 1000)
	b.Write(big)
	if got := b.Bytes(); !bytes.Equal(got, big[len(big)-1024:]) {
		t.Fatalf("écriture plus grande que le tampon mal gérée")
	}
	b.Reset([]byte("neuf"))
	if got := string(b.Bytes()); got != "neuf" {
		t.Fatalf("Reset : got %q", got)
	}
	b.Reset(nil)
	b.Write(bytes.Repeat([]byte("a"), 1024))
	if got := b.Bytes(); len(got) != 1024 {
		t.Fatalf("remplissage exact : len %d", len(got))
	}
}
