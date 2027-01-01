//go:build linux

// Package install met en place bscreen sur la machine : dossiers, compte
// administrateur et service systemd.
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
	"strings"

	"github.com/w0l6/better-screen-linux/internal/auth"
	"github.com/w0l6/better-screen-linux/internal/config"
	"github.com/w0l6/better-screen-linux/internal/store"
)

const (
	BinPath  = "/usr/local/bin/bscreen"
	UnitPath = "/etc/systemd/system/bscreen.service"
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
	Yes  bool // ne pose aucune question (gardé pour compatibilité de --yes)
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
