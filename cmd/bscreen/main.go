//go:build linux

// bscreen : un remplaçant de GNU screen, avec interface web, comptes et
// droits, et relance des sessions au démarrage de la machine.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/w0l6/better-screen-linux/internal/config"
	"github.com/w0l6/better-screen-linux/internal/install"
	"github.com/w0l6/better-screen-linux/internal/server"
	"github.com/w0l6/better-screen-linux/internal/shim"
	"github.com/w0l6/better-screen-linux/internal/store"
	"github.com/w0l6/better-screen-linux/internal/supervisor"
	"github.com/w0l6/better-screen-linux/internal/sysuser"
	"github.com/w0l6/better-screen-linux/web"
)

// version est remplacée à la compilation : -ldflags "-X main.version=v1.0.0"
var version = "dev"

const usage = `bscreen : sessions de terminal persistantes, avec interface web.

Utilisation :
  sudo bscreen install [--yes] [--port 3080]   installe et démarre le service
  sudo bscreen reset-admin                     donne un nouveau mot de passe à admin
  sudo bscreen ls                              liste les sessions
  sudo bscreen attach <session>                ouvre une session dans ce terminal
  sudo bscreen uninstall [--purge]             désinstalle (--purge efface les données)
  bscreen version                              affiche la version

Commandes internes : daemon (le service), shim (tient une session).
`

func main() {
	log.SetFlags(0)
	if len(os.Args) < 2 {
		fmt.Print(usage)
		os.Exit(2)
	}
	cmd, args := os.Args[1], os.Args[2:]
	var err error
	switch cmd {
	case "shim":
		os.Exit(shim.Main())
	case "daemon":
		err = runDaemon(args)
	case "install":
		fs := flag.NewFlagSet("install", flag.ExitOnError)
		yes := fs.Bool("yes", false, "ne pose aucune question")
		port := fs.Int("port", config.DefaultPort, "port de l'interface web")
		fs.Parse(args)
		err = install.Run(install.Options{Yes: *yes, Port: *port}, os.Stdout)
	case "uninstall":
		fs := flag.NewFlagSet("uninstall", flag.ExitOnError)
		purge := fs.Bool("purge", false, "efface aussi les données")
		fs.Parse(args)
		err = install.Uninstall(*purge, os.Stdout)
	case "reset-admin":
		err = install.ResetAdmin(os.Stdout)
	case "ls", "list":
		err = listSessions()
	case "attach", "a":
		if len(args) != 1 {
			err = errors.New("indiquez le nom de la session : sudo bscreen attach <session>")
		} else {
			err = attach(args[0])
		}
	case "version", "--version", "-v":
		fmt.Println("bscreen", version)
	case "help", "--help", "-h":
		fmt.Print(usage)
	default:
		fmt.Fprintf(os.Stderr, "Commande inconnue : %s\n\n%s", cmd, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "bscreen :", err)
		os.Exit(1)
	}
}

type linuxUsers struct{}

func (linuxUsers) Exists(name string) bool {
	_, err := sysuser.Lookup(name)
	return err == nil
}

func (linuxUsers) Names() []string {
	accs, _ := sysuser.List()
	names := make([]string, 0, len(accs))
	for _, a := range accs {
		names = append(names, a.Name)
	}
	return names
}

func runDaemon(args []string) error {
	fs := flag.NewFlagSet("daemon", flag.ExitOnError)
	cfgPath := fs.String("config", config.DefaultPath, "fichier de configuration")
	fs.Parse(args)

	if os.Geteuid() != 0 {
		return errors.New("le service doit tourner en root pour lancer les sessions sous d'autres comptes")
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	for _, d := range []string{cfg.DataDir, cfg.SessionsDir(), cfg.RunDir, cfg.SocketsDir()} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	st, err := store.Open(cfg.DBPath())
	if err != nil {
		return err
	}
	defer st.Close()

	self, err := os.Executable()
	if err != nil {
		return err
	}
	self, _ = filepath.EvalSymlinks(self)

	sup := supervisor.New(cfg, st, self)
	sup.Recover()

	srv := server.New(cfg, st, sup, linuxUsers{}, web.Files, version)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go srv.PurgeLoop(ctx)

	httpSrv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	errc := make(chan error, 1)
	go func() { errc <- httpSrv.ListenAndServe() }()
	log.Printf("bscreen %s : interface web sur %s", version, cfg.Listen)

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	// Les sessions continuent : seuls le serveur web et le service s'arrêtent.
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(shutdownCtx)
	log.Print("bscreen : arrêt du service, les sessions continuent de tourner")
	return nil
}

func openStore() (*store.Store, config.Config, error) {
	if os.Geteuid() != 0 {
		return nil, config.Config{}, errors.New("cette commande doit être lancée en root (sudo)")
	}
	cfg, err := config.Load(config.DefaultPath)
	if err != nil {
		return nil, cfg, err
	}
	if _, err := os.Stat(cfg.DBPath()); err != nil {
		return nil, cfg, errors.New("bscreen n'est pas installé : lancez sudo bscreen install")
	}
	st, err := store.Open(cfg.DBPath())
	return st, cfg, err
}

var stateNames = map[string]string{
	store.StateRunning:    "en marche",
	store.StateStopped:    "arrêtée",
	store.StateExited:     "terminée",
	store.StateRestarting: "relance prévue",
	store.StateCrashloop:  "redémarre en boucle",
}

func listSessions() error {
	st, _, err := openStore()
	if err != nil {
		return err
	}
	defer st.Close()
	sessions, err := st.ListSessions()
	if err != nil {
		return err
	}
	if len(sessions) == 0 {
		fmt.Println("Aucune session. Créez-en une depuis l'interface web.")
		return nil
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "SESSION\tÉTAT\tDEPUIS\tUTILISATEUR\tCOMMANDE")
	for _, x := range sessions {
		since := "-"
		if x.State == store.StateRunning && x.StartedAt != nil {
			since = time.Since(*x.StartedAt).Round(time.Minute).String()
		}
		state := stateNames[x.State]
		if x.State == store.StateExited && x.ExitCode != nil {
			state = fmt.Sprintf("terminée (code %d)", *x.ExitCode)
		}
		cmd := x.Command
		if cmd == "" {
			cmd = "(shell)"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", x.Name, state, since, x.RunAs, cmd)
	}
	return w.Flush()
}
