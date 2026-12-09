//go:build linux

// Package install met en place bscreen sur la machine : dossiers, compte
// administrateur, pare-feu ufw et service systemd.
package install

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/w0l6/better-screen-linux/internal/auth"
	"github.com/w0l6/better-screen-linux/internal/config"
	"github.com/w0l6/better-screen-linux/internal/store"
)

const (
	BinPath      = "/usr/local/bin/bscreen"
	UnitPath     = "/etc/systemd/system/bscreen.service"
	rollbackUnit = "bscreen-ufw-rollback"
	ufwComment   = "bscreen"
)

const unitFile = `[Unit]
Description=bscreen - sessions de terminal persistantes
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=/usr/local/bin/bscreen daemon
Restart=always
RestartSec=2
# Les shims (un par session) doivent survivre à un redémarrage du service :
# seul le processus principal est arrêté.
KillMode=process

[Install]
WantedBy=multi-user.target
`

type Options struct {
	Yes  bool // ne pose aucune question
	Port int
}

// Run installe bscreen. out reçoit les messages destinés à la personne.
func Run(opts Options, out io.Writer) error {
	say := func(format string, a ...any) { fmt.Fprintf(out, format+"\n", a...) }

	if os.Geteuid() != 0 {
		return errors.New("lancez l'installation en root : sudo bscreen install")
	}
	if _, err := os.Stat("/run/systemd/system"); err != nil {
		return errors.New("systemd est introuvable : bscreen a besoin de systemd pour démarrer avec la machine")
	}
	if opts.Port == 0 {
		opts.Port = config.DefaultPort
	}
	interactive := !opts.Yes && term.IsTerminal(int(os.Stdin.Fd()))

	cfg, err := config.Load(config.DefaultPath)
	if err != nil {
		return err
	}
	cfg.Listen = fmt.Sprintf(":%d", opts.Port)

	// Le port doit être libre, sauf si c'est déjà bscreen qui l'occupe.
	if !serviceActive() {
		ln, err := net.Listen("tcp", cfg.Listen)
		if err != nil {
			return fmt.Errorf("le port %d est déjà utilisé par un autre programme", opts.Port)
		}
		ln.Close()
	}

	say("Installation de bscreen…")
	for _, d := range []struct {
		path string
		mode os.FileMode
	}{{filepath.Dir(config.DefaultPath), 0o755}, {cfg.DataDir, 0o700}, {cfg.SessionsDir(), 0o700}} {
		if err := os.MkdirAll(d.path, d.mode); err != nil {
			return err
		}
		_ = os.Chmod(d.path, d.mode)
	}

	if err := copySelf(); err != nil {
		return fmt.Errorf("copie du binaire vers %s : %w", BinPath, err)
	}

	lan, lanIP := detectLAN()
	if lan != nil && !contains(cfg.AllowedSubnets, lan.String()) {
		cfg.AllowedSubnets = append(cfg.AllowedSubnets, lan.String())
	}
	if err := config.Save(config.DefaultPath, cfg); err != nil {
		return err
	}

	st, err := store.Open(cfg.DBPath())
	if err != nil {
		return err
	}
	_ = os.Chmod(cfg.DBPath(), 0o600)
	password, created, err := ensureAdmin(st)
	st.Close()
	if err != nil {
		return err
	}

	if lan != nil {
		if err := setupFirewall(lan, opts.Port, interactive, say); err != nil {
			say("  ⚠ Pare-feu : %v", err)
		}
	} else {
		say("  ⚠ Réseau local introuvable : aucune règle de pare-feu ajoutée.")
	}

	if err := os.WriteFile(UnitPath, []byte(unitFile), 0o644); err != nil {
		return err
	}
	if err := run("systemctl", "daemon-reload"); err != nil {
		return err
	}
	if err := run("systemctl", "enable", "bscreen"); err != nil {
		return err
	}
	// restart prend en compte un nouveau binaire si bscreen tournait déjà ;
	// les sessions en cours ne sont pas coupées (KillMode=process).
	if err := run("systemctl", "restart", "bscreen"); err != nil {
		return err
	}

	host := "IP-de-la-machine"
	if lanIP != nil {
		host = lanIP.String()
	}
	say("")
	say("  bscreen est installé et démarré.")
	say("")
	say("  Interface web : http://%s:%d", host, opts.Port)
	if created {
		say("  Utilisateur   : admin")
		say("  Mot de passe  : %s", password)
		say("")
		say("  Ce mot de passe ne sera plus jamais affiché.")
		say("  Perdu ? sudo bscreen reset-admin")
	} else {
		say("  Les comptes existants sont conservés.")
		say("  Mot de passe admin perdu ? sudo bscreen reset-admin")
	}
	say("")
	return nil
}

