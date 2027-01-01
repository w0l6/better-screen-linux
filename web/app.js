"use strict";
// Interface web de bscreen : une seule page, sans framework.

// ---------- outils ----------

// el crée un élément. Le texte passe toujours par textContent : aucune donnée
// n'est interprétée comme du HTML.
function el(tag, attrs, ...children) {
  const n = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v === null || v === undefined || v === false) continue;
    if (k === "class") n.className = v;
    else if (k.startsWith("on")) n.addEventListener(k.slice(2), v);
    else if (k === "style") n.style.cssText = v;
    else if (v === true) n.setAttribute(k, "");
    else n.setAttribute(k, v);
  }
  for (const c of children.flat()) {
    if (c === null || c === undefined || c === false) continue;
    n.append(c instanceof Node ? c : document.createTextNode(String(c)));
  }
  return n;
}

const SVG_NS = "http://www.w3.org/2000/svg";
function icon(d, size = 18) {
  const s = document.createElementNS(SVG_NS, "svg");
  s.setAttribute("viewBox", "0 0 24 24");
  s.setAttribute("width", size);
  s.setAttribute("height", size);
  s.setAttribute("fill", "none");
  s.setAttribute("stroke", "currentColor");
  s.setAttribute("stroke-width", "2");
  s.setAttribute("stroke-linecap", "round");
  s.setAttribute("stroke-linejoin", "round");
  s.setAttribute("aria-hidden", "true");
  const p = document.createElementNS(SVG_NS, "path");
  p.setAttribute("d", d);
  s.append(p);
  return s;
}
const ICONS = {
  chev: "M9 6l6 6-6 6",
  back: "M15 6l-6 6 6 6",
  term: "M4 6l5 5-5 5M11 18h9",
  users: "M16 20v-2a4 4 0 0 0-4-4H6a4 4 0 0 0-4 4v2M9 10a4 4 0 1 0 0-8 4 4 0 0 0 0 8M22 20v-2a4 4 0 0 0-3-3.9M16 2.1a4 4 0 0 1 0 7.8",
  list: "M8 6h13M8 12h13M8 18h13M3 6h.01M3 12h.01M3 18h.01",
  person: "M20 21v-2a4 4 0 0 0-4-4H8a4 4 0 0 0-4 4v2M12 11a4 4 0 1 0 0-8 4 4 0 0 0 0 8",
  plus: "M12 5v14M5 12h14",
};

function chev() { const c = icon(ICONS.chev, 16); c.classList.add("chev"); return c; }

const $app = document.getElementById("app");
const $sheet = document.getElementById("sheet");

let toastTimer;
function toast(msg, bad = false) {
  const t = document.getElementById("toast");
  t.textContent = msg;
  t.className = "toast show" + (bad ? " bad" : "");
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => (t.className = "toast" + (bad ? " bad" : "")), 3500);
}

class ApiError extends Error {
  constructor(status, msg) { super(msg); this.status = status; }
}

async function api(method, path, body) {
  const opts = { method, credentials: "same-origin", headers: {} };
  if (body !== undefined) {
    opts.headers["Content-Type"] = "application/json";
    opts.body = JSON.stringify(body);
  }
  let res;
  try {
    res = await fetch(path, opts);
  } catch {
    throw new ApiError(0, "Le serveur bscreen ne répond pas.");
  }
  let data = null;
  try { data = await res.json(); } catch { /* corps vide */ }
  if (res.status === 401 && path !== "/api/auth/login") {
    state.me = null;
    location.hash = "#/login";
    throw new ApiError(401, (data && data.error) || "Connectez-vous pour continuer.");
  }
  if (!res.ok) throw new ApiError(res.status, (data && data.error) || `Erreur ${res.status}`);
  return data;
}

// Lance une action et affiche son erreur éventuelle.
async function attempt(fn, okMsg) {
  try {
    const r = await fn();
    if (okMsg) toast(okMsg);
    return r ?? true;
  } catch (e) {
    toast(e.message, true);
    return false;
  }
}

const dateFmt = new Intl.DateTimeFormat("fr-FR", { dateStyle: "short", timeStyle: "short" });
function fmtDate(iso) { return iso ? dateFmt.format(new Date(iso)) : "jamais"; }

function since(iso) {
  if (!iso) return "";
  let s = Math.max(0, Math.floor((Date.now() - new Date(iso)) / 1000));
  const d = Math.floor(s / 86400); s -= d * 86400;
  const h = Math.floor(s / 3600); s -= h * 3600;
  const m = Math.floor(s / 60);
  if (d) return `${d} j ${h} h`;
  if (h) return `${h} h ${String(m).padStart(2, "0")}`;
  if (m) return `${m} min`;
  return "quelques secondes";
}

function initials(name) { return (name || "?").slice(0, 1).toUpperCase(); }

// ---------- vocabulaire ----------

const LEVELS = ["Aucun", "Voir", "Lire", "Écrire", "Contrôler"];
const LEVEL_HELP = [
  "ne voit pas la session",
  "voit la session dans la liste",
  "lit le terminal en direct",
  "peut taper dans le terminal",
  "peut lancer, arrêter, modifier et supprimer",
];
const RESTART = { never: "Jamais", "on-failure": "Si elle plante", always: "Toujours" };

function stateLabel(x) {
  switch (x.state) {
    case "running": return "En marche";
    case "restarting": return "Relance prévue";
    case "crashloop": return "Plante en boucle";
    case "exited": return x.exit_code !== undefined && x.exit_code !== null ? `Terminée (code ${x.exit_code})` : "Terminée";
    default: return "Arrêtée";
  }
}

