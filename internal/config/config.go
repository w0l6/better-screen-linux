// Package config lit et écrit /etc/bscreen/config.json.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
)

const (
	DefaultPath    = "/etc/bscreen/config.json"
	DefaultDataDir = "/var/lib/bscreen"
	DefaultRunDir  = "/run/bscreen"
	DefaultPort    = 3080
)

type Config struct {
	// Listen est l'adresse d'écoute du serveur web, par exemple ":3080".
	Listen string `json:"listen"`
	// AllowedSubnets liste les réseaux autorisés en plus des plages privées
	// et du loopback. L'installation y met le sous-réseau local détecté.
	AllowedSubnets []string `json:"allowed_subnets"`
	// PrivateOnly refuse toute IP source publique, même si le pare-feu laisse passer.
	PrivateOnly bool   `json:"private_only"`
	DataDir     string `json:"data_dir"`
	RunDir      string `json:"run_dir"`
}

func Default() Config {
	return Config{
		Listen:      fmt.Sprintf(":%d", DefaultPort),
		PrivateOnly: true,
		DataDir:     DefaultDataDir,
		RunDir:      DefaultRunDir,
	}
}

// Load lit la configuration ; un fichier absent donne la configuration par défaut.
func Load(path string) (Config, error) {
	c := Default()
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return c, fmt.Errorf("%s : %w", path, err)
	}
	if c.Listen == "" {
		c.Listen = Default().Listen
	}
	if c.DataDir == "" {
		c.DataDir = DefaultDataDir
	}
	if c.RunDir == "" {
		c.RunDir = DefaultRunDir
	}
	for _, s := range c.AllowedSubnets {
		if _, _, err := net.ParseCIDR(s); err != nil {
			return c, fmt.Errorf("%s : sous-réseau invalide %q", path, s)
		}
	}
	return c, nil
}

func Save(path string, c Config) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(c, "", "  ")
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

func (c Config) DBPath() string        { return filepath.Join(c.DataDir, "bscreen.db") }
func (c Config) SessionsDir() string   { return filepath.Join(c.DataDir, "sessions") }
func (c Config) SocketsDir() string    { return filepath.Join(c.RunDir, "sessions") }
func (c Config) ControlSocket() string { return filepath.Join(c.RunDir, "control.sock") }
func (c Config) SessionDir(id int64) string {
	return filepath.Join(c.SessionsDir(), fmt.Sprint(id))
}
