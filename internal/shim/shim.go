//go:build linux

// Package shim tient une session : il ouvre un pseudo-terminal, y lance le
// programme, garde l'historique d'affichage (en mémoire et sur disque) et le
// sert sur un socket Unix. Il tourne dans sa propre session Unix, si bien
// qu'un crash ou un redémarrage du service bscreen ne le tue pas.
package shim

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"

	"github.com/w0l6/better-screen-linux/internal/proto"
	"github.com/w0l6/better-screen-linux/internal/ring"
)

// EnvConfig est la variable d'environnement qui transmet la Config au shim.
const EnvConfig = "BSCREEN_SHIM_CONFIG"

// Config décrit ce que le shim doit lancer.
type Config struct {
	ID       int64    `json:"id"`
	Socket   string   `json:"socket"`
	ExitFile string   `json:"exit_file"`
	LogFile  string   `json:"log_file"`
	LogMax   int64    `json:"log_max"`
	RingSize int      `json:"ring_size"`
	Banner   string   `json:"banner"`
	Shell    string   `json:"shell"`
	Command  string   `json:"command"`
	Cwd      string   `json:"cwd"`
	Env      []string `json:"env"`
	UID      uint32   `json:"uid"`
	GID      uint32   `json:"gid"`
	Groups   []uint32 `json:"groups"`
	Cols     int      `json:"cols"`
	Rows     int      `json:"rows"`
}

// EncodeConfig prépare la Config pour EnvConfig.
func EncodeConfig(c Config) string {
	b, _ := json.Marshal(c)
	return base64.StdEncoding.EncodeToString(b)
}

func decodeConfig(s string) (Config, error) {
	var c Config
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return c, err
	}
	err = json.Unmarshal(b, &c)
	return c, err
}

type client struct {
	conn *proto.Conn
	out  chan frame
	once sync.Once
}

type frame struct {
	typ  byte
	data []byte
}

func (c *client) close() {
	c.once.Do(func() {
		close(c.out)
		c.conn.Close()
	})
}

type shim struct {
	cfg     Config
	ptmx    *os.File
	cmd     *exec.Cmd
	ring    *ring.Buffer
	log     *os.File
	logSize int64
	started time.Time

	mu      sync.Mutex
	clients map[*client]struct{}
	cols    int
	rows    int
}

// Main est le point d'entrée de `bscreen shim`. Il ne revient qu'à la fin
// du programme de la session.
func Main() int {
	cfg, err := decodeConfig(os.Getenv(EnvConfig))
	if err != nil {
		fmt.Fprintln(os.Stderr, "bscreen shim : configuration illisible :", err)
		return 2
	}
	os.Unsetenv(EnvConfig)
	// Le shim ne doit pas mourir quand son parent (le service) disparaît.
	// On capte ces signaux au lieu de les ignorer : un signal ignoré le
	// resterait dans le programme lancé, qui ne réagirait plus à SIGHUP.
	signal.Notify(make(chan os.Signal, 1), syscall.SIGHUP, syscall.SIGPIPE)

	s := &shim{cfg: cfg, clients: map[*client]struct{}{}, cols: cfg.Cols, rows: cfg.Rows}
	if s.cols <= 0 {
		s.cols = 120
	}
	if s.rows <= 0 {
		s.rows = 32
	}
	if err := s.run(); err != nil {
		fmt.Fprintln(os.Stderr, "bscreen shim :", err)
		writeExitFile(cfg.ExitFile, 127)
		return 1
	}
	return 0
}

