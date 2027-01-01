//go:build linux

package shim

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/w0l6/better-screen-linux/internal/proto"
)

// Le binaire de test joue le rôle du shim quand EnvConfig est défini.
func TestMain(m *testing.M) {
	if os.Getenv(EnvConfig) != "" {
		os.Exit(Main())
	}
	os.Exit(m.Run())
}

// launch démarre un vrai shim, comme le fait le service.
func launch(t *testing.T, command, cwd string) (Config, chan struct{}) {
	t.Helper()
	dir := t.TempDir()
	cfg := Config{
		Socket: filepath.Join(dir, "s.sock"), ExitFile: filepath.Join(dir, "exit"), LogFile: filepath.Join(dir, "log"),
		Shell: "/bin/sh", Command: command, Cwd: cwd,
		Env: []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=" + dir},
		UID: uint32(os.Getuid()), GID: uint32(os.Getgid()),
	}
	cmd := exec.Command(os.Args[0])
	cmd.Env = []string{EnvConfig + "=" + EncodeConfig(cfg)}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { cmd.Wait(); close(done) }()
	t.Cleanup(func() { cmd.Process.Kill(); <-done })
	return cfg, done
}

func history(cfg Config) string {
	b, _ := os.ReadFile(cfg.LogFile)
	return string(b)
}

// dialReady attend que le programme affiche « pret », puis se connecte.
func dialReady(t *testing.T, cfg Config) *proto.Conn {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if strings.Contains(history(cfg), "pret") {
			nc, err := net.Dial("unix", cfg.Socket)
			if err != nil {
				t.Fatal(err)
			}
			conn := proto.NewConn(nc)
			t.Cleanup(func() { conn.Close() })
			return conn
		}
	}
	t.Fatalf("le programme n'a pas démarré : %q", history(cfg))
	return nil
}

func waitExit(t *testing.T, cfg Config, done chan struct{}) int {
	t.Helper()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("le programme tourne toujours : %q", history(cfg))
	}
	code, ok := ReadExitFile(cfg.ExitFile)
	if !ok {
		t.Fatal("code de sortie absent")
	}
	return code
}

func TestCtrlCInterrompt(t *testing.T) {
	cfg, done := launch(t, "trap 'exit 42' INT; echo pret; while :; do sleep 0.1; done", "/")
	conn := dialReady(t, cfg)
	if err := conn.Write(proto.MsgInput, []byte{3}); err != nil {
		t.Fatal(err)
	}
	if code := waitExit(t, cfg, done); code != 42 {
		t.Fatalf("code %d, attendu 42", code)
	}
}

// Le sous-processus tient aussi le terminal : le shim ne se termine que si
// tout le groupe a reçu le signal (cas de « npm run start »).
func TestSignalAtteintLesEnfants(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL} {
		t.Run(sig.String(), func(t *testing.T) {
			cfg, done := launch(t, "sh -c 'echo pret; sleep 60; :'; :", "/")
			conn := dialReady(t, cfg)
			if err := conn.Write(proto.MsgSignal, []byte{byte(sig)}); err != nil {
				t.Fatal(err)
			}
			if code := waitExit(t, cfg, done); code != 128+int(sig) {
				t.Fatalf("code %d, attendu %d", code, 128+int(sig))
			}
		})
	}
}

func TestSignauxNonIgnores(t *testing.T) {
	cfg, done := launch(t, "grep SigIgn /proc/self/status", "/")
	waitExit(t, cfg, done)
	if h := history(cfg); !strings.Contains(h, "SigIgn:\t0000000000000000") {
		t.Fatalf("le programme hérite de signaux ignorés : %q", h)
	}
}

func TestDossierAbsent(t *testing.T) {
	cfg, done := launch(t, "true", "/dossier/absent")
	if code := waitExit(t, cfg, done); code != 127 {
		t.Fatalf("code %d, attendu 127", code)
	}
	if h := history(cfg); !strings.Contains(h, "le dossier /dossier/absent n'existe pas") {
		t.Fatalf("message peu clair : %q", h)
	}
}

func TestEffacerGardeLeFichier(t *testing.T) {
	cfg, _ := launch(t, "echo pret; sleep 60", "/")
	a, b := dialReady(t, cfg), dialReady(t, cfg)
	if err := a.Write(proto.MsgClear, nil); err != nil {
		t.Fatal(err)
	}
	// L'autre client reçoit l'effacement en direct ou dans son historique.
	for got := ""; !strings.Contains(got, proto.ClearScreen); {
		typ, data, err := b.Read()
		if err != nil {
			t.Fatal(err)
		}
		if typ == proto.MsgOutput || typ == proto.MsgBacklog {
			got += string(data)
		}
	}
	if h := history(cfg); !strings.Contains(h, "pret") || !strings.HasSuffix(h, proto.ClearScreen) {
		t.Fatalf("historique inattendu : %q", h)
	}
}