// ensureAdmin crée le compte admin s'il n'existe aucun administrateur.
func ensureAdmin(st *store.Store) (password string, created bool, err error) {
	n, err := st.CountActiveAdmins()
	if err != nil || n > 0 {
		return "", false, err
	}
	password = auth.GeneratePassword(24)
	hash, err := auth.HashPassword(password)
	if err != nil {
		return "", false, err
	}
	if u, err := st.UserByName("admin"); err == nil {
		u.IsAdmin, u.Disabled = true, false
		if err := st.UpdateUser(u); err != nil {
			return "", false, err
		}
		return password, true, st.SetPassword(u.ID, hash)
	}
	return password, true, st.CreateUser(&store.User{Username: "admin", PassHash: hash, IsAdmin: true})
}

// ResetAdmin donne un nouveau mot de passe au compte admin (en le recréant
// ou le réactivant si besoin) et ferme ses connexions.
func ResetAdmin(out io.Writer) error {
	if os.Geteuid() != 0 {
		return errors.New("lancez la commande en root : sudo bscreen reset-admin")
	}
	cfg, err := config.Load(config.DefaultPath)
	if err != nil {
		return err
	}
	st, err := store.Open(cfg.DBPath())
	if err != nil {
		return err
	}
	defer st.Close()
	password := auth.GeneratePassword(24)
	hash, err := auth.HashPassword(password)
	if err != nil {
		return err
	}
	u, err := st.UserByName("admin")
	if errors.Is(err, store.ErrNotFound) {
		u = store.User{Username: "admin", PassHash: hash, IsAdmin: true}
		err = st.CreateUser(&u)
	} else if err == nil {
		u.IsAdmin, u.Disabled = true, false
		if err = st.UpdateUser(u); err == nil {
			err = st.SetPassword(u.ID, hash)
		}
	}
	if err != nil {
		return err
	}
	st.DeleteUserWebSessions(u.ID, "")
	st.Audit("root", "", "admin_password_reset", "admin", "via la ligne de commande")
	fmt.Fprintf(out, "\n  Nouveau mot de passe de admin : %s\n\n  Il ne sera plus jamais affiché.\n\n", password)
	return nil
}

// Uninstall arrête et retire le service. Les données restent sauf purge.
func Uninstall(purge bool, out io.Writer) error {
	if os.Geteuid() != 0 {
		return errors.New("lancez la commande en root : sudo bscreen uninstall")
	}
	cfg, _ := config.Load(config.DefaultPath)
	_ = run("systemctl", "disable", "--now", "bscreen")
	os.Remove(UnitPath)
	_ = run("systemctl", "daemon-reload")
	// Arrête les shims restants (et leurs programmes).
	_ = exec.Command("pkill", "-TERM", "-f", "^/usr/local/bin/bscreen shim").Run()
	if hasUFW() {
		port := config.DefaultPort
		if _, p, err := net.SplitHostPort(cfg.Listen); err == nil {
			port, _ = strconv.Atoi(p)
		}
		for _, subnet := range cfg.AllowedSubnets {
			_ = exec.Command("ufw", "delete", "allow", "from", subnet, "to", "any", "port", strconv.Itoa(port), "proto", "tcp").Run()
		}
	}
	os.Remove(BinPath)
	if purge {
		os.RemoveAll(cfg.DataDir)
		os.RemoveAll(filepath.Dir(config.DefaultPath))
		os.RemoveAll(cfg.RunDir)
		fmt.Fprintln(out, "bscreen est désinstallé, données comprises.")
	} else {
		fmt.Fprintf(out, "bscreen est désinstallé. Vos données restent dans %s (supprimez-les avec --purge).\n", cfg.DataDir)
	}
	return nil
}

// ---------- pare-feu ----------

func hasUFW() bool {
	_, err := exec.LookPath("ufw")
	return err == nil
}