func (s *shim) run() error {
	size := s.cfg.RingSize
	if size <= 0 {
		size = 512 << 10
	}
	s.ring = ring.New(size)
	if err := s.openLog(); err != nil {
		return err
	}
	defer s.log.Close()
	if s.cfg.Banner != "" {
		s.record([]byte(s.cfg.Banner))
	}

	os.Remove(s.cfg.ExitFile)
	os.Remove(s.cfg.Socket)
	ln, err := net.Listen("unix", s.cfg.Socket)
	if err != nil {
		return fmt.Errorf("socket %s : %w", s.cfg.Socket, err)
	}
	defer os.Remove(s.cfg.Socket)
	_ = os.Chmod(s.cfg.Socket, 0o600)

	if err := s.start(); err != nil {
		msg := fmt.Sprintf("\r\n\x1b[31mImpossible de lancer la commande : %v\x1b[0m\r\n", err)
		s.record([]byte(msg))
		// Le code de sortie d'abord : dès que le socket se ferme, le service
		// peut le lire.
		writeExitFile(s.cfg.ExitFile, 127)
		ln.Close()
		return nil
	}

	go s.accept(ln)

	// Lit la sortie du terminal jusqu'à la fin du programme.
	buf := make([]byte, 32<<10)
	for {
		n, err := s.ptmx.Read(buf)
		if n > 0 {
			data := make([]byte, n)
			copy(data, buf[:n])
			s.emit(data)
		}
		if err != nil {
			break // EIO quand plus aucun processus ne tient le terminal
		}
	}
	code := exitCode(s.cmd.Wait())
	s.ptmx.Close()
	writeExitFile(s.cfg.ExitFile, code)
	s.broadcast(frame{proto.MsgExit, proto.EncodeExit(code)})
	ln.Close()
	// Laisse le temps aux clients de recevoir la fin de la sortie.
	time.Sleep(300 * time.Millisecond)
	s.mu.Lock()
	for c := range s.clients {
		c.close()
	}
	s.mu.Unlock()
	return nil
}

func (s *shim) start() error {
	shell := s.cfg.Shell
	if shell == "" {
		shell = "/bin/sh"
	}
	var cmd *exec.Cmd
	if s.cfg.Command == "" {
		cmd = exec.Command(shell, "-l")
	} else {
		cmd = exec.Command(shell, "-l", "-c", s.cfg.Command)
	}
	// Sans ce contrôle, un dossier absent donne une erreur trompeuse :
	// « fork/exec /bin/bash: no such file or directory ».
	if s.cfg.Cwd != "" {
		st, err := os.Stat(s.cfg.Cwd)
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("le dossier %s n'existe pas", s.cfg.Cwd)
		}
		if err == nil && !st.IsDir() {
			return fmt.Errorf("%s n'est pas un dossier", s.cfg.Cwd)
		}
	}
	cmd.Dir = s.cfg.Cwd
	cmd.Env = s.cfg.Env
	// StartWithAttrs utilise attrs tel quel : sans Setsid le programme ne
	// serait pas chef de son groupe et kill(-pid) n'atteindrait personne
	// (bouton Arrêter sans effet) ; sans Setctty, Ctrl+C ne marcherait pas.
	attrs := &syscall.SysProcAttr{Setsid: true, Setctty: true}
	if os.Geteuid() == 0 {
		attrs.Credential = &syscall.Credential{Uid: s.cfg.UID, Gid: s.cfg.GID, Groups: s.cfg.Groups}
	}
	ptmx, err := pty.StartWithAttrs(cmd, &pty.Winsize{Cols: uint16(s.cols), Rows: uint16(s.rows)}, attrs)
	if err != nil {
		return err
	}
	s.cmd, s.ptmx, s.started = cmd, ptmx, time.Now()
	return nil
}

