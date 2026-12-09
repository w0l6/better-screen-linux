// Package sysuser lit les comptes Linux dans /etc/passwd et /etc/group.
package sysuser

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

var (
	passwdPath = "/etc/passwd"
	groupPath  = "/etc/group"
)

type Account struct {
	Name   string   `json:"name"`
	UID    uint32   `json:"uid"`
	GID    uint32   `json:"gid"`
	Home   string   `json:"home"`
	Shell  string   `json:"shell"`
	Groups []uint32 `json:"-"`
}

// UsableShell renvoie le shell à utiliser pour lancer une commande : celui
// du compte, ou /bin/sh pour les comptes sans shell (nologin, false).
func (a Account) UsableShell() string {
	base := filepath.Base(a.Shell)
	if a.Shell == "" || base == "nologin" || base == "false" {
		return "/bin/sh"
	}
	return a.Shell
}

func parsePasswd() ([]Account, error) {
	f, err := os.Open(passwdPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []Account
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		p := strings.Split(line, ":")
		if len(p) < 7 {
			continue
		}
		uid, err1 := strconv.ParseUint(p[2], 10, 32)
		gid, err2 := strconv.ParseUint(p[3], 10, 32)
		if err1 != nil || err2 != nil {
			continue
		}
		out = append(out, Account{Name: p[0], UID: uint32(uid), GID: uint32(gid), Home: p[5], Shell: p[6]})
	}
	return out, sc.Err()
}

// supplementaryGroups renvoie les groupes secondaires d'un compte.
func supplementaryGroups(name string, primary uint32) []uint32 {
	groups := []uint32{primary}
	f, err := os.Open(groupPath)
	if err != nil {
		return groups
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		p := strings.Split(sc.Text(), ":")
		if len(p) < 4 {
			continue
		}
		for _, m := range strings.Split(p[3], ",") {
			if m == name {
				if gid, err := strconv.ParseUint(p[2], 10, 32); err == nil && uint32(gid) != primary {
					groups = append(groups, uint32(gid))
				}
			}
		}
	}
	return groups
}

// Lookup trouve un compte par son nom.
func Lookup(name string) (Account, error) {
	all, err := parsePasswd()
	if err != nil {
		return Account{}, err
	}
	for _, a := range all {
		if a.Name == name {
			a.Groups = supplementaryGroups(a.Name, a.GID)
			return a, nil
		}
	}
	return Account{}, fmt.Errorf("l'utilisateur Linux %q n'existe pas", name)
}

// List renvoie les comptes Linux, ceux des personnes (UID ≥ 1000) d'abord.
func List() ([]Account, error) {
	all, err := parsePasswd()
	if err != nil {
		return nil, err
	}
	var out []Account
	for _, a := range all {
		if a.Name == "nobody" || a.UID == 65534 {
			continue
		}
		out = append(out, a)
	}
	sort.SliceStable(out, func(i, j int) bool {
		hi, hj := out[i].UID >= 1000, out[j].UID >= 1000
		if hi != hj {
			return hi
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}
