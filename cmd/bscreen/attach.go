//go:build linux

package main

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"golang.org/x/term"

	"github.com/w0l6/better-screen-linux/internal/proto"
	"github.com/w0l6/better-screen-linux/internal/store"
)

// detachKey (Ctrl+]) détache le terminal sans arrêter la session.
const detachKey = 0x1d

// attach ouvre une session dans le terminal courant, comme `screen -r`.
func attach(name string) error {
	st, cfg, err := openStore()
	if err != nil {
		return err
	}
	x, err := st.SessionByName(name)
	st.Close()
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("aucune session nommée %q (voir sudo bscreen ls)", name)
	}
	if err != nil {
		return err
	}
	nc, err := net.Dial("unix", filepath.Join(cfg.SocketsDir(), fmt.Sprintf("%d.sock", x.ID)))
	if err != nil {
		return fmt.Errorf("la session %s n'est pas en marche", name)
	}
	conn := proto.NewConn(nc)
	defer conn.Close()

	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return errors.New("attach doit être lancé dans un vrai terminal")
	}
	old, err := term.MakeRaw(fd)
	if err != nil {
		return err
	}
	defer term.Restore(fd, old)

	fmt.Fprintf(os.Stdout, "\r\n[bscreen] Session %s. Ctrl+] pour détacher.\r\n", name)

	sendSize := func() {
		if cols, rows, err := term.GetSize(fd); err == nil {
			_ = conn.Write(proto.MsgResize, proto.EncodeResize(cols, rows))
		}
	}
	sendSize()
	winch := make(chan os.Signal, 1)
	signal.Notify(winch, syscall.SIGWINCH)
	defer signal.Stop(winch)
	go func() {
		for range winch {
			sendSize()
		}
	}()

	done := make(chan string, 2)
	go func() {
		for {
			typ, data, err := conn.Read()
			if err != nil {
				done <- "\r\n[bscreen] Connexion à la session perdue.\r\n"
				return
			}
			switch typ {
			case proto.MsgBacklog, proto.MsgOutput:
				os.Stdout.Write(data)
			case proto.MsgExit:
				done <- fmt.Sprintf("\r\n[bscreen] Le programme s'est terminé (code %d).\r\n", proto.DecodeExit(data))
				return
			}
		}
	}()
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := os.Stdin.Read(buf)
			if err != nil {
				done <- ""
				return
			}
			data := buf[:n]
			for i, b := range data {
				if b == detachKey {
					if i > 0 {
						_ = conn.Write(proto.MsgInput, append([]byte(nil), data[:i]...))
					}
					done <- "\r\n[bscreen] Détaché. La session continue de tourner.\r\n"
					return
				}
			}
			if conn.Write(proto.MsgInput, append([]byte(nil), data...)) != nil {
				done <- ""
				return
			}
		}
	}()
	msg := <-done
	term.Restore(fd, old)
	fmt.Print(msg)
	return nil
}