func (s *shim) openLog() error {
	f, err := os.OpenFile(s.cfg.LogFile, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("historique %s : %w", s.cfg.LogFile, err)
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	s.log, s.logSize = f, st.Size()
	// Recharge la fin de l'historique pour que les clients voient ce qui
	// s'est passé avant ce lancement.
	if s.logSize > 0 {
		n := int64(s.cfg.RingSize)
		if n <= 0 || n > s.logSize {
			n = s.logSize
		}
		tail := make([]byte, n)
		if _, err := f.ReadAt(tail, s.logSize-n); err == nil || errors.Is(err, io.EOF) {
			s.ring.Write(tail)
		}
	}
	return nil
}

// record ajoute des octets à l'historique (mémoire + disque). Une fois les
// clients acceptés, s.mu doit être tenu.
func (s *shim) record(p []byte) {
	s.ring.Write(p)
	n, _ := s.log.Write(p)
	s.logSize += int64(n)
	if s.cfg.LogMax > 0 && s.logSize > s.cfg.LogMax {
		s.trimLog()
	}
}

// trimLog garde la moitié la plus récente du fichier d'historique.
func (s *shim) trimLog() {
	keep := s.cfg.LogMax / 2
	tail := make([]byte, keep)
	if _, err := s.log.ReadAt(tail, s.logSize-keep); err != nil && !errors.Is(err, io.EOF) {
		return
	}
	tmp := s.cfg.LogFile + ".tmp"
	if err := os.WriteFile(tmp, tail, 0o600); err != nil {
		return
	}
	if err := os.Rename(tmp, s.cfg.LogFile); err != nil {
		os.Remove(tmp)
		return
	}
	f, err := os.OpenFile(s.cfg.LogFile, os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	s.log.Close()
	s.log, s.logSize = f, keep
}

func (s *shim) accept(ln net.Listener) {
	for {
		nc, err := ln.Accept()
		if err != nil {
			return
		}
		go s.serve(proto.NewConn(nc))
	}
}

func (s *shim) serve(conn *proto.Conn) {
	c := &client{conn: conn, out: make(chan frame, 1024)}
	s.mu.Lock()
	info := proto.Info{PID: s.cmd.Process.Pid, Started: s.started, Cols: s.cols, Rows: s.rows}
	// L'historique est capturé sous le verrou : aucune sortie ne peut
	// s'intercaler entre l'historique et le direct.
	// Les deux premières trames sont mises en file avant que le client soit
	// visible des autres goroutines : personne ne peut fermer c.out entre-temps.
	c.out <- frame{proto.MsgInfo, proto.EncodeInfo(info)}
	c.out <- frame{proto.MsgBacklog, s.ring.Bytes()}
	s.clients[c] = struct{}{}
	s.mu.Unlock()

	go func() {
		for f := range c.out {
			if err := conn.Write(f.typ, f.data); err != nil {
				s.drop(c)
				return
			}
		}
	}()

	for {
		typ, data, err := conn.Read()
		if err != nil {
			s.drop(c)
			return
		}
		switch typ {
		case proto.MsgInput:
			_, _ = s.ptmx.Write(data)
		case proto.MsgResize:
			if cols, rows, ok := proto.DecodeResize(data); ok {
				s.mu.Lock()
				s.cols, s.rows = cols, rows
				s.mu.Unlock()
				_ = pty.Setsize(s.ptmx, &pty.Winsize{Cols: uint16(cols), Rows: uint16(rows)})
			}
		case proto.MsgClear:
			s.emit([]byte(proto.ClearScreen))
		case proto.MsgSignal:
			if len(data) == 1 && s.cmd.Process != nil {
				// Le programme est chef de sa session : -pid vise tout son groupe.
				_ = syscall.Kill(-s.cmd.Process.Pid, syscall.Signal(data[0]))
			}
		}
	}
}

// emit enregistre une sortie et l'envoie aux clients, d'un seul tenant : un
// client qui se connecte la reçoit dans l'historique ou en direct, jamais deux fois.
func (s *shim) emit(data []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.record(data)
	s.broadcastLocked(frame{proto.MsgOutput, data})
}

func (s *shim) broadcast(f frame) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.broadcastLocked(f)
}

func (s *shim) broadcastLocked(f frame) {
	for c := range s.clients {
		select {
		case c.out <- f:
		default:
			// Client trop lent : on le déconnecte, il se reconnectera et
			// recevra l'historique à jour.
			delete(s.clients, c)
			c.close()
		}
	}
}

func (s *shim) drop(c *client) {
	s.mu.Lock()
	if _, ok := s.clients[c]; ok {
		delete(s.clients, c)
		c.close()
	}
	s.mu.Unlock()
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 128 + int(ws.Signal())
		}
		return ee.ExitCode()
	}
	return -1
}

func writeExitFile(path string, code int) {
	if path == "" {
		return
	}
	tmp := path + ".tmp"
	if os.WriteFile(tmp, []byte(strconv.Itoa(code)), 0o600) == nil {
		os.Rename(tmp, path)
	}
}

// ReadExitFile lit le code de sortie laissé par un shim terminé.
func ReadExitFile(path string) (int, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	n, err := strconv.Atoi(string(b))
	return n, err == nil
}