func ufwActive() bool {
	out, err := exec.Command("ufw", "status").Output()
	return err == nil && strings.Contains(string(out), "Status: active")
}

func setupFirewall(lan *net.IPNet, port int, interactive bool, say func(string, ...any)) error {
	if !hasUFW() {
		if _, err := exec.LookPath("apt-get"); err != nil {
			return errors.New("ufw n'est pas installé et apt-get est introuvable : installez ufw puis relancez l'installation")
		}
		say("  Installation de ufw…")
		if err := run("apt-get", "install", "-y", "ufw"); err != nil {
			return fmt.Errorf("installation de ufw : %w", err)
		}
	}
	rule := []string{"allow", "from", lan.String(), "to", "any", "port", strconv.Itoa(port), "proto", "tcp", "comment", ufwComment}
	if ufwActive() {
		if err := run("ufw", rule...); err != nil {
			return err
		}
		say("  Pare-feu : port %d ouvert au réseau %s.", port, lan)
		return nil
	}
	return enableFirewall(rule, port, lan, interactive, say)
}

// enableFirewall active ufw sans risquer de couper l'accès SSH :
// sauvegarde, règles SSH posées avant l'activation, et minuteur qui
// désactive tout si personne ne confirme que SSH répond encore.
func enableFirewall(rule []string, port int, lan *net.IPNet, interactive bool, say func(string, ...any)) error {
	say("  ufw est inactif : activation sécurisée.")

	backup := filepath.Join(config.DefaultDataDir, "ufw-backup", time.Now().Format("20060102-150405"))
	if err := os.MkdirAll(filepath.Dir(backup), 0o700); err != nil {
		return err
	}
	if err := run("cp", "-a", "/etc/ufw", backup); err != nil {
		return fmt.Errorf("sauvegarde de /etc/ufw : %w", err)
	}
	say("  Règles actuelles sauvegardées dans %s.", backup)

	sshPorts := detectSSHPorts()
	clientIP := sshClientIP()
	if len(sshPorts) == 0 {
		sshPorts = []int{22}
		say("  Port SSH non détecté : on suppose le port 22.")
	}

	cmds := [][]string{
		{"default", "deny", "incoming"},
		{"default", "allow", "outgoing"},
	}
	for _, p := range sshPorts {
		if clientIP != "" {
			cmds = append(cmds, []string{"allow", "from", clientIP, "to", "any", "port", strconv.Itoa(p), "proto", "tcp", "comment", ufwComment + " ssh session en cours"})
		}
		cmds = append(cmds, []string{"limit", fmt.Sprintf("%d/tcp", p), "comment", ufwComment + " ssh"})
	}
	cmds = append(cmds, rule)
	for _, c := range cmds {
		if err := run("ufw", c...); err != nil {
			return err
		}
	}

	// Vérifie que les règles SSH sont bien en place avant d'activer.
	added, _ := exec.Command("ufw", "show", "added").Output()
	for _, p := range sshPorts {
		if !strings.Contains(string(added), strconv.Itoa(p)) {
			return fmt.Errorf("la règle SSH du port %d n'a pas été enregistrée : activation annulée", p)
		}
	}

	restore := fmt.Sprintf("ufw --force disable; rm -rf /etc/ufw && cp -a %s /etc/ufw", backup)
	_ = exec.Command("systemctl", "stop", rollbackUnit+".timer").Run()
	if err := run("systemd-run", "--unit="+rollbackUnit, "--on-active=120", "/bin/sh", "-c", restore); err != nil {
		return fmt.Errorf("minuteur de secours : %w", err)
	}
	if err := run("ufw", "--force", "enable"); err != nil {
		_ = exec.Command("/bin/sh", "-c", restore).Run()
		return err
	}

	cancelRollback := func() { _ = exec.Command("systemctl", "stop", rollbackUnit+".timer").Run() }
	if !interactive {
		cancelRollback()
		say("  Pare-feu activé : SSH (port %s) et port %d ouvert au réseau %s.", joinInts(sshPorts), port, lan)
		return nil
	}

	say("")
	say("  Le pare-feu est actif. Vérifiez que SSH répond encore, par exemple en")
	say("  ouvrant une nouvelle connexion SSH dans un autre terminal.")
	say("  Tapez OK puis Entrée pour garder le pare-feu. Sans réponse dans 2 minutes,")
	say("  il sera désactivé et vos anciennes règles restaurées.")
	fmt.Print("  > ")
	answer := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		answer <- strings.TrimSpace(line)
	}()
	select {
	case a := <-answer:
		if strings.EqualFold(a, "ok") {
			cancelRollback()
			say("  Pare-feu confirmé.")
			return nil
		}
		_ = exec.Command("/bin/sh", "-c", restore).Run()
		cancelRollback()
		return errors.New("pas de confirmation : pare-feu désactivé et anciennes règles restaurées")
	case <-time.After(115 * time.Second):
		return errors.New("pas de réponse : le minuteur de secours désactive le pare-feu")
	}
}