function statePill(x) {
  return el("span", { class: "pill " + x.state }, el("span", { class: "dot " + x.state, style: "width:7px;height:7px;box-shadow:none" }), stateLabel(x));
}

const AUDIT = {
  login: "s'est connecté",
  login_failed: "connexion refusée",
  password_changed: "a changé son mot de passe",
  password_reset: "nouveau mot de passe pour",
  admin_password_reset: "mot de passe admin réinitialisé",
  session_created: "a créé la session",
  session_updated: "a modifié la session",
  session_deleted: "a supprimé la session",
  session_start: "a lancé",
  session_started: "a lancé",
  session_stop: "a arrêté",
  session_restart: "a relancé",
  user_created: "a créé l'utilisateur",
  user_updated: "a modifié l'utilisateur",
  user_deleted: "a supprimé l'utilisateur",
  grant_changed: "a changé les accès de",
};
function auditLabel(a) {
  if (AUDIT[a]) return AUDIT[a];
  if (a.startsWith("session_signal_")) return "a envoyé " + a.slice(15) + " à";
  return a;
}

// ---------- état global et routeur ----------

const state = { me: null, hostname: "", version: "" };
let cleanup = null;

async function loadMe() {
  try {
    const r = await api("GET", "/api/me");
    state.me = r.user;
    state.hostname = r.hostname;
    state.version = r.version;
    return true;
  } catch {
    return false;
  }
}

function chrome(active) {
  const me = state.me;
  const show = !!me;
  document.getElementById("topbar").hidden = !show;
  document.getElementById("tabbar").hidden = !show;
  if (!show) return;
  document.getElementById("hostname").textContent = state.hostname;
  document.title = state.hostname ? `bscreen · ${state.hostname}` : "bscreen";

  const links = [["sessions", "#/", "Sessions", ICONS.term]];
  if (me.is_admin) {
    links.push(["users", "#/users", "Utilisateurs", ICONS.users]);
    links.push(["audit", "#/audit", "Journal", ICONS.list]);
  }
  const nav = document.getElementById("nav");
  nav.replaceChildren(...links.map(([k, href, label]) =>
    el("a", { href, "aria-current": k === active ? "page" : null }, label)));

  const tabs = [...links, ["account", "#/account", "Compte", ICONS.person]];
  document.getElementById("tabbar").replaceChildren(...tabs.map(([k, href, label, ic]) =>
    el("a", { href, "aria-current": k === active ? "page" : null }, icon(ic, 24), label)));

  document.getElementById("account-link").replaceChildren(
    el("span", {}, me.username), el("span", { class: "avatar" }, initials(me.username)));
}

