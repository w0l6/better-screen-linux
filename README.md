# bscreen

Un remplaçant de GNU `screen` pour Linux : un service qui garde vos programmes en vie dans des terminaux détachés, les affiche dans une interface web sur votre réseau local, et les relance tout seul après un redémarrage de la machine.

> **Statut : v1 écrite, pas encore testée sur une vraie machine Linux.** Le code compile pour Linux amd64 et arm64 et les tests unitaires passent, mais l'installation, les PTY et la relance au démarrage n'ont pas encore tourné sur un serveur. Les captures ci-dessous viennent de la maquette.

![Liste des sessions](docs/screenshots/sessions.png)

## Pourquoi

`screen` et `tmux` sont parfaits pour un terminal SSH, mais pas pour faire tourner `node server.js`, un serveur Minecraft ou un bot sur une machine qu'on partage :

- personne ne voit ce qui tourne sans se connecter en SSH ;
- tout le monde a les mêmes droits ;
- après un reboot, il faut tout relancer à la main.

bscreen règle ces trois problèmes, sans utiliser `screen` ni `tmux` : il ouvre lui-même ses pseudo-terminaux (PTY).

## Ce que fait bscreen

- **Sessions détachées** : chaque programme tourne dans son propre terminal, avec son historique d'affichage. Plusieurs personnes peuvent le regarder en même temps.
- **Interface web sur le port 3080**, accessible uniquement depuis le réseau local, sur ordinateur comme sur téléphone.
- **Utilisateurs et droits par session** : voir, lire, écrire, contrôler (démarrer, arrêter), et créer de nouvelles sessions.
- **Reprise après un crash** : si le service bscreen plante, les programmes continuent de tourner. Si la machine redémarre, les sessions marquées « au démarrage » sont relancées avec la même commande, le même dossier et leur historique.
- **Installation en une commande** : un compte admin avec un mot de passe fort affiché dans le terminal, le pare-feu ufw configuré sans risquer de couper SSH, et un service systemd activé.

## Captures de la maquette

### Sur ordinateur

| Connexion | Terminal d'une session |
| --- | --- |
| ![Connexion](docs/screenshots/connexion.png) | ![Terminal](docs/screenshots/terminal.png) |

![Utilisateurs et droits](docs/screenshots/utilisateurs.png)

### Sur téléphone

<p>
  <img src="docs/screenshots/mobile-connexion.png" width="200" alt="Connexion sur téléphone">
  <img src="docs/screenshots/mobile-sessions.png" width="200" alt="Sessions sur téléphone">
  <img src="docs/screenshots/mobile-terminal.png" width="200" alt="Terminal sur téléphone, avec la barre Esc, Tab, Ctrl et flèches">
  <img src="docs/screenshots/mobile-droits.png" width="200" alt="Droits d'un utilisateur sur téléphone">
</p>

## Installation

Sur la machine Linux (Debian, Ubuntu, Raspberry Pi OS…), une seule commande :

```console
$ curl -fsSL https://raw.githubusercontent.com/w0l6/better-screen-linux/main/install.sh | sudo sh

  bscreen est installé et démarré.

  Interface web : http://192.168.1.42:3080
  Utilisateur   : admin
  Mot de passe  : 7fQk2vL9xR4mWp8ZbN3cTj6H

  Ce mot de passe ne sera plus jamais affiché.
  Perdu ? sudo bscreen reset-admin
```

Ouvrez ensuite l'adresse affichée depuis un ordinateur ou un téléphone du même réseau.

Le script télécharge le binaire adapté au processeur (amd64 ou arm64), vérifie sa somme SHA-256, puis lance `bscreen install`, qui :

1. crée l'utilisateur `admin` avec un mot de passe aléatoire de 24 caractères (seul son hash Argon2id est gardé) ;
2. ouvre le port 3080 dans ufw pour le sous-réseau local seulement ;
3. si ufw était inactif, l'active en autorisant d'abord SSH. Un minuteur de secours remet tout comme avant si vous ne confirmez pas dans les 2 minutes ;
4. installe et démarre le service systemd `bscreen`.

**Mettre à jour :** relancez la même commande. Les comptes sont gardés et les sessions continuent de tourner.

**Options :** ajoutez-les après `sh -s --`.

```console
$ curl -fsSL https://raw.githubusercontent.com/w0l6/better-screen-linux/main/install.sh | sudo sh -s -- --port 8080 --yes
```

`--port` change le port de l'interface, `--yes` ne pose aucune question (utile dans un script). Pour une version précise : `BSCREEN_VERSION=v1.0.0`, à placer après `sudo`.

### Depuis les sources

Il faut Go 1.26 ou plus récent ; le binaire n'a besoin d'aucune bibliothèque C.

```console
$ CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o bscreen ./cmd/bscreen
$ sudo ./bscreen install
```

Remplacez `amd64` par `arm64` pour un Raspberry Pi 4 ou 5.

### Publier une version

Poussez une étiquette : GitHub Actions lance les tests, compile pour amd64 et arm64 et publie les binaires avec leurs sommes SHA-256.

```console
$ git tag v1.0.0 && git push origin v1.0.0
```

## En ligne de commande

| Commande | Effet |
| --- | --- |
| `sudo bscreen ls` | liste les sessions et leur état |
| `sudo bscreen attach api` | ouvre la session `api` dans le terminal, comme `screen -r`. `Ctrl+]` détache sans l'arrêter |
| `sudo bscreen reset-admin` | donne un nouveau mot de passe au compte `admin` |
| `sudo bscreen uninstall` | retire le service et la règle ufw ; `--purge` efface aussi les données |

## Droits

Chaque niveau inclut les précédents.

| Droit | Permet de |
| --- | --- |
| Voir | voir la session dans la liste |
| Lire | regarder le terminal en direct |
| Écrire | taper dans le terminal |
| Contrôler | démarrer, arrêter, redémarrer, modifier les réglages |
| Créer des sessions | lancer de nouvelles sessions, avec les utilisateurs Linux autorisés |
| Administrateur | gérer les comptes et tous les droits |

Écrire dans une session qui tourne en `root` revient à donner un accès root à la machine : l'interface le signale.

## Comment c'est construit

- Un seul binaire Go, `bscreen`, sans dépendance à installer sur le serveur.
- Le **service** (HTTP + WebSocket, comptes, droits, supervision) tourne sous systemd.
- Chaque session est tenue par un petit processus séparé, le **shim**, qui garde le PTY et le programme. Le service lui parle par un socket Unix. C'est ce qui permet de redémarrer le service sans couper les programmes.
- Les données vivent dans `/var/lib/bscreen` : une base SQLite (comptes, droits, sessions) et l'historique de chaque terminal.
- L'interface web utilise xterm.js et elle est intégrée au binaire.

## Feuille de route

- [x] PTY et shim
- [x] Service, base de données, relance des sessions
- [x] `bscreen install`, systemd, ufw
- [x] Connexion, droits, API REST
- [x] WebSocket et interface web
- [x] `bscreen attach` en ligne de commande
- [ ] Essais sur Debian, Ubuntu et Raspberry Pi OS
- [x] Installation en une commande, binaires publiés automatiquement
- [ ] Première version publiée (v1.0.0)
