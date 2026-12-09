#!/bin/sh
# Installe ou met à jour bscreen en une commande :
#
#   curl -fsSL https://raw.githubusercontent.com/w0l6/better-screen-linux/main/install.sh | sudo sh
#
# Options transmises à `bscreen install`, par exemple :
#   curl -fsSL .../install.sh | sudo sh -s -- --port 8080 --yes
#
# Variable facultative : BSCREEN_VERSION=v1.0.0 pour une version précise.

set -eu

REPO="w0l6/better-screen-linux"

say() { printf '%s\n' "$*"; }
fail() { printf 'bscreen : %s\n' "$*" >&2; exit 1; }

# Tout est dans main : si le téléchargement du script est coupé en route,
# rien ne s'exécute à moitié.
main() {
	[ "$(uname -s)" = "Linux" ] || fail "bscreen ne fonctionne que sous Linux."

	case "$(uname -m)" in
		x86_64 | amd64) arch=amd64 ;;
		aarch64 | arm64) arch=arm64 ;;
		*) fail "processeur $(uname -m) non pris en charge (amd64 et arm64 seulement)." ;;
	esac

	if [ "$(id -u)" -eq 0 ]; then
		sudo=""
	elif command -v sudo >/dev/null 2>&1; then
		sudo="sudo"
	else
		fail "lancez ce script en root."
	fi

	if command -v curl >/dev/null 2>&1; then
		get() { curl -fsSL --retry 3 -o "$2" "$1"; }
	elif command -v wget >/dev/null 2>&1; then
		get() { wget -q -O "$2" "$1"; }
	else
		fail "curl ou wget est nécessaire."
	fi

	if [ -n "${BSCREEN_VERSION:-}" ]; then
		base="https://github.com/$REPO/releases/download/$BSCREEN_VERSION"
	else
		base="https://github.com/$REPO/releases/latest/download"
	fi

	tmp=$(mktemp -d)
	trap 'rm -rf "$tmp"' EXIT INT TERM

	file="bscreen-linux-$arch"
	say "Téléchargement de bscreen ($arch)…"
	get "$base/$file" "$tmp/$file" || fail "téléchargement impossible depuis $base/$file"
	get "$base/SHA256SUMS" "$tmp/SHA256SUMS" || fail "liste des sommes de contrôle introuvable."

	say "Vérification du fichier…"
	(cd "$tmp" && grep "[ *]$file$" SHA256SUMS | sha256sum -c - >/dev/null 2>&1) \
		|| fail "le fichier téléchargé est corrompu (somme SHA-256 différente). Rien n'a été installé."

	chmod 755 "$tmp/$file"

	# Avec `curl | sh`, l'entrée du script est le tuyau : on rebranche le
	# clavier pour que l'installation puisse demander la confirmation du
	# pare-feu. Sans terminal (script, cloud-init…), on passe en --yes.
	if [ -r /dev/tty ] && (: </dev/tty) 2>/dev/null; then
		# shellcheck disable=SC2086 # $sudo est vide ou « sudo »
		$sudo "$tmp/$file" install "$@" </dev/tty
	else
		# shellcheck disable=SC2086
		$sudo "$tmp/$file" install --yes "$@"
	fi
}

main "$@"