// detectSSHPorts lit les ports d'écoute de sshd.
func detectSSHPorts() []int {
	var ports []int
	seen := map[int]bool{}
	add := func(p int) {
		if p > 0 && p < 65536 && !seen[p] {
			seen[p] = true
			ports = append(ports, p)
		}
	}
	if out, err := exec.Command("sshd", "-T").Output(); err == nil {
		for _, line := range strings.Split(string(out), "\n") {
			if v, ok := strings.CutPrefix(line, "port "); ok {
				p, _ := strconv.Atoi(strings.TrimSpace(v))
				add(p)
			}
		}
	}
	if out, err := exec.Command("ss", "-Htlnp").Output(); err == nil {
		for _, line := range strings.Split(string(out), "\n") {
			if !strings.Contains(line, `"sshd"`) {
				continue
			}
			f := strings.Fields(line)
			if len(f) >= 4 {
				if i := strings.LastIndex(f[3], ":"); i >= 0 {
					p, _ := strconv.Atoi(f[3][i+1:])
					add(p)
				}
			}
		}
	}
	return ports
}

// sshClientIP trouve l'IP de la connexion SSH qui lance l'installation.
// sudo efface SSH_CONNECTION, d'où le repli sur `who -m`.
func sshClientIP() string {
	if v := os.Getenv("SSH_CONNECTION"); v != "" {
		if f := strings.Fields(v); len(f) > 0 && net.ParseIP(f[0]) != nil {
			return f[0]
		}
	}
	out, err := exec.Command("who", "-m").Output()
	if err != nil {
		return ""
	}
	s := string(out)
	i, j := strings.LastIndex(s, "("), strings.LastIndex(s, ")")
	if i >= 0 && j > i {
		if ip := net.ParseIP(s[i+1 : j]); ip != nil {
			return ip.String()
		}
	}
	return ""
}

// detectLAN trouve le sous-réseau de l'interface de la route par défaut.
func detectLAN() (*net.IPNet, net.IP) {
	iface := defaultRouteIface()
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, nil
	}
	for _, it := range ifaces {
		if iface != "" && it.Name != iface {
			continue
		}
		if it.Flags&net.FlagUp == 0 || it.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := it.Addrs()
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok || ipn.IP.To4() == nil {
				continue
			}
			network := &net.IPNet{IP: ipn.IP.Mask(ipn.Mask), Mask: ipn.Mask}
			return network, ipn.IP
		}
	}
	return nil, nil
}

func defaultRouteIface() string {
	f, err := os.Open("/proc/net/route")
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) > 2 && fields[1] == "00000000" {
			return fields[0]
		}
	}
	return ""
}

// ---------- divers ----------

func serviceActive() bool {
	return exec.Command("systemctl", "is-active", "--quiet", "bscreen").Run() == nil
}

func copySelf() error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if self, err = filepath.EvalSymlinks(self); err != nil {
		return err
	}
	if self == BinPath {
		return nil
	}
	src, err := os.Open(self)
	if err != nil {
		return err
	}
	defer src.Close()
	tmp := BinPath + ".new"
	dst, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(dst, src); err != nil {
		dst.Close()
		os.Remove(tmp)
		return err
	}
	if err := dst.Close(); err != nil {
		return err
	}
	// rename remplace le binaire même s'il tourne déjà.
	return os.Rename(tmp, BinPath)
}

func run(name string, args ...string) error {
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("%s %s : %s", name, strings.Join(args, " "), msg)
	}
	return nil
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func joinInts(v []int) string {
	s := make([]string, len(v))
	for i, n := range v {
		s[i] = strconv.Itoa(n)
	}
	return strings.Join(s, ", ")
}
