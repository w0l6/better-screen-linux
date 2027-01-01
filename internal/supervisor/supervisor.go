//go:build linux

// Package supervisor pilote les sessions : il lance un shim par session,
// s'y reconnecte quand le service redémarre, relance les programmes selon
// leur politique et diffuse la sortie aux clients web.
package supervisor

import (
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/w0l6/better-screen-linux/internal/config"
	"github.com/w0l6/better-screen-linux/internal/proto"
	"github.com/w0l6/better-screen-linux/internal/ring"
	"github.com/w0l6/better-screen-linux/internal/shim"
	"github.com/w0l6/better-screen-linux/internal/store"
	"github.com/w0l6/better-screen-linux/internal/sysuser"
)

const (
	ringSize        = 512 << 10        // historique envoyé à un client qui s'attache
	crashWindow     = 60 * time.Second // fenêtre de comptage des échecs
	crashLimit      = 5                // échecs dans la fenêtre avant crashloop
	maxBackoff      = 60 * time.Second
	stopGracePeriod = 10 * time.Second
)

type Manager struct {
	cfg  config.Config
	st   *store.Store
	self string

	mu      sync.Mutex
	runners map[int64]*runner
}

type runner struct {
	m  *Manager
	id int64

	mu           sync.Mutex
	conn         *proto.Conn
	starting     bool
	gen          int
	ring         *ring.Buffer
	subs         map[*Sub]struct{}
	stopping     bool
	restartAfter bool
	timer        *time.Timer
	failures     []time.Time
	started      time.Time
}

// New crée le gestionnaire. self est le chemin du binaire bscreen, relancé
// en mode shim pour chaque session.
func New(cfg config.Config, st *store.Store, self string) *Manager {
	return &Manager{cfg: cfg, st: st, self: self, runners: map[int64]*runner{}}
}

func (m *Manager) runner(id int64) *runner {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.runners[id]
	if !ok {
		r = &runner{m: m, id: id, ring: ring.New(ringSize), subs: map[*Sub]struct{}{}}
		r.loadLogTail()
		m.runners[id] = r
	}
	return r
}

func (m *Manager) socketPath(id int64) string {
	return filepath.Join(m.cfg.SocketsDir(), fmt.Sprintf("%d.sock", id))
}

func (m *Manager) exitPath(id int64) string {
	return filepath.Join(m.cfg.SocketsDir(), fmt.Sprintf("%d.exit", id))
}

func (m *Manager) logPath(id int64) string {
	return filepath.Join(m.cfg.SessionDir(id), "output.log")
}

// Recover est appelé au démarrage du service. Il se rattache aux shims
// encore vivants et, si la machine a redémarré, relance les sessions
// marquées « au démarrage ».
func (m *Manager) Recover() {
	for _, dir := range []string{m.cfg.SocketsDir(), m.cfg.SessionsDir()} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			log.Printf("création de %s : %v", dir, err)
		}
	}
	bootID := readBootID()
	rebooted := bootID != "" && m.st.Meta("boot_id") != bootID
	_ = m.st.SetMeta("boot_id", bootID)

	sessions, err := m.st.ListSessions()
	if err != nil {
		log.Printf("lecture des sessions : %v", err)
		return
	}
	for _, x := range sessions {
		r := m.runner(x.ID)
		if conn, err := net.DialTimeout("unix", m.socketPath(x.ID), time.Second); err == nil {
			log.Printf("session %s : shim retrouvé, reconnexion", x.Name)
			r.attach(proto.NewConn(conn))
			continue
		}
		switch {
		case rebooted && x.Autostart:
			log.Printf("session %s : relance après le redémarrage de la machine", x.Name)
			banner := fmt.Sprintf("Session relancée le %s, après le redémarrage de la machine", time.Now().Format("02/01/2006 à 15:04"))
			if err := m.start(x.ID, banner); err != nil {
				log.Printf("session %s : %v", x.Name, err)
			}
		case rebooted:
			_ = m.st.SetSessionState(x.ID, store.StateStopped, 0, nil, x.ExitCode)
		case x.State == store.StateRunning:
			// Même démarrage, mais le shim a disparu pendant que le service
			// était arrêté : on traite sa fin comme une sortie normale.
			code, ok := shim.ReadExitFile(m.exitPath(x.ID))
			if !ok {
				code = -1
			}
			r.mu.Lock()
			gen := r.gen
			r.mu.Unlock()
			r.handleExit(gen, code)
		case x.State == store.StateRestarting:
			if err := m.start(x.ID, "Relance après un arrêt du service"); err != nil {
				log.Printf("session %s : %v", x.Name, err)
			}
		}
	}
}