const routes = [
  [/^#\/login$/, viewLogin, null],
  [/^#\/?$/, viewSessions, "sessions"],
  [/^#\/s\/(\d+)$/, viewTerminal, "sessions"],
  [/^#\/users$/, viewUsers, "users"],
  [/^#\/users\/(\d+)$/, viewUser, "users"],
  [/^#\/audit$/, viewAudit, "audit"],
  [/^#\/account$/, viewAccount, "account"],
];

async function route() {
  if (cleanup) { try { cleanup(); } catch { /* rien */ } cleanup = null; }
  if ($sheet.open) $sheet.close();
  const hash = location.hash || "#/";
  if (hash !== "#/login" && !state.me && !(await loadMe())) {
    location.hash = "#/login";
    return;
  }
  for (const [re, view, tab] of routes) {
    const m = hash.match(re);
    if (m) {
      chrome(tab);
      $app.replaceChildren();
      window.scrollTo(0, 0);
      await view(...m.slice(1));
      return;
    }
  }
  location.hash = "#/";
}

window.addEventListener("hashchange", route);

// poll relance fn toutes les ms millisecondes tant que la page est affichée.
function poll(fn, ms) {
  const t = setInterval(() => { if (!document.hidden) fn(); }, ms);
  return () => clearInterval(t);
}

// ---------- feuilles (dialogues) ----------

// openSheet ouvre un dialogue. onDone renvoie false pour le garder ouvert.
function openSheet({ title, body, done = "OK", onDone, cancel = "Annuler" }) {
  const doneBtn = el("button", { type: "submit", class: "done" }, done);
  const form = el("form", { method: "dialog" },
    el("div", { class: "sheet-head" },
      cancel ? el("button", { type: "button", onclick: () => $sheet.close() }, cancel) : el("span"),
      el("h2", {}, title),
      onDone ? doneBtn : el("span")),
    el("div", { class: "sheet-body" }, body));
  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    if (!onDone) { $sheet.close(); return; }
    doneBtn.disabled = true;
    try {
      if ((await onDone()) !== false) $sheet.close();
    } finally {
      doneBtn.disabled = false;
    }
  });
  $sheet.replaceChildren(form);
  $sheet.showModal();
  const first = form.querySelector(".sheet-body input:not([type=checkbox]):not([type=radio]), .sheet-body textarea");
  if (first) first.focus();
}

function showSecret(title, intro, secret) {
  const copy = el("button", { type: "button", class: "btn small", onclick: async () => {
    try { await navigator.clipboard.writeText(secret); toast("Mot de passe copié."); }
    catch { toast("Copie impossible : sélectionnez le texte.", true); }
  } }, "Copier");
  openSheet({
    title, done: "Terminé", cancel: null, onDone: () => true,
    body: el("div", { class: "secret" },
      el("p", {}, intro),
      el("code", {}, secret),
      copy,
      el("p", { style: "margin-top:12px" }, "Il ne sera plus affiché. Transmettez-le à la personne concernée.")),
  });
}

function confirmSheet(title, text, label, fn) {
  openSheet({
    title, done: label,
    body: el("p", { style: "margin:16px 0 0;color:var(--text2)" }, text),
    onDone: () => attempt(fn),
  });
}

// Petits composants de formulaire.
function field(label, input, stack = false) {
  const id = "f" + Math.random().toString(36).slice(2, 8);
  input.id = id;
  return el("div", { class: "field" + (stack ? " stack" : "") }, el("label", { for: id }, label), input);
}

function toggle(checked, onchange, disabled = false) {
  const input = el("input", { type: "checkbox", role: "switch", checked, disabled, onchange: onchange && ((e) => onchange(e.target.checked, e.target)) });
  return el("span", { class: "sw" }, input, el("span"));
}

function seg(name, options, value, onchange, label) {
  return el("div", { class: "seg", role: "radiogroup", "aria-label": label },
    options.map(([v, text]) => el("label", {},
      el("input", { type: "radio", name, value: v, checked: String(v) === String(value),
        onchange: onchange && ((e) => onchange(e.target.value, e.target)) }),
      el("span", {}, text))));
}

function segValue(root, name) {
  const r = root.querySelector(`input[name="${name}"]:checked`);
  return r ? r.value : null;
}

// ---------- connexion ----------

async function viewLogin() {
  if (state.me || (await loadMe())) { location.hash = "#/"; return; }
  chrome(null);
  const user = el("input", { name: "username", autocomplete: "username", autocapitalize: "none", spellcheck: "false", placeholder: "Utilisateur", required: true, "aria-label": "Utilisateur" });
  const pass = el("input", { name: "password", type: "password", autocomplete: "current-password", placeholder: "Mot de passe", required: true, "aria-label": "Mot de passe" });
  const err = el("p", { class: "error", role: "alert" });
  const btn = el("button", { type: "submit", class: "btn primary block" }, "Se connecter");
  const form = el("form", { onsubmit: async (e) => {
    e.preventDefault();
    err.textContent = "";
    btn.disabled = true;
    try {
      await api("POST", "/api/auth/login", { username: user.value, password: pass.value });
      await loadMe();
      location.hash = "#/";
    } catch (ex) {
      err.textContent = ex.message;
      pass.value = "";
      pass.focus();
    } finally {
      btn.disabled = false;
    }
  } },
    el("div", { class: "group" },
      el("div", { class: "field" }, user),
      el("div", { class: "field" }, pass)),
    err, btn);
  $app.replaceChildren(el("div", { class: "login" }, el("div", { class: "login-card" },
    el("span", { class: "logo", "aria-hidden": "true" }, icon(ICONS.term, 32)),
    el("h1", {}, "bscreen"),
    el("p", { class: "sub" }, "Connectez-vous pour gérer vos sessions."),
    form,
    el("p", { class: "foot" }, "Mot de passe admin perdu ? Sur la machine : sudo bscreen reset-admin"))));
  $app.querySelector(".logo svg").style.color = "var(--green)";
  user.focus();
}

// ---------- sessions ----------

function canLaunch() { return state.me.is_admin || state.me.can_launch; }

async function viewSessions() {
  const list = el("div", { class: "group" });
  const head = el("div", { class: "page-head" },
    el("div", {}, el("h1", {}, "Sessions"), el("p", { class: "sub", id: "counts" })),
    canLaunch() ? el("button", { class: "btn primary", onclick: () => sessionSheet() }, icon(ICONS.plus, 16), "Nouvelle session") : null);
  $app.replaceChildren(el("div", { class: "page" }, head, list));

  async function refresh() {
    let sessions;
    try { sessions = await api("GET", "/api/sessions"); } catch (e) { if (e.status !== 401) toast(e.message, true); return; }
    const running = sessions.filter((x) => x.state === "running").length;
    const counts = document.getElementById("counts");
    if (counts) counts.textContent = sessions.length
      ? `${running} en marche sur ${sessions.length}`
      : "";
    if (!sessions.length) {
      list.replaceChildren(el("div", { class: "empty" },
        el("strong", {}, "Aucune session pour l'instant"),
        canLaunch()
          ? "Créez une session pour lancer un programme qui tourne en permanence, par exemple node server.js."
          : "Un administrateur doit vous donner accès à une session."));
      return;
    }
    list.replaceChildren(...sessions.map((x) => {
      const bits = [x.command || "shell interactif", x.run_as];
      if (x.state === "running" && x.started_at) bits.push("depuis " + since(x.started_at));
      const clickable = x.level >= 2;
      return el(clickable ? "a" : "div", { class: "row", href: clickable ? `#/s/${x.id}` : null },
        el("span", { class: "dot " + x.state, title: stateLabel(x) }),
        el("div", { class: "grow" },
          el("div", { class: "title" }, x.name),
          el("div", { class: "meta mono" }, bits.join("  ·  "))),
        el("span", { class: "hide-phone" }, statePill(x)),
        x.level < 4 ? el("span", { class: "badge hide-phone" }, LEVELS[x.level]) : null,
        clickable ? chev() : null);
    }));
  }
  await refresh();
  cleanup = poll(refresh, 3000);
}

async function sessionSheet(existing) {
  let accounts = [];
  try { accounts = await api("GET", "/api/linux-users"); } catch (e) { toast(e.message, true); return; }
  if (existing && !accounts.includes(existing.run_as)) accounts = [existing.run_as, ...accounts];
  if (!accounts.length) { toast("Aucun compte Linux autorisé : demandez-en un à un administrateur.", true); return; }

  const x = existing || { name: "", command: "", cwd: "", run_as: accounts[0], env: [], restart: "on-failure", autostart: true, scrollback_mb: 5 };
  const name = el("input", { value: x.name, placeholder: "api", autocapitalize: "none", spellcheck: "false", required: true });
  const command = el("input", { value: x.command, placeholder: "node server.js (vide : shell)", class: "mono", spellcheck: "false", autocapitalize: "none" });
  const cwd = el("input", { value: x.cwd, placeholder: "dossier personnel", class: "mono", spellcheck: "false", autocapitalize: "none" });
  const runAs = el("select", {}, accounts.map((a) => el("option", { value: a, selected: a === x.run_as }, a)));
  const scroll = el("input", { type: "number", min: 1, max: 100, value: x.scrollback_mb, inputmode: "numeric", style: "max-width:80px" });
  const env = el("textarea", { placeholder: "NODE_ENV=production\nPORT=8080", spellcheck: "false" }, (x.env || []).join("\n"));
  const auto = toggle(x.autostart);
  const err = el("p", { class: "error", role: "alert" });
  const restartSeg = seg("restart", Object.entries(RESTART), x.restart, null, "Relancer");
  let startNow = null;

  const body = el("div", {},
    el("p", { class: "section-title" }, "Programme"),
    el("div", { class: "group" },
      field("Nom", name),
      field("Commande", command),
      field("Dossier", cwd),
      field("Utilisateur Linux", runAs)),
    el("p", { class: "section-title" }, "Si le programme s'arrête"),
    el("div", { class: "group" },
      el("div", { class: "row" }, el("span", { class: "grow" }, "Relancer"), restartSeg),
      el("div", { class: "row" }, el("label", { class: "grow" }, "Relancer au démarrage de la machine"), auto)),
    el("p", { class: "section-foot" }, "Les relances sont suspendues après 5 échecs en moins d'une minute."),
    el("p", { class: "section-title" }, "Avancé"),
    el("div", { class: "group" },
      field("Historique gardé (Mo)", scroll),
      field("Variables d'environnement", env, true)),
    existing ? null : el("div", { class: "group", style: "margin-top:20px" },
      el("div", { class: "row" }, el("label", { class: "grow" }, "Lancer tout de suite"), startNow = toggle(true))),
    err);

  openSheet({
    title: existing ? "Modifier la session" : "Nouvelle session",
    done: existing ? "Enregistrer" : "Créer",
    body,
    onDone: async () => {
      err.textContent = "";
      const payload = {
        name: name.value, command: command.value, cwd: cwd.value, run_as: runAs.value,
        env: env.value.split("\n"), restart: segValue(body, "restart"),
        autostart: auto.querySelector("input").checked, scrollback_mb: parseInt(scroll.value, 10) || 0,
      };
      if (existing) {
        // N'envoie que ce qui change : modifier la commande demande plus de droits.
        for (const k of ["command", "cwd", "run_as"]) if (payload[k] === (existing[k] || "")) delete payload[k];
        if (payload.env.map((s) => s.trim()).filter(Boolean).join("\n") === (existing.env || []).join("\n")) delete payload.env;
      } else {
        payload.start = startNow.querySelector("input").checked;
      }
      try {
        const r = existing
          ? await api("PATCH", `/api/sessions/${existing.id}`, payload)
          : await api("POST", "/api/sessions", payload);
        toast(existing ? "Session enregistrée." : `Session ${r.name} créée.`);
        if (existing) { route(); } else { location.hash = `#/s/${r.id}`; }
        return true;
      } catch (e) {
        err.textContent = e.message;
        return false;
      }
    },
  });
}

// ---------- terminal ----------

async function viewTerminal(idStr) {
  const id = parseInt(idStr, 10);
  let x;
  try { x = await api("GET", `/api/sessions/${id}`); } catch (e) { toast(e.message, true); location.hash = "#/"; return; }

  const title = el("h1", {}, x.name);
  const meta = el("div", { class: "meta" });
  const pillSlot = el("span");
  const actions = el("div", { class: "actions" });
  const notice = el("p", { class: "notice" });
  const termEl = el("div", { class: "term" });
  const winTitle = el("span", { class: "title" });
  const keybar = el("div", { class: "keybar", role: "toolbar", "aria-label": "Touches spéciales" });

  $app.replaceChildren(el("div", { class: "term-page" },
    el("div", { class: "term-head" },
      el("a", { href: "#/", class: "back", "aria-label": "Retour aux sessions", style: "margin:0" }, icon(ICONS.back, 22)),
      el("div", { class: "grow" }, el("div", { style: "display:flex;align-items:center;gap:10px" }, title, pillSlot), meta),
      actions),
    el("div", { class: "window" },
      el("div", { class: "window-bar" }, el("span", { class: "lights", "aria-hidden": "true" }, el("i"), el("i"), el("i")), winTitle),
      termEl),
    keybar, notice));

  const term = new Terminal({
    cursorBlink: true,
    fontFamily: '"SF Mono", ui-monospace, Menlo, "Cascadia Mono", "DejaVu Sans Mono", monospace',
    fontSize: window.innerWidth < 720 ? 12 : 13,
    lineHeight: 1.15,
    scrollback: 5000,
    allowProposedApi: false,
    theme: {
      background: "#1E1E1E", foreground: "#E5E5EA", cursor: "#F5F5F7", selectionBackground: "rgba(10,132,255,.35)",
      black: "#1E1E1E", red: "#FF453A", green: "#30D158", yellow: "#FFD60A", blue: "#0A84FF", magenta: "#BF5AF2", cyan: "#64D2FF", white: "#E5E5EA",
      brightBlack: "#636366", brightRed: "#FF6961", brightGreen: "#4CD964", brightYellow: "#FFE066", brightBlue: "#409CFF", brightMagenta: "#DA8FFF", brightCyan: "#70D7FF", brightWhite: "#FFFFFF",
    },
  });
  const fit = new FitAddon.FitAddon();
  term.loadAddon(fit);
  term.open(termEl);

  let level = x.level;
  let ws = null;
  let closed = false;
  let pendingReset = true;
  let retry = null;
  let ctrlArmed = false;
  const enc = new TextEncoder();

  function canWrite() { return level >= 3; }

  function send(data) {
    if (!canWrite() || !ws || ws.readyState !== WebSocket.OPEN) return;
    if (ctrlArmed && data.length === 1) {
      const c = data.toUpperCase().charCodeAt(0);
      if (c >= 64 && c <= 95) data = String.fromCharCode(c - 64);
      setCtrl(false);
    }
    ws.send(enc.encode(data));
  }
  term.onData(send);

  function sendSize() {
    if (canWrite() && ws && ws.readyState === WebSocket.OPEN) {
      ws.send(JSON.stringify({ type: "resize", cols: term.cols, rows: term.rows }));
    }
  }
  let fitTimer;
  function refit() {
    clearTimeout(fitTimer);
    fitTimer = setTimeout(() => { try { fit.fit(); } catch { /* caché */ } sendSize(); }, 60);
  }
  const ro = new ResizeObserver(refit);
  ro.observe(termEl);

  function render() {
    title.textContent = x.name;
    pillSlot.replaceChildren(statePill(x));
    winTitle.textContent = `${x.run_as} — ${x.command || "shell"}`;
    const bits = [x.command || "shell interactif", "en tant que " + x.run_as];
    if (x.state === "running" && x.started_at) bits.push("depuis " + since(x.started_at));
    if (x.state === "running" && x.pid) bits.push("PID " + x.pid);
    meta.textContent = bits.join("  ·  ");
    meta.classList.add("mono");

    const running = x.state === "running";
    const btns = [];
    if (level >= 3) btns.push(el("button", { class: "btn small", title: "Vide la console pour tout le monde. L'historique téléchargeable est gardé.", onclick: clearConsole }, "Effacer"));
    if (level >= 4) {
      if (running) {
        btns.push(el("button", { class: "btn small", onclick: () => attempt(() => api("POST", `/api/sessions/${id}/restart`), "Relance demandée.") }, "Relancer"));
        btns.push(el("button", { class: "btn small danger", onclick: () => attempt(() => api("POST", `/api/sessions/${id}/stop`), "Arrêt demandé : le programme a 10 s pour se terminer.") }, "Arrêter"));
      } else {
        btns.push(el("button", { class: "btn small primary", onclick: () => attempt(() => api("POST", `/api/sessions/${id}/start`), "Session lancée.") }, "Lancer"));
      }
      btns.push(el("button", { class: "btn small", onclick: () => moreSheet() }, "Plus"));
    } else if (level >= 2) {
      btns.push(el("a", { class: "btn small", href: `/api/sessions/${id}/scrollback`, download: "" }, "Télécharger l'historique"));
    }
    actions.replaceChildren(...btns);

    notice.className = "notice";
    if (level < 3) notice.textContent = "Lecture seule : vous ne pouvez pas taper dans ce terminal.";
    else if (x.state === "crashloop") { notice.className = "notice warn"; notice.textContent = "Le programme a planté 5 fois en moins d'une minute : les relances sont suspendues. Corrigez le problème puis lancez la session."; }
    else if (x.state === "restarting") { notice.className = "notice warn"; notice.textContent = "Le programme s'est arrêté. Relance automatique en cours…"; }
    else if (!running) notice.textContent = "Le programme ne tourne pas. Ce qui s'affiche est son dernier historique.";
    else if (x.run_as === "root") { notice.className = "notice warn"; notice.textContent = "Cette session tourne en root : ce que vous tapez s'exécute avec tous les droits sur la machine."; }
    else notice.textContent = "";
    term.options.disableStdin = !canWrite();
    keybar.hidden = !canWrite() || !running;
  }

  function clearConsole() {
    term.write("\x1b[H\x1b[2J\x1b[3J"); // tout de suite ici ; le serveur s'occupe des autres
    attempt(() => api("POST", `/api/sessions/${id}/clear`), "Console effacée.");
    if (canWrite()) term.focus();
  }

  function moreSheet() {
    const sig = (s, label) => el("button", { type: "button", class: "row", onclick: async () => {
      $sheet.close();
      await attempt(() => api("POST", `/api/sessions/${id}/signal`, { signal: s }), `${label} envoyé.`);
    }, disabled: x.state !== "running" }, el("span", { class: "grow" }, label), el("span", { class: "meta" }, "SIG" + s));
    openSheet({
      title: x.name, done: "Fermer", cancel: null, onDone: () => true,
      body: el("div", {},
        el("div", { class: "group", style: "margin-top:16px" },
          el("button", { type: "button", class: "row", onclick: () => { $sheet.close(); setTimeout(() => sessionSheet(x), 0); } }, el("span", { class: "grow" }, "Modifier la session"), chev()),
          el("a", { class: "row", href: `/api/sessions/${id}/scrollback`, download: "" }, el("span", { class: "grow" }, "Télécharger l'historique"), chev())),
        el("p", { class: "section-title" }, "Envoyer un signal au programme"),
        el("div", { class: "group" }, sig("INT", "Interrompre (Ctrl+C)"), sig("TERM", "Demander l'arrêt"), sig("HUP", "Recharger"), sig("KILL", "Tuer immédiatement")),
        el("div", { class: "group", style: "margin-top:24px" },
          el("button", { type: "button", class: "row danger", onclick: () => {
            if (x.state === "running") { toast("Arrêtez la session avant de la supprimer.", true); return; }
            $sheet.close();
            setTimeout(() => confirmSheet("Supprimer la session", `La session ${x.name} et tout son historique seront effacés.`, "Supprimer", async () => {
              await api("DELETE", `/api/sessions/${id}`);
              toast("Session supprimée.");
              location.hash = "#/";
            }), 0);
          } }, "Supprimer la session"))),
    });
  }

  // Barre de touches pour téléphone.
  const ctrlBtn = el("button", { type: "button", "aria-pressed": "false", onclick: () => setCtrl(!ctrlArmed) }, "Ctrl");
  function setCtrl(on) { ctrlArmed = on; ctrlBtn.setAttribute("aria-pressed", String(on)); }
  const keys = [["Esc", "\x1b"], ["Tab", "\t"], null, ["↑", "\x1b[A"], ["↓", "\x1b[B"], ["←", "\x1b[D"], ["→", "\x1b[C"], ["Ctrl+C", "\x03"], ["Ctrl+D", "\x04"], ["|", "|"], ["~", "~"], ["/", "/"], ["-", "-"]];
  keybar.replaceChildren(...keys.map((k) => k === null ? ctrlBtn : el("button", { type: "button", onmousedown: (e) => e.preventDefault(), onclick: () => { send(k[1]); term.focus(); } }, k[0])));

  function connect() {
    if (closed) return;
    const proto = location.protocol === "https:" ? "wss" : "ws";
    ws = new WebSocket(`${proto}://${location.host}/ws/sessions/${id}`);
    ws.binaryType = "arraybuffer";
    pendingReset = true;
    ws.onopen = () => refit();
    ws.onmessage = (ev) => {
      if (typeof ev.data === "string") {
        let m;
        try { m = JSON.parse(ev.data); } catch { return; }
        if (m.type === "reset") pendingReset = true;
        else if (m.type === "status") {
          const wasRunning = x.state === "running";
          Object.assign(x, { state: m.state, pid: m.pid, started_at: m.started_at, exit_code: m.exit_code });
          const grew = m.level >= 3 && level < 3;
          level = m.level;
          render();
          if (grew || (!wasRunning && x.state === "running")) refit();
        }
        return;
      }
      const data = new Uint8Array(ev.data);
      if (pendingReset) { term.reset(); pendingReset = false; }
      term.write(data);
    };
    ws.onclose = (ev) => {
      if (closed) return;
      if (ev.code === 1008) {
        notice.className = "notice warn";
        notice.textContent = "Votre accès à cette session a été retiré.";
        return;
      }
      notice.className = "notice warn";
      notice.textContent = "Connexion perdue. Reconnexion…";
      retry = setTimeout(async () => {
        if (!(await loadMe())) { location.hash = "#/login"; return; }
        connect();
      }, 1500);
    };
  }

  render();
  connect();
  term.focus();
  const tick = poll(() => render(), 30000);

  cleanup = () => {
    closed = true;
    clearTimeout(retry);
    tick();
    ro.disconnect();
    if (ws) ws.close();
    term.dispose();
  };
}

// ---------- utilisateurs ----------

async function viewUsers() {
  const list = el("div", { class: "group" });
  $app.replaceChildren(el("div", { class: "page narrow" },
    el("div", { class: "page-head" },
      el("div", {}, el("h1", {}, "Utilisateurs"), el("p", { class: "sub" }, "Qui peut se connecter, et ce que chacun peut faire.")),
      el("button", { class: "btn primary", onclick: newUserSheet }, icon(ICONS.plus, 16), "Nouvel utilisateur")),
    list));
  let users;
  try { users = await api("GET", "/api/users"); } catch (e) { toast(e.message, true); return; }
  list.replaceChildren(...users.map((u) => {
    const role = u.is_admin ? "Administrateur" : u.can_launch ? "Peut lancer des sessions" : "Utilisateur";
    return el("a", { class: "row", href: `#/users/${u.id}` },
      el("span", { class: "avatar small", style: u.disabled ? "opacity:.4" : null }, initials(u.username)),
      el("div", { class: "grow" },
        el("div", { class: "title" }, u.username),
        el("div", { class: "meta" }, u.disabled ? "Désactivé" : `${role}  ·  dernière connexion : ${fmtDate(u.last_login)}`)),
      chev());
  }));
}

function newUserSheet() {
  const name = el("input", { placeholder: "mathieu", autocapitalize: "none", spellcheck: "false", required: true });
  const pass = el("input", { type: "password", placeholder: "généré si vide", autocomplete: "new-password" });
  const admin = toggle(false);
  const err = el("p", { class: "error", role: "alert" });
  openSheet({
    title: "Nouvel utilisateur", done: "Créer",
    body: el("div", {},
      el("div", { class: "group", style: "margin-top:16px" }, field("Nom", name), field("Mot de passe", pass)),
      el("p", { class: "section-foot" }, "12 caractères au moins. Laissez vide pour générer un mot de passe solide."),
      el("div", { class: "group", style: "margin-top:20px" },
        el("div", { class: "row" }, el("label", { class: "grow" }, "Administrateur"), admin)),
      el("p", { class: "section-foot" }, "Vous réglerez ensuite ses accès aux sessions."),
      err),
    onDone: async () => {
      err.textContent = "";
      try {
        const r = await api("POST", "/api/users", { username: name.value, password: pass.value, is_admin: admin.querySelector("input").checked });
        if (r.password) {
          setTimeout(() => showSecret(`${r.user.username} est créé`, "Son mot de passe :", r.password), 0);
        } else {
          toast(`${r.user.username} est créé.`);
        }
        location.hash = `#/users/${r.user.id}`;
        return true;
      } catch (e) {
        err.textContent = e.message;
        return false;
      }
    },
  });
}

async function viewUser(idStr) {
  const id = parseInt(idStr, 10);
  let u, grants, sessions, accounts;
  try {
    [u, grants, sessions, accounts] = await Promise.all([
      api("GET", `/api/users/${id}`), api("GET", `/api/users/${id}/grants`),
      api("GET", "/api/sessions"), api("GET", "/api/linux-users")]);
  } catch (e) { toast(e.message, true); location.hash = "#/users"; return; }
  const self = u.id === state.me.id;
  const grantOf = (sid) => (grants.find((g) => g.session_id === sid) || { level: 0 }).level;

  async function patch(body, okMsg) {
    try {
      u = await api("PATCH", `/api/users/${id}`, body);
      toast(okMsg);
      return true;
    } catch (e) {
      toast(e.message, true);
      return false;
    }
  }

  const page = el("div", { class: "page narrow" });
  $app.replaceChildren(page);

  function render() {
    const launchAs = new Set(u.launch_as || []);
    const chips = el("div", { class: "chips" }, accounts.filter((a) => a !== "root").map((a) =>
      el("button", { type: "button", class: "chip", "aria-pressed": String(launchAs.has(a)), onclick: async () => {
        const next = new Set(launchAs);
        if (next.has(a)) next.delete(a); else next.add(a);
        if (await patch({ launch_as: [...next] }, "Comptes Linux enregistrés.")) render();
      } }, a)));

    const allLevel = grantOf(0);
    const levelOpts = LEVELS.map((l, i) => [i, l]);
    const setGrant = async (sid, level, input) => {
      const ok = await attempt(() => api("PUT", `/api/users/${id}/grants`, { session_id: sid, level: parseInt(level, 10) }), "Accès enregistré.");
      if (ok) {
        grants = grants.filter((g) => g.session_id !== sid);
        if (level > 0) grants.push({ session_id: sid, level: parseInt(level, 10) });
        render();
      } else if (input) {
        render();
      }
    };

    const sessionRows = sessions.map((x) => {
      const own = grantOf(x.id);
      const eff = Math.max(own, allLevel);
      return el("div", { class: "row", style: "flex-wrap:wrap" },
        el("div", { class: "grow", style: "min-width:140px" },
          el("div", { class: "title" }, x.name),
          el("div", { class: "meta" }, u.is_admin ? "Administrateur : contrôle total" : allLevel > own ? `Hérite de « toutes les sessions » : ${LEVELS[allLevel]}` : LEVEL_HELP[eff], x.run_as === "root" ? el("span", { style: "color:var(--orange)" }, "  ·  tourne en root : Écrire donne un accès root") : null)),
        u.is_admin ? null : seg(`g${x.id}`, levelOpts, own, (v, inp) => setGrant(x.id, parseInt(v, 10), inp), `Accès à ${x.name}`));
    });

    page.replaceChildren(...[
      el("a", { href: "#/users", class: "back" }, icon(ICONS.back, 18), "Utilisateurs"),
      el("div", { class: "page-head" },
        el("div", { style: "display:flex;align-items:center;gap:14px" },
          el("span", { class: "avatar", style: "width:56px;height:56px;font-size:22px" }, initials(u.username)),
          el("div", {}, el("h1", {}, u.username),
            el("p", { class: "sub" }, u.disabled ? "Compte désactivé" : `Dernière connexion : ${fmtDate(u.last_login)}`)))),

      el("div", { class: "group" },
        el("div", { class: "row" }, el("label", { class: "grow" }, "Administrateur", el("div", { class: "meta" }, "Tous les droits, y compris gérer les utilisateurs")),
          toggle(u.is_admin, async (v, inp) => { if (!(await patch({ is_admin: v }, v ? "Administrateur." : "N'est plus administrateur."))) inp.checked = !v; else render(); }, self)),
        u.is_admin ? null : el("div", { class: "row" }, el("label", { class: "grow" }, "Peut créer des sessions"),
          toggle(u.can_launch, async (v, inp) => { if (!(await patch({ can_launch: v }, "Enregistré."))) inp.checked = !v; else render(); }))),

      !u.is_admin && u.can_launch ? [
        el("p", { class: "section-title" }, "Comptes Linux qu'il peut utiliser"),
        el("div", { class: "group" }, accounts.length > 1 ? chips : el("div", { class: "row meta" }, "Aucun compte Linux disponible.")),
        el("p", { class: "section-foot" }, "Ses sessions tourneront sous l'un de ces comptes. root est réservé aux administrateurs."),
      ] : null,

      u.is_admin ? null : [
        el("p", { class: "section-title" }, "Accès aux sessions"),
        el("div", { class: "group" },
          el("div", { class: "row", style: "flex-wrap:wrap" },
            el("div", { class: "grow", style: "min-width:140px" }, el("div", { class: "title" }, "Toutes les sessions"), el("div", { class: "meta" }, "Y compris celles créées plus tard")),
            seg("g0", levelOpts, allLevel, (v, inp) => setGrant(0, parseInt(v, 10), inp), "Accès à toutes les sessions")),
          sessionRows),
        el("p", { class: "section-foot" }, "Voir : la session apparaît dans sa liste. Lire : il suit le terminal en direct. Écrire : il peut taper. Contrôler : il peut lancer, arrêter, modifier et supprimer."),
      ],

      el("div", { class: "group", style: "margin-top:32px" },
        el("button", { type: "button", class: "row action", onclick: () => confirmSheet("Nouveau mot de passe", `Un nouveau mot de passe sera généré pour ${u.username}. Ses connexions en cours seront fermées.`, "Générer", async () => {
          const r = await api("POST", `/api/users/${id}/password`);
          setTimeout(() => showSecret("Nouveau mot de passe", `Mot de passe de ${u.username} :`, r.password), 0);
        }) }, "Générer un nouveau mot de passe"),
        self ? null : el("button", { type: "button", class: "row action", onclick: async () => {
          if (await patch({ disabled: !u.disabled }, u.disabled ? "Compte réactivé." : "Compte désactivé : ses connexions sont fermées.")) render();
        } }, u.disabled ? "Réactiver le compte" : "Désactiver le compte")),
      self ? null : el("div", { class: "group", style: "margin-top:20px" },
        el("button", { type: "button", class: "row danger", onclick: () => confirmSheet("Supprimer l'utilisateur", `${u.username} ne pourra plus se connecter. Ses sessions continuent de tourner.`, "Supprimer", async () => {
          await api("DELETE", `/api/users/${id}`);
          toast("Utilisateur supprimé.");
          location.hash = "#/users";
        }) }, "Supprimer l'utilisateur")),
    ].flat().filter(Boolean));
  }
  render();
}

// ---------- journal ----------

async function viewAudit() {
  const list = el("div", { class: "group audit" });
  $app.replaceChildren(el("div", { class: "page narrow" },
    el("div", { class: "page-head" }, el("div", {}, el("h1", {}, "Journal"), el("p", { class: "sub" }, "Les 200 dernières actions."))),
    list));
  let entries;
  try { entries = await api("GET", "/api/audit?limit=200"); } catch (e) { toast(e.message, true); return; }
  if (!entries.length) { list.replaceChildren(el("div", { class: "empty" }, "Rien pour l'instant.")); return; }
  list.replaceChildren(...entries.map((a) => el("div", { class: "row" },
    el("time", { datetime: a.time }, fmtDate(a.time)),
    el("div", { class: "grow", style: "white-space:normal" },
      el("span", { style: a.action === "login_failed" ? "color:var(--red)" : null },
        el("strong", { style: "font-weight:600" }, a.user || "?"), " ", auditLabel(a.action), a.target ? " " : "", a.target ? el("strong", { style: "font-weight:600" }, a.target) : null),
      a.detail ? el("div", { class: "meta mono", style: "white-space:normal" }, a.detail) : null,
      a.ip ? el("div", { class: "meta" }, a.ip) : null))));
}

// ---------- compte ----------

async function viewAccount() {
  const me = state.me;
  let sys = null;
  try { sys = await api("GET", "/api/system"); } catch { /* facultatif */ }
  const current = el("input", { type: "password", autocomplete: "current-password", required: true });
  const next = el("input", { type: "password", autocomplete: "new-password", required: true, minlength: 12 });
  const again = el("input", { type: "password", autocomplete: "new-password", required: true });
  const err = el("p", { class: "error", role: "alert" });
  const btn = el("button", { type: "submit", class: "btn primary", style: "margin:14px 16px 0" }, "Changer le mot de passe");
  const form = el("form", { onsubmit: async (e) => {
    e.preventDefault();
    err.textContent = "";
    if (next.value !== again.value) { err.textContent = "Les deux nouveaux mots de passe ne correspondent pas."; return; }
    btn.disabled = true;
    try {
      await api("POST", "/api/me/password", { current: current.value, new: next.value });
      form.reset();
      toast("Mot de passe changé. Vos autres connexions sont fermées.");
    } catch (ex) { err.textContent = ex.message; }
    finally { btn.disabled = false; }
  } },
    el("p", { class: "section-title" }, "Mot de passe"),
    el("div", { class: "group" }, field("Actuel", current), field("Nouveau", next), field("Confirmer", again)),
    el("p", { class: "section-foot" }, "12 caractères au moins."),
    err, btn);

  const info = (k, v) => el("div", { class: "row" }, el("span", { class: "grow" }, k), el("span", { class: "value" }, v));
  $app.replaceChildren(el("div", { class: "page narrow" },
    el("div", { class: "page-head" },
      el("div", { style: "display:flex;align-items:center;gap:14px" },
        el("span", { class: "avatar", style: "width:56px;height:56px;font-size:22px" }, initials(me.username)),
        el("div", {}, el("h1", {}, me.username), el("p", { class: "sub" }, me.is_admin ? "Administrateur" : "Utilisateur")))),
    form,
    sys ? [
      el("p", { class: "section-title" }, "Machine"),
      el("div", { class: "group" },
        info("Nom", sys.hostname),
        info("Version de bscreen", sys.version),
        sys.machine_booted ? info("Allumée depuis", since(sys.machine_booted)) : null,
        info("Service démarré il y a", since(sys.daemon_started)),
        info("Réseaux autorisés", (sys.allowed_subnets || []).join(", ") || "réseaux privés")),
    ] : null,
    el("div", { class: "group", style: "margin-top:32px" },
      el("button", { type: "button", class: "row danger", onclick: async () => {
        await attempt(() => api("POST", "/api/auth/logout"));
        state.me = null;
        location.hash = "#/login";
      } }, "Se déconnecter"))));
}

route();
