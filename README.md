# bscreen

Un remplaçant de GNU `screen` pour Linux : un service qui garde vos programmes en vie dans des terminaux détachés, les affiche dans une interface web sur votre réseau local, et les relance tout seul après un redémarrage de la machine.

> **Statut : en conception.** Le design et la maquette sont prêts, le code n'est pas encore écrit. Les captures ci-dessous viennent de la maquette.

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

## Installation (prévue)

```console
$ sudo bscreen install

  bscreen est installé et démarré.

  Interface web : http://192.168.1.42:3080
  Utilisateur   : admin
  Mot de passe  : 7fQk2vL9xR4mWp8ZbN3cTj6H

  Ce mot de passe ne sera plus jamais affiché.
  Perdu ? sudo bscreen reset-admin
```

L'installation :

1. crée l'utilisateur `admin` avec un mot de passe aléatoire de 24 caractères (seul son hash Argon2id est gardé) ;
2. ouvre le port 3080 dans ufw pour le sous-réseau local seulement ;
3. si ufw était inactif, l'active en autorisant d'abord SSH. Un minuteur de secours remet tout comme avant si vous ne confirmez pas dans les 2 minutes ;
4. installe et démarre le service systemd `bscreen`.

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

- [ ] Phase 1 : PTY et shim
- [ ] Phase 2 : service, base de données, relance des sessions
- [ ] Phase 3 : `bscreen install`, systemd, ufw
- [ ] Phase 4 : connexion, droits, API REST
- [ ] Phase 5 : WebSocket et interface web
- [ ] Phase 6 : `bscreen attach` en ligne de commande, paquets amd64 et arm64