// Start lance une session arrêtée.
func (m *Manager) Start(id int64) error {
	r := m.runner(id)
	r.mu.Lock()
	r.failures = nil
	if r.timer != nil {
		r.timer.Stop()
		r.timer = nil
	}
	r.mu.Unlock()
	return m.start(id, "")
}

func (m *Manager) start(id int64, banner string) error {
	r := m.runner(id)
	r.mu.Lock()
	if r.conn != nil || r.starting {
		r.mu.Unlock()
		return errors.New("la session est déjà en marche")
	}
	r.starting = true
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		r.starting = false
		r.mu.Unlock()
	}()

	x, err := m.st.SessionByID(id)
	if err != nil {
		return err
	}
	acc, err := sysuser.Lookup(x.RunAs)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(m.cfg.SessionDir(id), 0o700); err != nil {
		return err
	}
	if err := os.MkdirAll(m.cfg.SocketsDir(), 0o700); err != nil {
		return err
	}
	cwd := x.Cwd
	if cwd == "" {
		cwd = acc.Home
	}
	if banner != "" {
		banner = fmt.Sprintf("\r\n\x1b[33m── %s ──\x1b[0m\r\n", banner)
	}
	cfg := shim.Config{
		ID:       id,
		Socket:   m.socketPath(id),
		ExitFile: m.exitPath(id),
		LogFile:  m.logPath(id),
		LogMax:   int64(x.Scrollback) << 20,
		RingSize: ringSize,
		Banner:   banner,
		Shell:    acc.UsableShell(),
		Command:  x.Command,
		Cwd:      cwd,
		Env:      buildEnv(acc, x),
		UID:      acc.UID,
		GID:      acc.GID,
		Groups:   acc.Groups,
		Cols:     120,
		Rows:     32,
	}
	os.Remove(cfg.ExitFile)
	cmd := exec.Command(m.self, "shim")
	cmd.Env = []string{shim.EnvConfig + "=" + shim.EncodeConfig(cfg)}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("lancement du shim : %w", err)
	}
	go cmd.Wait() // ramasse le shim s'il meurt avant le service

	var conn net.Conn
	deadline := time.Now().Add(5 * time.Second)
	for {
		conn, err = net.Dial("unix", cfg.Socket)
		if err == nil {
			break
		}
		if code, ok := shim.ReadExitFile(cfg.ExitFile); ok {
			// Le programme n'a pas pu démarrer : le shim a écrit pourquoi
			// dans l'historique.
			r.loadLogTail()
			r.broadcast(Msg{KindReset, r.ring.Bytes()})
			r.mu.Lock()
			r.gen++
			gen := r.gen
			r.started = time.Now()
			r.mu.Unlock()
			go r.handleExit(gen, code)
			return nil
		}
		if time.Now().After(deadline) {
			return errors.New("le shim ne répond pas")
		}
		time.Sleep(50 * time.Millisecond)
	}
	r.attach(proto.NewConn(conn))
	return nil
}

// attach branche le runner sur la connexion d'un shim et lit ses trames.
func (r *runner) attach(conn *proto.Conn) {
	r.mu.Lock()
	r.conn = conn
	r.gen++
	gen := r.gen
	r.stopping, r.restartAfter = false, false
	// Remplacé par l'heure réelle dès MsgInfo. Si le programme ne démarre pas,
	// évite de compter la durée du lancement précédent, ce qui remettrait à
	// zéro le compteur d'échecs.
	r.started = time.Now()
	r.mu.Unlock()

	go func() {
		code, gotExit := -1, false
		for {
			typ, data, err := conn.Read()
			if err != nil {
				break
			}
			switch typ {
			case proto.MsgInfo:
				info, err := proto.DecodeInfo(data)
				if err == nil {
					r.mu.Lock()
					r.started = info.Started
					r.mu.Unlock()
					started := info.Started
					_ = r.m.st.SetSessionState(r.id, store.StateRunning, info.PID, &started, nil)
					r.broadcastStatus()
				}
			case proto.MsgBacklog:
				r.mu.Lock()
				r.ring.Reset(data)
				r.mu.Unlock()
				r.broadcast(Msg{KindReset, data})
			case proto.MsgOutput:
				r.mu.Lock()
				r.ring.Write(data)
				r.fanout(Msg{KindOutput, data})
				r.mu.Unlock()
			case proto.MsgExit:
				code, gotExit = proto.DecodeExit(data), true
			}
		}
		conn.Close()
		if !gotExit {
			if c, ok := shim.ReadExitFile(r.m.exitPath(r.id)); ok {
				code = c
			}
		}
		r.handleExit(gen, code)
	}()
}

// handleExit applique la politique de relance quand le programme s'arrête.
func (r *runner) handleExit(gen, code int) {
	r.mu.Lock()
	if gen != r.gen {
		r.mu.Unlock()
		return
	}
	r.conn = nil
	stopping, restartAfter := r.stopping, r.restartAfter
	r.stopping, r.restartAfter = false, false
	ranFor := time.Since(r.started)
	r.mu.Unlock()

	exit := &code
	x, err := r.m.st.SessionByID(r.id)
	if err != nil {
		return // session supprimée
	}
	if restartAfter {
		_ = r.m.st.SetSessionState(r.id, store.StateStopped, 0, nil, exit)
		if err := r.m.Start(r.id); err != nil {
			log.Printf("session %s : %v", x.Name, err)
		}
		r.broadcastStatus()
		return
	}
	if stopping {
		_ = r.m.st.SetSessionState(r.id, store.StateStopped, 0, nil, exit)
		r.broadcastStatus()
		return
	}
	relaunch := x.Restart == store.RestartAlways || (x.Restart == store.RestartOnFailure && code != 0)
	if !relaunch {
		_ = r.m.st.SetSessionState(r.id, store.StateExited, 0, nil, exit)
		r.broadcastStatus()
		return
	}

	r.mu.Lock()
	now := time.Now()
	if ranFor > crashWindow {
		r.failures = nil
	}
	var recent []time.Time
	for _, t := range r.failures {
		if now.Sub(t) < crashWindow {
			recent = append(recent, t)
		}
	}
	r.failures = append(recent, now)
	n := len(r.failures)
	r.mu.Unlock()

	if n >= crashLimit {
		log.Printf("session %s : %d échecs en moins d'une minute, relances suspendues", x.Name, n)
		_ = r.m.st.SetSessionState(r.id, store.StateCrashloop, 0, nil, exit)
		r.broadcastStatus()
		return
	}
	delay := time.Second << (n - 1)
	if delay > maxBackoff {
		delay = maxBackoff
	}
	_ = r.m.st.SetSessionState(r.id, store.StateRestarting, 0, nil, exit)
	r.broadcastStatus()
	banner := fmt.Sprintf("Relancée le %s, après un arrêt avec le code %d", time.Now().Add(delay).Format("02/01/2006 à 15:04:05"), code)
	r.mu.Lock()
	r.timer = time.AfterFunc(delay, func() {
		r.mu.Lock()
		r.timer = nil
		r.mu.Unlock()
		if err := r.m.start(r.id, banner); err != nil {
			log.Printf("session %s : relance impossible : %v", x.Name, err)
		}
	})
	r.mu.Unlock()
}

// Stop arrête une session : SIGTERM, puis SIGKILL après 10 s.
func (m *Manager) Stop(id int64) error {
	return m.stop(id, false)
}

// Restart arrête puis relance une session (ou la lance si elle est arrêtée).
func (m *Manager) Restart(id int64) error {
	return m.stop(id, true)
}

func (m *Manager) stop(id int64, restart bool) error {
	r := m.runner(id)
	r.mu.Lock()
	if r.timer != nil {
		r.timer.Stop()
		r.timer = nil
	}
	conn, gen := r.conn, r.gen
	if conn == nil {
		r.mu.Unlock()
		if restart {
			return m.Start(id)
		}
		x, err := m.st.SessionByID(id)
		if err != nil {
			return err
		}
		_ = m.st.SetSessionState(id, store.StateStopped, 0, nil, x.ExitCode)
		r.broadcastStatus()
		return nil
	}
	r.stopping, r.restartAfter = true, restart
	r.mu.Unlock()

	_ = conn.Write(proto.MsgSignal, []byte{byte(syscall.SIGTERM)})
	go func() {
		time.Sleep(stopGracePeriod)
		r.mu.Lock()
		still := r.conn == conn && r.gen == gen
		r.mu.Unlock()
		if still {
			_ = conn.Write(proto.MsgSignal, []byte{byte(syscall.SIGKILL)})
		}
	}()
	return nil
}

// Running dit si le programme d'une session tourne.
func (m *Manager) Running(id int64) bool {
	r := m.runner(id)
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.conn != nil
}

// Input envoie des octets tapés au clavier.
func (m *Manager) Input(id int64, data []byte) error {
	return m.send(id, proto.MsgInput, data)
}

// Resize change la taille du terminal.
func (m *Manager) Resize(id int64, cols, rows int) error {
	return m.send(id, proto.MsgResize, proto.EncodeResize(cols, rows))
}

// Signal envoie un signal au programme et à ses enfants.
func (m *Manager) Signal(id int64, sig syscall.Signal) error {
	return m.send(id, proto.MsgSignal, []byte{byte(sig)})
}

// Clear vide la console pour tous ceux qui la regardent. Le fichier
// d'historique reste complet.
func (m *Manager) Clear(id int64) error {
	r := m.runner(id)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.conn != nil {
		return r.conn.Write(proto.MsgClear, nil)
	}
	if r.starting {
		return errors.New("la session est en train de démarrer, réessayez")
	}
	// Aucun shim ne tient le fichier : on y écrit directement.
	f, err := os.OpenFile(m.logPath(id), os.O_WRONLY|os.O_APPEND, 0o600)
	if errors.Is(err, os.ErrNotExist) {
		return nil // jamais lancée : rien à effacer
	}
	if err != nil {
		return err
	}
	defer f.Close()
	data := []byte(proto.ClearScreen)
	if _, err := f.Write(data); err != nil {
		return err
	}
	r.ring.Write(data)
	r.fanout(Msg{KindOutput, data})
	return nil
}

func (m *Manager) send(id int64, typ byte, data []byte) error {
	r := m.runner(id)
	r.mu.Lock()
	conn := r.conn
	r.mu.Unlock()
	if conn == nil {
		return errors.New("la session n'est pas en marche")
	}
	return conn.Write(typ, data)
}

// Subscribe abonne un client à une session. Il reçoit d'abord l'historique,
// puis la sortie en direct.
func (m *Manager) Subscribe(id int64) (*Sub, []byte) {
	r := m.runner(id)
	s := &Sub{C: make(chan Msg, 1024)}
	r.mu.Lock()
	backlog := r.ring.Bytes()
	r.subs[s] = struct{}{}
	r.mu.Unlock()
	return s, backlog
}

func (m *Manager) Unsubscribe(id int64, s *Sub) {
	r := m.runner(id)
	r.mu.Lock()
	if _, ok := r.subs[s]; ok {
		delete(r.subs, s)
		s.close()
	}
	r.mu.Unlock()
}

// Forget oublie une session supprimée et efface ses fichiers. La session doit
// être arrêtée.
func (m *Manager) Forget(id int64) {
	m.mu.Lock()
	r := m.runners[id]
	delete(m.runners, id)
	m.mu.Unlock()
	if r != nil {
		r.mu.Lock()
		if r.timer != nil {
			r.timer.Stop()
		}
		r.gen++
		for s := range r.subs {
			s.close()
		}
		r.subs = map[*Sub]struct{}{}
		r.mu.Unlock()
	}
	os.RemoveAll(m.cfg.SessionDir(id))
	os.Remove(m.exitPath(id))
}

// fanout envoie un message aux abonnés ; r.mu doit être tenu.
func (r *runner) fanout(msg Msg) {
	for s := range r.subs {
		select {
		case s.C <- msg:
		default:
			delete(r.subs, s)
			s.close()
		}
	}
}

func (r *runner) broadcast(msg Msg) {
	r.mu.Lock()
	r.fanout(msg)
	r.mu.Unlock()
}

func (r *runner) broadcastStatus() { r.broadcast(Msg{Kind: KindStatus}) }

// loadLogTail charge la fin du fichier d'historique dans le tampon, pour
// montrer la sortie d'une session arrêtée.
func (r *runner) loadLogTail() {
	f, err := os.Open(r.m.logPath(r.id))
	if err != nil {
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return
	}
	n := st.Size()
	if n > ringSize {
		n = ringSize
	}
	buf := make([]byte, n)
	if _, err := f.ReadAt(buf, st.Size()-n); err == nil {
		r.ring.Reset(buf)
	}
}

func buildEnv(acc sysuser.Account, x store.Session) []string {
	env := []string{
		"HOME=" + acc.Home,
		"USER=" + acc.Name,
		"LOGNAME=" + acc.Name,
		"SHELL=" + acc.UsableShell(),
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"TERM=xterm-256color",
		"COLORTERM=truecolor",
		"LANG=C.UTF-8",
		"BSCREEN_SESSION=" + x.Name,
	}
	return append(env, x.Env...)
}

func readBootID() string {
	b, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}
