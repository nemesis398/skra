// SPDX-License-Identifier: AGPL-3.0-or-later
"use strict";

// The server puts its token into the page; every POST sends it back. The
// token is kept in the state directory, so it outlives an idle exit.
const token = document.querySelector('meta[name="skra-token"]').content;

const $ = (id) => document.getElementById(id);

// post sends body as JSON, or as it is when it is a FormData or a
// URLSearchParams, with the token.
async function post(url, body) {
  const headers = { "X-Skra-Token": token };
  let payload = body;
  if (!(body instanceof FormData) && !(body instanceof URLSearchParams)) {
    headers["Content-Type"] = "application/json";
    payload = JSON.stringify(body ?? {});
  }
  return fetch(url, { method: "POST", headers, body: payload });
}

// --- the footer message ---
// The footer shows what the server says about CUPS. An action's answer is shown
// over it for a few seconds; the footer is swapped on every poll, so the answer
// is put back after each swap until it expires.
let server = { text: "", bad: false };
let note = null;
let noteTimer = null;

function readServerMsg() {
  const el = $("msg");
  if (el) server = { text: el.textContent, bad: el.classList.contains("bad") };
  showMsg();
}

function showMsg() {
  const el = $("msg");
  if (!el) return;
  const m = note ?? server;
  el.textContent = m.text;
  el.classList.toggle("bad", m.bad);
}

// A note goes after a few seconds, unless hold is set: that one stays until
// the next say(), for a wait whose end is the answer.
function say(text, bad = false, hold = false) {
  note = { text, bad };
  showMsg();
  clearTimeout(noteTimer);
  if (hold) return;
  noteTimer = setTimeout(() => {
    note = null;
    showMsg();
  }, 8000);
}

// --- live updates ---
// One EventSource per visible page. The server sends the whole overview on
// connect and then only what changed, as HTML fragments that each replace the
// element with the same id as the event.
let source = null;
let retryTimer = null;
const slots = ["printers", "opts", "queue", "queues", "recent", "history", "need", "foot"];

function swap(id, html) {
  const el = $(id);
  if (!el) return;
  el.outerHTML = html;
  if (id === "foot") readServerMsg();
  if (id === "opts") renderOpts();
  if (id === "queues") markSelected();
}

function connect() {
  if (source) return;
  // The history, scan and settings tabs ask for their own fragments only.
  const page = document.body.dataset.page;
  source = new EventSource(["history", "scan", "settings"].includes(page) ? `/events?page=${page}` : "/events");
  for (const id of slots) {
    source.addEventListener(id, (e) => swap(id, e.data));
  }
  if (page === "scan") {
    source.addEventListener("open", () => (scanFresh = true));
    source.addEventListener("scan", (e) => scanEvent(e.data));
  }
  // The browser reconnects on its own, and the server then sends everything
  // again; until it does, say so instead of showing stale numbers quietly.
  // When the browser gives up (readyState CLOSED, for instance after the server
  // answered with something that is not a stream), it will not retry, so retry
  // from here every few seconds until the stream is back.
  source.onerror = () => {
    server = { text: "Lost the connection to skrá. Reconnecting.", bad: true };
    showMsg();
    if (source && source.readyState === EventSource.CLOSED) {
      disconnect();
      retryTimer = setTimeout(connect, 5000);
    }
  };
}

function disconnect() {
  clearTimeout(retryTimer);
  if (source) source.close();
  source = null;
}

// parseList reads the JSON list in a data attribute; a missing or broken one
// is an empty list.
function parseList(raw) {
  try {
    return JSON.parse(raw || "[]");
  } catch (err) {
    return [];
  }
}

// --- the confirm dialog ---
// One floating, framed dialog. It resolves false for the safe button or Escape
// and gives the focus back to where it was. For a plain confirm it resolves
// true; when choices ([[value, label], ...]) are given it resolves the picked
// value, with up to three as buttons and more as a select. restore is a
// selector for the button, because the poll may have swapped it for a new
// element while the dialog was open.
function confirmBox(title, text, yes, no, restore, choices, kind = "sure") {
  return new Promise((resolve) => {
    const d = $("dialog");
    const back = document.activeElement;
    $("dlg-title").textContent = title;
    $("dlg-text").textContent = text;
    $("dlg-yes").textContent = yes;
    $("dlg-yes").className = `btn ${kind}`; // red for what cannot be undone, the accent for the rest
    $("dlg-no").textContent = no;

    let picked = choices?.[0]?.[0];
    const box = $("dlg-choice");
    let first = $("dlg-no");
    box.replaceChildren();
    box.hidden = !choices;
    if (choices && choices.length > 3) {
      const select = document.createElement("select");
      select.setAttribute("aria-label", "Printer");
      for (const [v, label] of choices) select.append(new Option(label, v));
      select.onchange = () => (picked = select.value);
      box.append(select);
      first = select;
    } else if (choices) {
      const group = document.createElement("div");
      group.className = "seg";
      group.setAttribute("role", "group");
      const mark = () => {
        for (const b of group.children) {
          b.className = b.dataset.val === picked ? "on" : "";
          b.setAttribute("aria-pressed", String(b.dataset.val === picked));
        }
      };
      for (const [v, label] of choices) {
        const b = document.createElement("button");
        b.type = "button";
        b.dataset.val = v;
        b.textContent = label;
        b.onclick = () => {
          picked = v;
          mark();
        };
        group.append(b);
      }
      mark();
      box.append(group);
      first = group.children[0];
    }
    d.hidden = false;
    first.focus();
    const done = (v) => {
      d.hidden = true;
      d.onkeydown = $("dlg-yes").onclick = $("dlg-no").onclick = null;
      box.replaceChildren();
      box.hidden = true;
      const target = back?.isConnected ? back : restore && document.querySelector(restore);
      target?.focus?.();
      resolve(v && choices ? picked : v);
    };
    $("dlg-yes").onclick = () => done(true);
    $("dlg-no").onclick = () => done(false);
    d.onkeydown = (e) => {
      if (e.key === "Escape") done(false);
    };
  });
}

// --- actions ---
// Every action is a POST that answers with the sentence for the footer: the
// server's own words when it worked or when CUPS refused. The button that
// started it is off while the request runs and on again afterwards: the poll
// swaps a fragment only when its HTML changed, and a refused action changes
// nothing, so the swap cannot be what turns the button back on.
// sendRaw answers the Response, or null when skrá could not be reached; send
// answers whether the server did it.
async function sendRaw(url, body, button) {
  if (button) button.disabled = true;
  try {
    const res = await post(url, body);
    say((await res.text()).trim() || (res.ok ? "Done." : `skrá answered ${res.status}.`), !res.ok);
    return res;
  } catch (err) {
    say("Could not reach skrá. Is it still running?", true);
    return null;
  } finally {
    if (button?.isConnected) button.disabled = false;
  }
}

async function send(url, body, button) {
  return (await sendRaw(url, body, button))?.ok ?? false;
}

async function moveJob(b) {
  const { job } = b.dataset;
  const targets = parseList(b.dataset.targets);
  if (targets.length === 0) return;
  const to = await confirmBox(b.dataset.moveTitle, `Choose the printer to move job ${job} to.`, b.dataset.moveLabel,
    "keep it here", `[data-act="move"][data-job="${job}"]`, targets.map((t) => [t.name, t.label]), "go");
  if (!to) return;
  await send(`/jobs/${encodeURIComponent(job)}/move`, new URLSearchParams({ to }), b);
}

async function jobAction(b) {
  const { act, job } = b.dataset;
  if (act === "move") return moveJob(b);
  if (b.dataset.confirm) {
    const ok = await confirmBox(b.dataset.confirmTitle, b.dataset.confirm, b.dataset.confirmLabel, "keep printing",
      `[data-act="${act}"][data-job="${job}"]`);
    if (!ok) return;
  }
  await send(`/jobs/${encodeURIComponent(job)}/${act === "reprint" ? "restart" : act}`, undefined, b);
}

async function testPage(b) {
  await send(`/printers/${encodeURIComponent(b.dataset.printer)}/testpage`, new URLSearchParams({ hold: String(opts.hold) }), b);
}

document.addEventListener("click", (e) => {
  const pick = e.target.closest("#cfg [data-pick], #add [data-pick]");
  if (pick) {
    for (const x of pick.parentElement.children) {
      x.classList.toggle("on", x === pick);
      x.setAttribute("aria-pressed", String(x === pick));
    }
    if (pick.parentElement.dataset.group === "driver") showDrivers(pick.dataset.pick === "choose");
    return;
  }
  const o = e.target.closest("[data-opt]");
  if (o) {
    const v = o.dataset.val;
    opts[o.dataset.opt] = v === "true" ? true : v === "false" ? false : v;
    renderOpts();
    return;
  }
  const b = e.target.closest("button[data-act]");
  if (!b) return;
  if (b.dataset.act.startsWith("log-")) logAction(b);
  else if (b.dataset.job) jobAction(b);
  else if (b.dataset.act === "testpage") testPage(b);
  else if (b.dataset.q) queueAction(b);
  else addAction(b);
});

// --- the printers tab ---
// The queue table is swapped by the event stream; the settings panel under it
// is not, so what is typed into it stays until it is saved or closed. It is
// loaded from the server as HTML and loaded again after a save. No instant
// action reloads it: those live in the table and on the overview cards.
let panelFor = "";
let panelAsked = 0; // the latest panel request; an older answer is dropped

function markSelected() {
  for (const tr of document.querySelectorAll("#queues tr[data-q]")) tr.classList.toggle("sel", tr.dataset.q === panelFor);
}

async function loadPanel(name) {
  const panel = $("panel");
  if (!panel) return;
  const mine = ++panelAsked;
  try {
    const res = await fetch(`/printers/${encodeURIComponent(name)}/settings`, { cache: "no-store" });
    const text = await res.text();
    if (mine !== panelAsked) return;
    if (!res.ok) {
      say(text.trim() || `skrá answered ${res.status}.`, true);
      return;
    }
    panel.innerHTML = text;
    panelFor = name;
    markSelected();
  } catch (err) {
    if (mine === panelAsked) say("Could not reach skrá. Is it still running?", true);
  }
}

// closePanel also drops a settings answer still on its way, so a slow one
// cannot open the panel again after the user closed it.
function closePanel() {
  panelAsked++;
  panelFor = "";
  $("panel")?.replaceChildren();
  markSelected();
}

// settingsForm reads the fields of the panel that differ from what the panel
// was loaded with (data-was): the fields by name and the button rows by group.
// The panel is never swapped live, so it can be stale; a field the user did not
// touch is not sent, so a save cannot undo what changed elsewhere meanwhile.
function settingsForm(root) {
  const form = new URLSearchParams();
  for (const el of root.querySelectorAll("input[name], select[name]")) {
    if (el.value !== el.dataset.was) form.set(el.name, el.value);
  }
  for (const g of root.querySelectorAll("[data-group]")) {
    const on = g.querySelector("button.on");
    if (on && on.dataset.pick !== g.dataset.was) form.set(g.dataset.group, on.dataset.pick);
  }
  return form;
}

async function queueAction(b) {
  const { act, q } = b.dataset;
  const base = `/printers/${encodeURIComponent(q)}`;
  const restore = `[data-act="${act}"][data-q="${CSS.escape(q)}"]`;
  switch (act) {
    case "configure":
      if (panelFor === q) closePanel();
      else await loadPanel(q);
      return;
    case "close":
      closePanel();
      return;
    case "save": {
      const root = $("cfg");
      if (root?.dataset.q !== q) return;
      const form = settingsForm(root);
      if (form.toString() === "") {
        say("Nothing to save.");
        return;
      }
      if (await send(`${base}/settings`, form, b)) await loadPanel(q);
      return;
    }
    case "remove":
    case "cancel-all": {
      if (!(await confirmBox(b.dataset.confirmTitle, b.dataset.confirm, b.dataset.confirmLabel, b.dataset.keep, restore))) return;
      // The button says "remove"; the route is the CUPS operation, delete.
      if (!(await send(`${base}/${act === "remove" ? "delete" : act}`, undefined, b))) return;
      if (act === "remove" && panelFor === q) closePanel();
      return;
    }
    case "move-all": {
      const targets = parseList(b.dataset.targets);
      if (targets.length === 0) return;
      const to = await confirmBox(b.dataset.moveTitle, b.dataset.moveText, b.dataset.moveLabel, b.dataset.keep, restore,
        targets.map((t) => [t.name, t.label]), "go");
      if (to) await send(`${base}/move-all`, new URLSearchParams({ to }), b);
      return;
    }
    case "command":
      // Only Clean carries confirm texts, because it uses ink.
      if (b.dataset.confirm && !(await confirmBox(b.dataset.confirmTitle, b.dataset.confirm, b.dataset.confirmLabel, b.dataset.keep, restore, undefined, "go"))) return;
      await send(`${base}/command`, new URLSearchParams({ command: b.dataset.command }), b);
      return;
    default: // default, pause, resume
      await send(`${base}/${act}`, undefined, b);
  }
}


// --- adding a printer ---
// A search asks CUPS, which looks for as long as the button says and answers
// when that is over, so the browser counts the seconds down meanwhile; nothing
// runs by itself. The result is a table of devices. A device (or an address
// typed by hand) opens the add panel, which the server renders; the panel is
// not part of the event stream, so what is typed into it stays.
async function search(b) {
  const box = $("devices");
  let left = Number(b.dataset.seconds) || 10;
  const wait = document.createElement("div");
  const count = document.createElement("span");
  wait.className = "wait";
  count.className = "cd";
  wait.append("looking for printers \u00b7 ", count, " s");
  const show = () => (count.textContent = String(left));
  show();
  box.replaceChildren(wait);
  b.disabled = true;
  const tick = setInterval(() => {
    left = Math.max(0, left - 1);
    show();
  }, 1000);
  try {
    const res = await post("/printers/search");
    const text = await res.text();
    if (res.ok) {
      box.innerHTML = text;
    } else {
      box.replaceChildren();
      say(text.trim() || `skrá answered ${res.status}.`, true);
    }
  } catch (err) {
    box.replaceChildren();
    say("Could not reach skrá. Is it still running?", true);
  } finally {
    clearInterval(tick);
    if (b.isConnected) b.disabled = false;
  }
}

async function openAdd(device, info, model, id) {
  const slot = $("add-panel");
  if (!slot) return;
  const query = new URLSearchParams({ uri: device, info, model, id });
  try {
    const res = await fetch(`/printers/new?${query}`, { cache: "no-store" });
    const text = await res.text();
    if (!res.ok) {
      say(text.trim() || `skrá answered ${res.status}.`, true);
      return;
    }
    slot.innerHTML = text;
    if (!$("ppd-row").hidden) loadDrivers();
    $("a-name").focus();
  } catch (err) {
    say("Could not reach skrá. Is it still running?", true);
  }
}

// The driver list is loaded when it is first shown and again when the maker
// changes. An answer that comes after a newer question is dropped.
let driversAsked = 0;

async function loadDrivers() {
  const list = $("ppd-list");
  if (!list) return;
  const mine = ++driversAsked;
  const query = new URLSearchParams({ id: document.querySelector('#add input[name="id"]').value, make: $("a-make").value.trim() });
  const wait = document.createElement("span");
  wait.className = "wait";
  wait.textContent = "loading the drivers CUPS has";
  list.replaceChildren(wait);
  let html;
  try {
    const res = await fetch(`/printers/drivers?${query}`, { cache: "no-store" });
    const text = await res.text();
    if (mine !== driversAsked) return;
    if (!res.ok) {
      wait.textContent = `could not list drivers: ${text.trim() || res.status}`;
      return;
    }
    html = text;
  } catch (err) {
    if (mine === driversAsked) wait.textContent = "could not list drivers: skrá does not answer";
    return;
  }
  list.innerHTML = html;
}

function showDrivers(on) {
  const row = $("ppd-row");
  if (!row) return;
  const first = row.hidden && on && !$("ppd-list").firstChild;
  row.hidden = !on;
  if (first) loadDrivers();
}

document.addEventListener("change", (e) => {
  if (e.target.id === "a-make") loadDrivers();
});

// addForm reads every field of the add panel: the fields by name and the
// button rows by group.
function addForm(root) {
  const form = new URLSearchParams();
  for (const el of root.querySelectorAll("input[name], select[name]")) form.set(el.name, el.value);
  for (const g of root.querySelectorAll("[data-group]")) {
    const on = g.querySelector("button.on");
    if (on) form.set(g.dataset.group, on.dataset.pick);
  }
  return form;
}

async function createPrinter(b) {
  const root = $("add");
  if (!root) return;
  const form = addForm(root);
  const name = form.get("name").trim();
  say(form.get("driver") === "everywhere"
    ? `Adding ${name}: CUPS asks the printer what it can do, this takes a few seconds.`
    : `Adding ${name}.`, false, true);
  const res = await sendRaw("/printers/add", form, b);
  // The queue exists after a success, and after a failure that says so.
  if (res && (res.ok || res.headers.get("X-Skra-Added") === "true")) $("add-panel")?.replaceChildren();
}

function addAction(b) {
  switch (b.dataset.act) {
    case "search":
      return search(b);
    case "add-device":
      return openAdd(b.dataset.device, b.dataset.info, b.dataset.model, b.dataset.id);
    case "add-manual": {
      const uri = $("manual-uri").value.trim();
      if (!uri) {
        say("Type the printer's address first. It looks like ipp://printer.local/ipp/print.", true);
        return;
      }
      return openAdd(uri, "", "", "");
    }
    case "cancel-add":
      $("add-panel").replaceChildren();
      return;
    case "create":
      return createPrinter(b);
  }
}
// --- the CUPS log ---
// The log section is loaded once when the tab opens and again on "refresh log"
// and after the level was set; the event stream does not carry it, because a
// journal that moves under the reader is hard to read. An answer that comes
// after a newer question is dropped.
let logAsked = 0;
let logBusy = false;

async function loadLog() {
  const slot = $("log");
  if (!slot) return;
  const mine = ++logAsked;
  try {
    const res = await fetch("/printers/log", { cache: "no-store" });
    const text = await res.text();
    if (mine !== logAsked) return;
    if (!res.ok) {
      say(text.trim() || `skrá answered ${res.status}.`, true);
      return;
    }
    slot.innerHTML = text;
    logPick = ""; // the new section has its password row closed and empty
    const box = $("logbox");
    if (box) box.scrollTop = box.scrollHeight;
  } catch (err) {
    if (mine === logAsked) say("Could not reach skrá. Is it still running?", true);
  }
}

// The level switch. For a user other than root the section has a password
// row, #log-pw, because CUPS takes a change of cupsd.conf only with the login
// password: picking a level opens the row, and the level goes from there with
// the password. The password is read from the field when it is sent, and the
// row closes and the field empties after every answer; nothing keeps it.
let logPick = "";

async function logAction(b) {
  const { act, level } = b.dataset;
  if (act === "log-refresh") {
    b.disabled = true;
    await loadLog();
    if (b.isConnected) b.disabled = false;
    return;
  }
  if (act === "log-cancel") return closeLogPassword();
  if (act === "log-send") return sendLogPassword();
  if (logBusy || b.classList.contains("on")) return;
  const row = $("log-pw");
  if (!row) return setLogLevel(level, "", b);
  logPick = level;
  for (const x of b.parentElement.children) x.classList.toggle("pick", x === b);
  row.hidden = false;
  $("log-password")?.focus();
}

function closeLogPassword() {
  logPick = "";
  const field = $("log-password");
  if (field) field.value = "";
  const row = $("log-pw");
  if (row) row.hidden = true;
  for (const x of document.querySelectorAll('#log [data-act="log-level"]')) x.classList.remove("pick");
}

function sendLogPassword() {
  const field = $("log-password");
  if (logBusy || !logPick || !field) return;
  if (field.value === "") {
    say("Type your password first.", true);
    field.focus();
    return;
  }
  setLogLevel(logPick, field.value, document.querySelector('#log [data-act="log-send"]'));
}

async function setLogLevel(level, password, button) {
  logBusy = true;
  say(`Setting the log level to ${level}. CUPS restarts its scheduler, this takes a few seconds.`, false, true);
  try {
    const body = new URLSearchParams({ level });
    if (password) body.set("password", password);
    try {
      await send("/printers/log/level", body, button);
    } finally {
      closeLogPassword();
    }
    // Whatever the answer was, the section shows what cupsd.conf says now.
    await loadLog();
  } finally {
    logBusy = false;
  }
}

// Enter in the password field sends, Escape closes the row.
document.addEventListener("keydown", (e) => {
  if (e.target.id !== "log-password") return;
  if (e.key === "Enter") {
    e.preventDefault();
    sendLogPassword();
  } else if (e.key === "Escape") {
    closeLogPassword();
  }
});

if ($("log")) loadLog();

// --- printing a file ---
// The choices live in the #opts fragment as JSON; what was picked stays here
// across swaps. A choice that the queue does not offer falls back to its default.
// The server decides what a queue offers: quality and paper are in the list
// only when it lists them, and a control for one is drawn only when there is
// a choice, so offer says which of them the form sends.
const opts = { printer: "", sides: "", color: "", quality: "", paper: "", copies: "1", hold: false };
const offer = { quality: false, paper: false };
const maxUpload = 200 * 1024 * 1024;

// While a preset is on its way into the form, nothing may start with the values
// that are in it: presetBusy is true from the pick until it is in, failed or
// was dropped, and holds the buttons. A file that comes meanwhile waits for the
// end of it, and is not printed when the preset did not load.
let presetBusy = false;
let presetFailed = false; // the newest pick ended without its values in the form
let presetWaiters = [];

async function presetSettled() {
  while (presetBusy) await new Promise((done) => presetWaiters.push(done));
}

function seg(key, choices) {
  const group = document.createElement("div");
  group.className = "seg";
  group.setAttribute("role", "group");
  for (const [v, label] of choices) {
    const b = document.createElement("button");
    b.type = "button";
    b.className = opts[key] === v ? "on" : "";
    b.dataset.opt = key;
    b.dataset.val = String(v);
    b.setAttribute("aria-pressed", String(opts[key] === v));
    b.textContent = label;
    group.append(b);
  }
  return group;
}

function renderOpts() {
  const el = $("opts");
  if (!el) return;
  const printers = parseList(el.dataset.printers);
  if (!printers.some((p) => p.name === opts.printer)) opts.printer = el.dataset.default || printers[0]?.name || "";
  const p = printers.find((x) => x.name === opts.printer);
  if (!p) {
    el.replaceChildren();
    return;
  }
  const sides = p.sides || [];
  const colors = p.color || [];
  if (!sides.includes(opts.sides)) opts.sides = p.sidesDefault || sides[0] || "";
  if (!colors.includes(opts.color)) opts.color = p.colorDefault || colors[0] || "";
  const two = sides.includes("two-sided-long-edge") ? "two-sided-long-edge" : sides.find((s) => s.startsWith("two-sided"));
  if (opts.sides === "two-sided-short-edge" && two === "two-sided-long-edge") opts.sides = two;
  const words = p.words || {};
  const qualities = (p.quality || []).map(String);
  if (!qualities.includes(opts.quality)) opts.quality = qualities.includes(String(p.qualityDefault)) ? String(p.qualityDefault) : qualities[0] || "";
  const media = p.media || [];
  if (!media.includes(opts.paper)) opts.paper = media.includes(p.mediaDefault) ? p.mediaDefault : media[0] || "";
  offer.quality = qualities.length > 1;
  offer.paper = media.length > 1;
  el.replaceChildren(
    seg("printer", printers.map((x) => [x.name, x.label])),
    ...(two ? [seg("sides", [["one-sided", "1-sided"], [two, "2-sided"]])] : []),
    ...(colors.includes("color") ? [seg("color", [["color", "color"], ["monochrome", "gray"]])] : []),
    ...(offer.quality ? [seg("quality", qualities.map((q) => [q, words[q] || q]))] : []),
    ...(offer.paper ? [paperSelect(media, words)] : []),
    copiesField(),
    seg("hold", [[false, "print now"], [true, "hold first"]]),
  );
  // A printer switch or a swap of the row must not lose which fields still
  // hold what a preset gave.
  if (presetCtx.kind === "print") refreshSources();
}

// The paper and copies controls carry data-field, not data-opt: a click on
// them must not redraw the row, and their value is read when it changes.
function paperSelect(media, words) {
  const sel = document.createElement("select");
  sel.dataset.field = "paper";
  sel.setAttribute("aria-label", "Paper");
  for (const m of media) {
    const o = document.createElement("option");
    o.value = m;
    o.textContent = words[m] || m;
    sel.append(o);
  }
  sel.value = opts.paper;
  return sel;
}

function copiesField() {
  const label = document.createElement("label");
  label.className = "num";
  const input = document.createElement("input");
  input.type = "number";
  input.min = "1";
  input.max = "99";
  input.step = "1";
  input.value = opts.copies;
  input.dataset.field = "copies";
  input.setAttribute("aria-label", "Copies");
  label.append(input, " copies");
  return label;
}

document.addEventListener("input", (e) => {
  if (e.target.dataset?.field === "copies") opts.copies = e.target.value;
});
document.addEventListener("change", (e) => {
  const f = e.target.dataset?.field;
  if (f === "paper") opts.paper = e.target.value;
  if (f === "copies") {
    // A count the server would refuse is put right where it stands.
    const n = Math.min(99, Math.max(1, Math.round(Number(e.target.value)) || 1));
    opts.copies = String(n);
    e.target.value = opts.copies;
  }
});

async function printFile(file) {
  if (file.size > maxUpload) {
    say("Files up to 200 MB can be printed from here.", true);
    return;
  }
  if (presetBusy) {
    say(`"${file.name}" waits for the preset.`, false, true);
    await presetSettled();
    if (presetFailed) {
      say(`"${file.name}" was not printed, because the preset did not load. Drop it again to print it as the form stands.`, true);
      return;
    }
  }
  if (!opts.printer) {
    say("There is no printer to send it to.", true);
    return;
  }
  // The server reads the form as it arrives, so the file has to come last.
  const form = new FormData();
  form.append("printer", opts.printer);
  if (opts.sides) form.append("sides", opts.sides);
  if (opts.color) form.append("color", opts.color);
  const copies = Math.round(Number(opts.copies));
  if (copies >= 1 && copies <= 99) form.append("copies", String(copies));
  if (offer.quality && opts.quality) form.append("quality", opts.quality);
  if (offer.paper && opts.paper) form.append("paper", opts.paper);
  form.append("hold", String(opts.hold));
  form.append("file", file);
  say(`Sending "${file.name}".`);
  await send("/print", form);
}

// The printers tab has no print form: its elements are not there.
if ($("choose")) $("choose").onclick = () => $("file").click();
if ($("file")) {
  $("file").onchange = (e) => {
    const f = e.target.files[0];
    e.target.value = "";
    if (f) printFile(f);
  };
}
document.addEventListener("keydown", (e) => {
  if (e.key === "o" && $("file") && !e.ctrlKey && !e.metaKey && !e.altKey && $("dialog").hidden && !presetOpen() &&
      !/INPUT|TEXTAREA|SELECT|OPTION/.test(document.activeElement.tagName)) {
    $("file").click();
  }
});
const drop = $("drop");
const hasFiles = (e) => drop && e.dataTransfer?.types.includes("Files");
document.addEventListener("dragover", (e) => {
  if (!hasFiles(e)) return;
  e.preventDefault();
  drop.classList.add("over");
});
document.addEventListener("dragleave", (e) => {
  if (!e.relatedTarget) drop.classList.remove("over");
});
document.addEventListener("drop", (e) => {
  if (!hasFiles(e)) return;
  e.preventDefault();
  drop.classList.remove("over");
  const f = e.dataTransfer.files[0];
  if (f) printFile(f);
});

// --- the scan tab ---
// No scanner is asked before the tab is open: the scanner list and the form
// are fragments loaded when it opens, and the form again when another scanner
// is picked. A scan runs on the server. The event stream's scan fragment holds
// every scan the service knows; the page shows the one it started, or, when
// it started none, one that runs, and forgets a scan whose session is gone
// because it took no page. While the scan has pages the scanner and the
// resolution stay those of its pages. An answer that comes after a newer
// question is dropped.
//
// Under the strip is the save row, which the event stream does not swap, so
// a title being typed stays. It shows while the shown scan has pages, with
// the path the server says a save would write, asked again as the title,
// the format or the number of pages changes. A scan kept from before is
// offered above the form; continue shows it, as it is in the scan fragment.
// With Paperless configured the save row has a switch, Folder or Paperless;
// the last choice, and the last folder, are kept in localStorage. The Paperless
// part of the row is fetched the first time Paperless is picked.
let scanSession = "";
let scanRunning = false;
let lastScans = "";
let scanFormAsked = 0;
let scanLoad = Promise.resolve(); // the scanner list and its form, as last asked for
let scanFormLoad = Promise.resolve(); // the form, as last asked for
let scanPathAsked = 0;
let scanPathFor = "";
let scanHeld = false; // a save or discard of the shown scan is on its way
let scanFresh = false; // the stream connected and has sent no scan fragment yet
const scanEmpty = $("scan-job")?.innerHTML ?? "";

const scanButton = (which) => document.querySelector(`button[data-scan="${which}"]`);

function loadScanners() {
  return (scanLoad = loadScannersNow());
}

async function loadScannersNow() {
  const slot = $("scan-scanners");
  if (!slot) return;
  try {
    const res = await fetch(slot.dataset.src, { cache: "no-store" });
    const text = await res.text();
    if (!res.ok) {
      say(text.trim() || `skrá answered ${res.status}.`, true);
      return;
    }
    slot.innerHTML = text;
  } catch (err) {
    say("Could not reach skrá. Is it still running?", true);
    return;
  }
  tieScanForm(true);
  await loadScanForm();
}

function loadScanForm() {
  return (scanFormLoad = loadScanFormNow());
}

async function loadScanFormNow() {
  const slot = $("scan-form");
  const scanner = $("scan-scanner");
  const mine = ++scanFormAsked;
  slot.replaceChildren();
  showScanButtons();
  if (!scanner) return;
  const wait = document.createElement("div");
  wait.className = "wait";
  wait.textContent = "asking the scanner what it can do";
  slot.replaceChildren(wait);
  try {
    const res = await fetch(`/scan/form?scanner=${encodeURIComponent(scanner.value)}`, { cache: "no-store" });
    const text = await res.text();
    if (mine !== scanFormAsked) return;
    if (!res.ok) {
      slot.replaceChildren();
      say(text.trim() || `skrá answered ${res.status}.`, true);
      return;
    }
    slot.innerHTML = text;
  } catch (err) {
    if (mine !== scanFormAsked) return;
    slot.replaceChildren();
    say("Could not reach skrá. Is it still running?", true);
  }
  showScanButtons();
}

// The scan button waits for a form, for the running scan and for a preset on
// its way into the form; it says "scan more" once the scan has pages.
function showScanButtons() {
  const start = scanButton("start");
  if (!start) return;
  start.disabled = scanRunning || scanHeld || presetBusy || !document.querySelector("#scan-form [data-group]");
  scanButton("stop").hidden = !scanRunning;
  start.querySelector("span").textContent = $("scan-job").querySelector(".pg") ? "scan more" : "scan";
  for (const more of document.querySelectorAll('button[data-scan="more"]')) more.disabled = start.disabled;
  for (const b of document.querySelectorAll('#scan-job button[data-scan="rotate"], #scan-job button[data-scan="drop"]')) b.disabled = scanHeld;
  tieScanForm();
  showSaveRow();
  drawViewer();
}

// shownJob is the shown scan when it is this page's and has pages.
function shownJob() {
  const job = $("scan-job").querySelector(".scanjob");
  return job && job.dataset.session === scanSession && job.querySelector(".pg") ? job : null;
}

// tieScanForm holds the scanner and the resolution to those of the shown
// scan's pages, which the server keeps for the whole scan, and frees them
// when the scan has none. A scan continued from before may be on another
// scanner than the one picked; its form is loaded then, and the preset that
// was in the old form is dropped. With newList the scanner list itself is new
// and its form not loaded yet, so there is nothing to drop.
function tieScanForm(newList = false) {
  const tied = shownJob();
  const scanner = $("scan-scanner");
  if (scanner) {
    if (tied && scanner.value !== tied.dataset.scanner && [...scanner.options].some((o) => o.value === tied.dataset.scanner)) {
      scanner.value = tied.dataset.scanner;
      if (!newList) dropPreset();
      loadScanForm();
    }
    scanner.disabled = Boolean(tied);
    scanner.title = tied ? "This scan stays on this scanner. Save it to change." : "";
  }
  for (const b of document.querySelectorAll('#scan-form [data-group="resolution"] button')) {
    const keep = !tied || b.dataset.pick === tied.dataset.dpi;
    b.disabled = !keep;
    b.title = keep ? "" : `This scan is at ${tied.dataset.dpi} dpi. Save it to change.`;
    if (tied) {
      b.classList.toggle("on", b.dataset.pick === tied.dataset.dpi);
      b.setAttribute("aria-pressed", String(b.dataset.pick === tied.dataset.dpi));
    }
  }
}

// scanNote shows the answer to a start beside the form, or one to a save in
// the save row, in the color the server names: a scanner that is away is
// never red.
function scanNote(text, cls, id = "scan-note") {
  setNote($(id), text, cls);
}

// setNote puts a message into one of the scanmsg lines; empty text hides it.
function setNote(el, text, cls = "") {
  el.textContent = text;
  el.className = cls ? `scanmsg ${cls}` : "scanmsg";
  el.hidden = !text;
}

// scanFields reads the form: the button rows by group, with "feeder · both
// sides" sent as the feeder and duplex.
function scanFields() {
  const form = new URLSearchParams({ session: scanSession, scanner: $("scan-scanner")?.value ?? "" });
  for (const g of document.querySelectorAll("#scan-form [data-group]")) {
    const v = g.querySelector("button.on")?.dataset.pick ?? "";
    if (g.dataset.group === "source") {
      form.set("source", v === "Duplex" ? "Feeder" : v);
      form.set("duplex", String(v === "Duplex"));
    } else {
      form.set(g.dataset.group, v);
    }
  }
  return form;
}

async function startScan(b) {
  b.disabled = true;
  try {
    const res = await post("/scan/start", scanFields());
    const text = (await res.text()).trim();
    if (res.status !== 202) {
      scanNote(text || `skrá answered ${res.status}.`, res.headers.get("X-Skra-Class") ?? "bad");
      return;
    }
    scanNote("");
    scanSession = text;
    scanRunning = true;
    showScans(); // the first news may have come before the answer
  } catch (err) {
    say("Could not reach skrá. Is it still running?", true);
  } finally {
    showScanButtons();
  }
}

function scanEvent(html) {
  lastScans = html;
  const fresh = scanFresh;
  scanFresh = false;
  showScans(fresh);
}

// showScans draws the shown scan from the last scan fragment. fresh says the
// fragment is the first on a stream that just connected, perhaps to a new
// process after an idle exit, which lists every scan that is kept or runs.
function showScans(fresh = false) {
  const t = document.createElement("template");
  t.innerHTML = lastScans;
  showFiled(t.content);
  const jobs = [...t.content.querySelectorAll(".scanjob")];
  if (!scanSession) scanSession = jobs.findLast((j) => j.dataset.running === "true")?.dataset.session ?? "";
  const mine = jobs.find((j) => j.dataset.session === scanSession);
  if (!mine) {
    // Saved or discarded in another tab, or ended with no page while the
    // page was hidden and gone with the process. A scan just started may
    // not be in the list yet, and it runs, so it stays; on a stream that
    // just connected it goes, and the next fragment brings it back.
    if (scanSession && (fresh || !scanRunning) && $("scan-job").querySelector(".scanjob")) forgetScan();
    return;
  }
  $("scan-job").replaceChildren(mine);
  scanRunning = mine.dataset.running === "true";
  if (mine.dataset.gone === "true") scanSession = "";
  showScanButtons();
}

// showFiled draws the fragment's lines of the sends Paperless filed, and of
// the kept scans whose send ended partial or overdue, into their slot, which
// the Scan tab has only with Paperless. A filed scan is gone from the
// fragment, so its line must not wait for the shown scan. The fragment is the
// same for every tab, so a line of a kept scan is left out here when this tab
// shows the scan or has its unsaved row above the form.
function showFiled(frag) {
  const slot = $("scan-filed");
  if (!slot) return;
  const lines = [...frag.querySelectorAll(".filed, .kept")].filter((l) => {
    const id = l.dataset.kept;
    return !id || (id !== scanSession && !document.querySelector(`[data-unsaved="${id}"]`));
  });
  slot.replaceChildren(...lines);
  slot.hidden = !lines.length;
}

// forgetScan clears the strip once the shown scan is saved or discarded.
function forgetScan() {
  scanSession = "";
  scanRunning = false;
  $("scan-job").innerHTML = scanEmpty;
  showScanButtons();
}

// showSaveRow shows the save row while the shown scan has pages; save and
// discard wait while it scans or while one of them is on its way, and all but
// discard wait for a preset on its way into the form.
function showSaveRow() {
  const row = $("scan-save");
  if (!row) return;
  const job = shownJob();
  row.hidden = !job;
  for (const b of row.querySelectorAll("button[data-scan]")) b.disabled = scanRunning || scanHeld || (presetBusy && b.dataset.scan !== "discard");
  showSaveLabel();
  const key = job ? `${job.dataset.session} ${job.dataset.pages}` : "";
  if (key.split(" ")[0] !== scanPathFor.split(" ")[0]) scanNote("", "", "save-note");
  if (key && key !== scanPathFor) {
    scanPathFor = key;
    showScanPath();
  }
  if (!key) scanPathFor = "";
}

const saveFormat = () => document.querySelector('#scan-save [data-group="format"] button.on')?.dataset.pick ?? "pdf";

// remembered reads and keeps a choice in localStorage, which a browser may
// refuse; then the choice lasts the page only.
const remembered = (key) => {
  try {
    return localStorage.getItem(key);
  } catch (err) {
    return null;
  }
};
const remember = (key, value) => {
  try {
    localStorage.setItem(key, value);
  } catch (err) {}
};

let scanDest = "folder"; // "folder" or "paperless"
let paperlessAsked = false;

// saveFolder is the folder picked, as a field of the name and save requests;
// there is none with one folder.
const saveFolder = () => $("scan-folder")?.value;

// correspondentFields is the correspondent as the send takes it: the id of
// the list entry the typed text names, trimmed and ignoring case, or else
// the typed text as a new name.
function correspondentFields() {
  const typed = $("paperless-correspondent")?.value.trim() ?? "";
  if (!typed) return {};
  const key = typed.toLowerCase();
  const hit = [...document.querySelectorAll("#paperless-correspondents option")].find((o) => o.value.trim().toLowerCase() === key);
  return hit ? { correspondent: hit.dataset.id } : { correspondent_new: typed };
}

// showNewMark says "new" beside the correspondent field while the typed
// name is one Paperless does not have.
function showNewMark() {
  const mark = $("paperless-new");
  if (mark) mark.hidden = !("correspondent_new" in correspondentFields());
}

// showSaveLabel names the save button for where the scan goes.
function showSaveLabel() {
  const b = scanButton("save");
  if (!b) return;
  const n = Number(shownJob()?.dataset.pages ?? 0);
  b.lastChild.textContent = scanDest === "paperless" ? `send ${n} ${n === 1 ? "page" : "pages"}` : "save";
}

// loadPaperless puts the Paperless part into the save row, once per page
// load; Paperless that gave no lists, or skrá that did not answer, is asked
// again the next time Paperless is picked.
let paperlessLoading = Promise.resolve();

function loadPaperless() {
  if (!$("scan-paperless-slot") || paperlessAsked) return paperlessLoading;
  paperlessAsked = true;
  return (paperlessLoading = fetchPaperless());
}

async function fetchPaperless() {
  const slot = $("scan-paperless-slot");
  const wait = document.createElement("div");
  wait.className = "wait";
  wait.textContent = "asking Paperless for its lists";
  slot.replaceChildren(wait);
  try {
    const res = await fetch("/scan/paperless", { cache: "no-store" });
    const text = await res.text();
    if (!res.ok) {
      paperlessAsked = false;
      slot.replaceChildren();
      scanNote(text.trim() || `skrá answered ${res.status}.`, res.headers.get("X-Skra-Class") ?? "bad", "save-note");
      return;
    }
    slot.innerHTML = text;
    if (!$("paperless-note").hidden) paperlessAsked = false;
    showNewMark();
  } catch (err) {
    paperlessAsked = false;
    slot.replaceChildren();
    scanNote("Could not reach skrá. Is it still running?", "bad", "save-note");
  }
}

// pickDest shows the Folder or the Paperless half of the save row. A choice
// by hand is remembered; a preset's is not, and its caller loads the
// Paperless part.
function pickDest(dest, byHand = true) {
  scanDest = dest;
  if (byHand) remember("skra.scan.dest", dest);
  for (const x of document.querySelectorAll("#scan-dest [data-pick]")) {
    x.classList.toggle("on", x.dataset.pick === dest);
    x.setAttribute("aria-pressed", String(x.dataset.pick === dest));
  }
  for (const row of document.querySelectorAll('#scan-save [data-dest="folder"]')) row.hidden = dest === "paperless";
  $("scan-paperless-slot").hidden = dest !== "paperless";
  showSaveLabel();
  if (dest === "paperless") {
    if (byHand) loadPaperless();
  } else showScanPath();
}

// The last choices come back with the page.
{
  const folder = $("scan-folder");
  const was = remembered("skra.scan.folder");
  if (folder && was && [...folder.options].some((o) => o.value === was)) folder.value = was;
  if ($("scan-dest") && remembered("skra.scan.dest") === "paperless") pickDest("paperless");
}

// showScanPath asks the server for the path a save would write now.
async function showScanPath() {
  const job = shownJob();
  if (!job || scanDest === "paperless") return;
  const mine = ++scanPathAsked;
  const q = new URLSearchParams({ title: $("scan-title").value, format: saveFormat() });
  if (saveFolder()) q.set("folder", saveFolder());
  try {
    const res = await fetch(`/scan/${encodeURIComponent(job.dataset.session)}/name?${q}`, { cache: "no-store" });
    const text = await res.text();
    if (mine !== scanPathAsked) return;
    if (res.ok) $("scan-path").textContent = text;
    else scanNote(text.trim() || `skrá answered ${res.status}.`, res.headers.get("X-Skra-Class") ?? "bad", "save-note");
  } catch (err) {
    if (mine === scanPathAsked) scanNote("Could not reach skrá. Is it still running?", "bad", "save-note");
  }
}

// saveScan saves the shown scan into the folder, or sends it to Paperless.
// A 200 or a 202 forgets it: a send answered 202 is in Paperless's hands and
// the server waits for it.
async function saveScan(b) {
  const id = scanSession;
  if (!id) return;
  const paperless = scanDest === "paperless";
  const form = new URLSearchParams({ title: $("scan-title").value });
  if (paperless) {
    form.set("document_type", $("paperless-type")?.value ?? "");
    for (const [k, v] of Object.entries(correspondentFields())) form.set(k, v);
  } else {
    form.set("format", saveFormat());
    if (saveFolder()) form.set("folder", saveFolder());
  }
  scanHeld = true;
  showScanButtons();
  try {
    const res = await post(`/scan/${encodeURIComponent(id)}/${paperless ? "send" : "save"}`, form);
    const text = (await res.text()).trim();
    const cls = res.headers.get("X-Skra-Class") ?? "bad";
    if (!res.ok) {
      scanNote(text || `skrá answered ${res.status}.`, cls, "save-note");
      // A type or correspondent Paperless no longer has: the server dropped
      // its lists, so fetch the part again, which also empties both fields.
      if (paperless && res.status === 502 && cls === "need") {
        paperlessAsked = false;
        loadPaperless();
      }
      return;
    }
    $("scan-title").value = "";
    if (paperless) {
      for (const el of [$("paperless-type"), $("paperless-correspondent")]) if (el) el.value = "";
      showNewMark();
    }
    refillPreset();
    if (scanSession === id) forgetScan();
    scanNote(text, paperless ? res.headers.get("X-Skra-Class") ?? "" : ""); // the save row went with the scan
  } catch (err) {
    say("Could not reach skrá. Is it still running?", true);
  } finally {
    scanHeld = false;
    showScanButtons();
  }
}

// discardScan asks first, naming the pages, and then deletes the scan: the
// one a row above the form offers, or the shown one.
async function discardScan(b) {
  const offered = b.dataset.session;
  const id = offered || scanSession;
  if (!id) return;
  let { confirm: text, confirmLabel: label } = b.dataset;
  if (!offered) {
    const n = Number(shownJob()?.dataset.pages ?? 0);
    const pages = n === 1 ? "1 page" : `${n} pages`;
    text = `The scan and its ${pages} are deleted, not saved.`;
    label = `discard ${pages}`;
  }
  const restore = offered ? `[data-scan="discard"][data-session="${id}"]` : '#scan-save [data-scan="discard"]';
  if (!(await confirmBox(b.dataset.confirmTitle, text, label, "keep it", restore))) return;
  const note = offered ? "scan-note" : "save-note";
  const shown = id === scanSession;
  b.disabled = true;
  if (shown) {
    scanHeld = true;
    showScanButtons();
  }
  try {
    const res = await post(`/scan/${encodeURIComponent(id)}/discard`);
    const answer = (await res.text()).trim();
    if (!res.ok && res.status !== 404) {
      scanNote(answer || `skrá answered ${res.status}.`, res.headers.get("X-Skra-Class") ?? "bad", note);
      return;
    }
    dropOffer(id);
    if (scanSession === id) forgetScan();
    scanNote(answer, res.ok ? "" : res.headers.get("X-Skra-Class") ?? "need");
  } catch (err) {
    say("Could not reach skrá. Is it still running?", true);
  } finally {
    if (shown) scanHeld = false;
    if (b.isConnected) b.disabled = false;
    showScanButtons();
  }
}

// dropOffer removes the row that offers a scan kept from before, and the
// heading with the last one, and the line the scan has among the filed sends.
function dropOffer(id) {
  document.querySelector(`[data-unsaved="${id}"]`)?.remove();
  const box = $("scan-unsaved");
  if (box && !box.querySelector("[data-unsaved]")) box.remove();
  document.querySelector(`[data-kept="${id}"]`)?.remove();
  const slot = $("scan-filed");
  if (slot && !slot.children.length) slot.hidden = true;
}

// continueScan shows a scan kept from before, to scan more into, turn, drop
// and save. It brings its own scanner and resolution, so a preset that was
// picked for the next scan goes.
function continueScan(b) {
  dropPreset();
  scanSession = b.dataset.session;
  scanRunning = false;
  dropOffer(scanSession);
  scanNote("");
  showScans();
}

// editPage turns or drops a page, from the strip or from the viewer; both
// change with the event stream.
function editPage(b) {
  const id = shownJob()?.dataset.session;
  if (!id) return;
  const url = `/scan/${encodeURIComponent(id)}/page/${encodeURIComponent(b.dataset.n)}/${b.dataset.scan}`;
  // The picture's file goes along, so a click on a page that moved since,
  // after a drop that the strip does not show yet, edits no other page.
  const img = viewerAt ? $("viewer-img") : b.closest(".pg")?.querySelector("img");
  const file = new URL(img?.src || location.href, location.href).searchParams.get("f") ?? "";
  const fields = new URLSearchParams({ file });
  if (b.dataset.scan === "rotate") fields.set("by", b.dataset.by);
  send(url, fields, b);
}

// --- the page viewer ---
// It shows page viewerAt of the shown scan as large as the window, drawn from
// the strip each time that changes, so a turn, a dropped page or a new one
// shows in both. 0 is closed.
let viewerAt = 0;
let viewerBig = false;

function openViewer(n) {
  if (!$("dialog").hidden) return; // a question is open, and waits in front
  viewerAt = n;
  viewerBig = false;
  drawViewer();
  $("viewer").focus();
}

// closeViewer gives the focus back to the page it showed, if that is there.
function closeViewer() {
  const n = viewerAt;
  viewerAt = 0;
  $("viewer").hidden = true;
  $("viewer-img").removeAttribute("src");
  $("scan-job").querySelector(`button.th[data-n="${n}"]`)?.focus();
}

function drawViewer() {
  const v = $("viewer");
  if (!v || !viewerAt) return;
  const pages = [...$("scan-job").querySelectorAll(".pg .th img")];
  if (!pages.length) {
    closeViewer();
    return;
  }
  viewerAt = Math.min(viewerAt, pages.length);
  const from = pages[viewerAt - 1];
  const img = $("viewer-img");
  if (img.getAttribute("src") !== from.getAttribute("src")) img.src = from.getAttribute("src");
  img.className = from.className;
  img.alt = from.alt;
  $("viewer-n").textContent = `page ${viewerAt} of ${pages.length}`;
  for (const b of v.querySelectorAll("[data-scan]")) {
    b.dataset.n = viewerAt;
    b.hidden = scanRunning;
    b.disabled = scanHeld;
  }
  v.querySelector('[data-view="-1"]').disabled = viewerAt === 1;
  v.querySelector('[data-view="1"]').disabled = viewerAt === pages.length;
  v.querySelector('[data-view="zoom"]').textContent = viewerBig ? "whole page" : "larger";
  v.hidden = false;
  sizeViewer();
}

// sizeViewer fits the page into the window, or makes it as wide as the window
// and at least twice as large. A quarter turn swaps the sides of the page as
// it lies; the picture keeps its own and is turned around the center.
function sizeViewer() {
  const img = $("viewer-img");
  const page = $("viewer-page");
  if (!viewerAt || !img.naturalWidth) return;
  const area = $("viewer-area");
  const pad = getComputedStyle(area);
  const wide = area.offsetWidth - 2 * parseFloat(pad.paddingLeft);
  const high = area.offsetHeight - 2 * parseFloat(pad.paddingTop);
  const lying = img.classList.contains("turn90") || img.classList.contains("turn270");
  const w = lying ? img.naturalHeight : img.naturalWidth;
  const h = lying ? img.naturalWidth : img.naturalHeight;
  const fit = Math.min(wide / w, high / h);
  const by = viewerBig ? Math.max(2 * fit, wide / w) : fit;
  page.classList.toggle("big", viewerBig);
  page.style.width = `${w * by}px`;
  page.style.height = `${h * by}px`;
  img.style.width = `${img.naturalWidth * by}px`;
  img.style.height = `${img.naturalHeight * by}px`;
}

// zoomViewer changes between the whole page and larger. at is the click, and
// the spot under it stays in the middle of the window.
function zoomViewer(at) {
  const page = $("viewer-page");
  const box = page.getBoundingClientRect();
  const x = at ? (at.clientX - box.left) / box.width : 0.5;
  const y = at ? (at.clientY - box.top) / box.height : 0;
  viewerBig = !viewerBig;
  drawViewer();
  const area = $("viewer-area");
  area.scrollLeft = page.offsetLeft - area.offsetLeft + x * page.offsetWidth - area.clientWidth / 2;
  area.scrollTop = page.offsetTop - area.offsetTop + y * page.offsetHeight - area.clientHeight / 2;
}

function turnViewer(by) {
  const n = viewerAt + by;
  if (n < 1 || n > $("scan-job").querySelectorAll(".pg").length) return;
  viewerAt = n;
  drawViewer();
  $("viewer-area").scrollTo(0, 0);
}

if ($("viewer")) {
  $("viewer-img").onload = sizeViewer;
  addEventListener("resize", sizeViewer);
  $("viewer").addEventListener("click", (e) => {
    const b = e.target.closest("[data-view]");
    if (b) {
      if (b.dataset.view === "close") closeViewer();
      else if (b.dataset.view === "zoom") zoomViewer();
      else turnViewer(Number(b.dataset.view));
    } else if (e.target.closest("#viewer-page")) zoomViewer(e);
    else if (e.target === $("viewer-area")) closeViewer();
  });
  document.addEventListener("keydown", (e) => {
    if (!viewerAt || !$("dialog").hidden || presetOpen() || e.ctrlKey || e.metaKey || e.altKey) return;
    if (e.key === "Escape") closeViewer();
    else if (e.key === "ArrowLeft") turnViewer(-1);
    else if (e.key === "ArrowRight") turnViewer(1);
  });
}

// --- presets on the scan tab and the print row ---
// One set of helpers serves both: presetCtx says which page this is, and holds
// what differs (the fields, their urls, how a pick fills the page). A pick
// never starts anything. On the Scan tab the preset row fills the start form
// and the save row; on the print row it fills the printer and its options. Every visit starts at "no preset": the pick is not kept anywhere, and
// a pick never changes what the page remembers of the destination and the
// folder. A filled field shows where its value came from, in the .src span at
// its row, for as long as it still holds the value the pick gave it. A pick
// that needs another scanner switches to it and waits for its form first, and
// fills only when the form is there; a newer pick drops an older one.
const presetSep = "\x1f";
const presetKeys = ["scanner", "source", "color", "resolution", "size", "destination", "folder", "format", "title", "document_type", "correspondent"];
let presetValue = ""; // the pick whose values are in the form; "" for none
let presetPath = [];
let presetStamp = "";
let presetBase = {}; // the form's values right after the pick, by field
let presetSrc = {}; // the words for the .src spans, by field
let presetTitle = ""; // the title a pick filled in last; the next pick takes it away
let presetAsked = 0; // the latest pick; an older one is dropped
let presetWant = ""; // what the select was last set to
let presetListAsked = 0;

const same = (a, b) => (a ?? "") === (b ?? "");
const groupOn = (root, group) => document.querySelector(`${root} [data-group="${group}"] button.on`)?.dataset.pick ?? null;
const groupWas = (root, group) => document.querySelector(`${root} [data-group="${group}"]`)?.dataset.was ?? null;

// paperlessLists says whether Paperless gave its lists. Without them an empty
// type or correspondent is no choice of the person's.
const paperlessLists = () => Boolean($("paperless-type")) && Boolean($("paperless-note")?.hidden);

// How each field reads from the page. A field the page does not have reads null.
const presetRead = {
  scanner: () => $("scan-scanner")?.value ?? null,
  source: () => groupOn("#scan-form", "source"),
  color: () => groupOn("#scan-form", "color"),
  resolution: () => groupOn("#scan-form", "resolution"),
  size: () => groupOn("#scan-form", "size"),
  destination: () => ($("scan-dest") ? scanDest : null),
  folder: () => $("scan-folder")?.value ?? null,
  format: () => groupOn("#scan-save", "format"),
  title: () => $("scan-title")?.value ?? null,
  document_type: () => {
    const o = paperlessLists() ? $("paperless-type").selectedOptions[0] : null;
    return o ? (o.value ? o.textContent : "") : null;
  },
  correspondent: () => $("paperless-correspondent")?.value.trim() || (paperlessLists() ? "" : null),
};

// What a field is when the preset leaves it to the form: the form's own
// default, or the last choice made by hand for the destination and the folder.
const presetDefault = {
  source: () => groupWas("#scan-form", "source"),
  color: () => groupWas("#scan-form", "color"),
  resolution: () => groupWas("#scan-form", "resolution"),
  size: () => groupWas("#scan-form", "size"),
  format: () => groupWas("#scan-save", "format"),
  destination: () => (!$("scan-dest") ? null : remembered("skra.scan.dest") === "paperless" ? "paperless" : "folder"),
  folder: () => {
    const f = $("scan-folder");
    const was = remembered("skra.scan.folder");
    return f && was && [...f.options].some((o) => o.value === was) ? was : f?.options[0]?.value ?? null;
  },
  document_type: () => "",
  correspondent: () => "",
};

function setGroup(root, group, value) {
  const buttons = [...document.querySelectorAll(`${root} [data-group="${group}"] button`)];
  if (!buttons.some((b) => b.dataset.pick === value && !b.disabled)) return false;
  for (const b of buttons) {
    b.classList.toggle("on", b.dataset.pick === value);
    b.setAttribute("aria-pressed", String(b.dataset.pick === value));
  }
  return true;
}

const typeOption = (name) => [...($("paperless-type")?.options ?? [])].find((o) => o.value && o.textContent === name);

// How each field is written into the page; false when the page cannot take it.
const presetWrite = {
  source: (v) => setGroup("#scan-form", "source", v),
  color: (v) => setGroup("#scan-form", "color", v),
  resolution: (v) => setGroup("#scan-form", "resolution", v),
  size: (v) => setGroup("#scan-form", "size", v),
  format: (v) => setGroup("#scan-save", "format", v),
  destination: (v) => {
    if (!$("scan-dest") || (v !== "folder" && v !== "paperless")) return false;
    pickDest(v, false);
    return true;
  },
  folder: (v) => {
    const f = $("scan-folder");
    if (!f || ![...f.options].some((o) => o.value === v)) return false;
    f.value = v;
    return true;
  },
  title: (v) => {
    $("scan-title").value = v;
    return true;
  },
  document_type: (v) => {
    const select = $("paperless-type");
    if (!select) return false;
    const o = v ? typeOption(v) : null;
    select.value = o ? o.value : "";
    return !v || Boolean(o);
  },
  correspondent: (v) => {
    const input = $("paperless-correspondent");
    if (!input) return false;
    input.value = v;
    showNewMark();
    return true;
  },
};

// The print row's fields, as the row holds them in opts. A field the row has no
// control for reads null, so it is neither compared nor saved.
const printKeys = ["printer", "sides", "color", "quality", "paper", "copies", "hold"];
const printRead = {
  printer: () => opts.printer || null,
  sides: () => opts.sides || null,
  color: () => opts.color || null,
  quality: () => (offer.quality ? opts.quality : null),
  paper: () => (offer.paper ? opts.paper : null),
  copies: () => String(opts.copies),
  hold: () => String(opts.hold),
};

const scanPresets = {
  kind: "scan",
  slot: "scan-presets",
  select: "scan-preset",
  keys: presetKeys,
  read: presetRead,
  pickUrl: "/scan/preset",
  saveUrl: "/presets/scan/save",
  updateUrl: "/presets/scan/update",
  query: () => ({ session: scanSession, scanner: $("scan-scanner")?.value ?? "" }),
  ready: () => Boolean($("scan-preset-folders")),
  saveButton: () => scanButton("preset"),
  hold: showScanButtons,
  showSources: showScanSources,
  fill: fillScan,
  after: () => {
    showSaveLabel();
    showNewMark();
    showScanPath();
  },
};
const printPresets = {
  kind: "print",
  slot: "print-presets",
  select: "print-preset",
  keys: printKeys,
  read: printRead,
  pickUrl: "/print/preset",
  saveUrl: "/presets/print/save",
  updateUrl: "/presets/print/update",
  query: () => ({ printer: opts.printer }),
  ready: () => Boolean($("print-preset")),
  saveButton: () => document.querySelector('[data-print="preset"]'),
  hold: () => {
    const b = printPresets.saveButton();
    if (b) b.disabled = presetBusy;
  },
  showSources: showPrintSources,
  fill: fillPrint,
  after: () => {},
  // The queue the values are for, so the server checks paper and quality
  // against it.
  extra: (form) => {
    if (opts.printer) form.set("queue", opts.printer);
  },
};
const presetCtx = $("print-presets") ? printPresets : scanPresets;

const readPresetForm = () => Object.fromEntries(presetCtx.keys.map((k) => [k, presetCtx.read[k]()]));
const changedKeys = () => (presetValue ? presetCtx.keys.filter((k) => !same(presetCtx.read[k](), presetBase[k])) : []);

// refreshSources writes each source word beside its field, and takes it away
// from a field that no longer holds what the pick gave it.
const refreshSources = () => presetCtx.showSources();

function showScanSources() {
  for (const el of document.querySelectorAll(".src[data-from]")) {
    const k = el.dataset.from;
    el.textContent = presetSrc[k] && same(presetRead[k]?.(), presetBase[k]) ? presetSrc[k] : "";
  }
}

// The print row has no room beside each control, so one line names the fields
// that still hold what the preset gave.
function showPrintSources() {
  const el = $("print-src");
  if (!el) return;
  const kept = printKeys.filter((k) => presetSrc[k] && same(printRead[k](), presetBase[k]));
  el.textContent = kept.length ? `from the preset: ${kept.join(", ")}` : "";
}

function presetNotes(texts, cls = "") {
  const el = $("preset-notes");
  if (!el) return;
  el.replaceChildren(
    ...texts.map((t) => {
      const d = document.createElement("div");
      d.textContent = t;
      return d;
    }),
  );
  el.className = cls ? `scanmsg ${cls}` : "scanmsg";
  el.hidden = texts.length === 0;
}

// forgetPreset says that the form holds no preset any more: the source words
// go, and the notes unless keepNotes is set. The values stay.
function forgetPreset(keepNotes = false) {
  presetValue = "";
  presetPath = [];
  presetBase = {};
  presetSrc = {};
  refreshSources();
  if (!keepNotes) presetNotes([]);
}

// wantPreset sets the select, also for a list that is still to come.
function wantPreset(value) {
  presetWant = value;
  const select = $(presetCtx.select);
  if (select) select.value = value;
}

// holdForPreset starts or ends the time in which nothing may run.
function holdForPreset(on) {
  presetBusy = on;
  presetCtx.hold();
  if (!on) for (const done of presetWaiters.splice(0)) done();
}

// dropPreset goes back to "no preset": the person picked that, or the start
// form is loaded again by something else than a pick. A pick on its way is
// dropped with it.
function dropPreset() {
  presetAsked++;
  presetFailed = false;
  wantPreset("");
  forgetPreset();
  holdForPreset(false);
}

// refillPreset puts back what the pick gave for the fields that a save
// empties, so the next document of a pile goes out as the preset says.
function refillPreset() {
  for (const k of ["title", "document_type", "correspondent"]) if (presetSrc[k]) presetWrite[k](presetBase[k] ?? "");
  refreshSources();
}

// formReady waits for the scanner list and the form to settle, also when
// another request for either starts meanwhile, and says whether the form is
// there.
async function formReady() {
  for (;;) {
    const a = scanLoad;
    const b = scanFormLoad;
    await Promise.all([a, b]);
    if (a === scanLoad && b === scanFormLoad) break;
  }
  return Boolean(document.querySelector("#scan-form [data-group]"));
}

// loadPresets fetches the preset row, on opening the tab and after a save,
// and keeps the pick when that preset is still there.
async function loadPresets() {
  const slot = $(presetCtx.slot);
  if (!slot) return;
  const mine = ++presetListAsked;
  try {
    const res = await fetch(slot.dataset.src, { cache: "no-store" });
    const text = await res.text();
    if (mine !== presetListAsked) return;
    if (!res.ok) {
      say(text.trim() || `skrá answered ${res.status}.`, true);
      return;
    }
    slot.innerHTML = text;
  } catch (err) {
    if (mine === presetListAsked) say("Could not reach skrá. Is it still running?", true);
    return;
  }
  const select = $(presetCtx.select);
  if (!select) return;
  presetStamp = select.dataset.stamp ?? "";
  if (presetWant && [...select.options].some((o) => o.value === presetWant)) select.value = presetWant;
  else if (presetWant) {
    dropPreset();
    presetFailed = true; // it is gone, so a file that waited for it is not printed
  }
}

// pickPreset fills the form from the preset. Until that is done, has failed or
// a newer pick takes over, nothing runs with the form's values. saved says the
// preset was just saved from this form, so the title in it stays.
async function pickPreset(value, saved = false) {
  if (!value) {
    dropPreset();
    return;
  }
  const mine = ++presetAsked;
  presetWant = value;
  presetFailed = false;
  holdForPreset(true);
  try {
    await loadPreset(value, mine, saved);
  } finally {
    // After a newer pick the select and the buttons are that one's.
    if (mine === presetAsked) {
      presetFailed = presetValue !== value;
      if (presetFailed) {
        // The select goes back to the preset whose values are in the form. A
        // pick that was replaced halfway may have left values that belong to
        // none.
        if (!presetValue) forgetPreset(true);
        wantPreset(presetValue);
      }
      holdForPreset(false);
    }
  }
}

// loadPreset asks for the preset and fills it in. presetValue names the preset
// only when all of it is in the form; a pick that failed has said so.
async function loadPreset(value, mine, saved) {
  const c = presetCtx;
  const path = value.split(presetSep);
  const name = path[path.length - 1];
  const q = new URLSearchParams(c.query());
  for (const p of path) q.append("p", p);
  let ans;
  try {
    const res = await fetch(`${c.pickUrl}?${q}`, { cache: "no-store" });
    const text = await res.text();
    if (mine !== presetAsked) return;
    if (!res.ok) {
      presetNotes([text.trim() || `skrá answered ${res.status}.`], res.headers.get("X-Skra-Class") ?? "bad");
      return;
    }
    ans = JSON.parse(text);
  } catch (err) {
    if (mine === presetAsked) say("Could not reach skrá. Is it still running?", true);
    return;
  }
  const notes = saved ? [] : [...(ans.notes ?? [])]; // a form just saved has nothing to be told about itself
  if (!(await c.fill({ mine, fields: ans.fields ?? {}, notes, name, saved }))) return;
  presetValue = value;
  presetPath = path;
  presetStamp = ans.stamp || presetStamp;
  refreshSources();
  presetNotes(notes);
}

// filledPreset takes what a fill has put into the form as the preset's values,
// with the source words src, and shows both.
function filledPreset(src, notes) {
  presetSrc = src;
  presetBase = readPresetForm();
  refreshSources();
  presetNotes(notes);
  presetCtx.after();
}

// fillScan fills the start form and the save row, switching to the scanner the
// preset names first. It says whether the preset is in the form; it is not when
// a newer pick came meanwhile, or when there is no form, which it says itself.
async function fillScan({ mine, fields, notes, name, saved }) {
  // The form of the scanner the preset names, or of the one that is picked.
  let ready = await formReady();
  if (mine !== presetAsked) return false;
  const select = $("scan-scanner");
  const want = shownJob() ? null : fields.scanner?.value;
  if (want && select && select.value !== want && [...select.options].some((o) => o.value === want)) {
    const before = select.value;
    forgetPreset(); // the new form has its defaults, and nothing of an earlier pick
    select.value = want;
    loadScanForm();
    ready = await formReady();
    if (mine !== presetAsked) return false;
    if (!ready) {
      select.value = before;
      loadScanForm();
    }
  }
  if (!ready) {
    presetNotes(["The scanner gave no form, so the preset was not filled in. Pick it again when the scanner answers."], "need");
    return false;
  }

  // Fill without waiting for anything. From here on the form is no longer what
  // an earlier pick gave.
  forgetPreset();
  const tied = Boolean(shownJob());
  const src = {};
  const words = (f) => (f.own ? "own" : `from ${f.from}`);
  const listKeys = ["document_type", "correspondent"];
  if (want && select?.value === want) src.scanner = words(fields.scanner);
  for (const key of presetKeys) {
    const f = fields[key];
    if (!f || key === "scanner" || listKeys.includes(key) || (tied && key === "resolution")) continue;
    if (f.value !== null && presetWrite[key](f.value)) {
      src[key] = words(f);
      continue;
    }
    // The preset leaves the field to the form, or the page cannot show what it
    // asks for. Either way no value of an earlier pick stays.
    const v = presetDefault[key]?.();
    if (v === null || v === undefined) continue;
    presetWrite[key](v);
    if (f.value !== null) notes.push(`${name} asks for a ${key} that the form cannot show. The default is used.`);
  }
  // A title typed by hand stays; one that an earlier pick filled in is that
  // pick's, and would put this document under a wrong name.
  if (fields.title) presetTitle = fields.title.value ?? "";
  else if (!saved) {
    if (presetTitle && $("scan-title").value === presetTitle) $("scan-title").value = "";
    presetTitle = "";
  }

  // Type and correspondent need the lists. With the lists there they are
  // filled for a folder too: what an earlier pick left in them must not go
  // along with a later send.
  const fillLists = () => {
    const lists = paperlessLists();
    for (const key of listKeys) {
      const f = fields[key];
      if (!f) continue;
      const v = (lists && f.value) || "";
      if (key === "document_type" && v && !typeOption(v)) {
        presetWrite[key]("");
        notes.push(`${name} names the type "${v}", which Paperless does not have.`);
      } else if (presetWrite[key](v) && lists && f.value !== null) src[key] = words(f);
    }
  };
  const wait = scanDest === "paperless" && Boolean($("scan-dest")) && !paperlessLists();
  if (!wait) fillLists();
  filledPreset(src, notes);
  if (!wait) return true;

  // The lists can take a while, so everything else is in the form by now.
  await loadPaperless();
  if (mine !== presetAsked) return false;
  if (!paperlessLists()) notes.push("The Paperless lists did not load, so type and correspondent stay empty.");
  fillLists();
  for (const key of listKeys) presetBase[key] = presetRead[key]();
  return true;
}

// fillPrint switches the print row to the queue the preset names, then sets
// every field it has a value for; a field it leaves, or the queue does not
// list, goes back to the queue's default. The values live in opts, so the row
// redraws them from there whenever a printer switch or the event stream
// redraws it.
async function fillPrint({ fields, notes, name }) {
  const printers = parseList($("opts")?.dataset.printers);
  const src = {};
  const want = fields.printer?.value;
  if (want) {
    if (printers.some((p) => p.name === want)) {
      opts.printer = want;
      src.printer = "own";
    } else notes.push(`${name} names a printer that this page does not know yet. Reload the page.`);
  }
  const asked = {};
  for (const key of printKeys) {
    const f = fields[key];
    if (!f || key === "printer") continue;
    asked[key] = f.value;
    if (key === "copies") opts.copies = f.value ?? "1";
    else if (key === "hold") opts.hold = f.value === "true";
    else opts[key] = f.value ?? ""; // renderOpts takes the queue's default for ""
  }
  renderOpts();
  for (const [key, v] of Object.entries(asked)) {
    if (v === null) continue;
    if (String(opts[key]) === v) src[key] = "own";
    else notes.push(`${name} asks for ${key} ${v}, which the row cannot show. The default stays.`);
  }
  filledPreset(src, notes);
  return true;
}

// --- the save as preset panel ---
let presetBack = null; // where the focus goes when the panel closes
let presetReplace = false; // the name is taken and the person has been asked

const presetOpen = () => Boolean($("preset-panel")) && !$("preset-panel").hidden;

// showPresetPanel opens or closes the panel. The form behind it takes no click
// and no key meanwhile, so no pick can change what the panel saves.
function showPresetPanel(on) {
  const panel = $("preset-panel");
  panel.hidden = !on;
  for (const el of panel.parentElement.children) if (el !== panel) el.inert = on;
}

function presetPanelNote(text, cls = "") {
  setNote($("preset-note"), text, cls);
}

function presetSaveLabel() {
  $("preset-panel").querySelector('[data-preset="save"] span').textContent = presetReplace ? "replace" : "save as new";
}

// presetPanelEdited takes back the question about a taken name: a new name or
// folder is a new question.
function presetPanelEdited() {
  if (!presetReplace) return;
  presetReplace = false;
  presetSaveLabel();
  presetPanelNote("");
}

function openPresetPanel() {
  const panel = $("preset-panel");
  if (!panel) return;
  const c = presetCtx;
  const folders = $("scan-preset-folders");
  const select = $("preset-folder");
  select.replaceChildren(...[...(folders?.options ?? [])].map((o) => new Option(o.textContent, o.value)));
  const parent = presetPath.slice(0, -1).join(presetSep);
  if (presetValue && [...select.options].some((o) => o.value === parent)) select.value = parent;
  $("preset-name").value = "";
  $("preset-keep-title").checked = false;
  if (c.kind === "scan") $("preset-title-row").hidden = !$("scan-title").value;
  presetReplace = false;
  presetSaveLabel();
  const update = panel.querySelector('[data-preset="update"]');
  update.hidden = changedKeys().length === 0;
  update.textContent = `update "${presetPath[presetPath.length - 1] ?? ""}"`;
  panel.querySelector('[data-preset="save"]').disabled = !c.ready();
  presetPanelNote(c.ready() ? "" : $(c.slot)?.textContent.trim() || "The presets could not be read.", "need");
  presetBack = document.activeElement;
  showPresetPanel(true);
  $("preset-name").focus();
}

function closePresetPanel() {
  showPresetPanel(false);
  const target = presetBack?.isConnected ? presetBack : presetCtx.saveButton();
  target?.focus?.();
  presetBack = null;
}

// presetForm turns the form into what the server takes, for the given fields.
function presetForm(keys) {
  const form = new URLSearchParams();
  for (const k of keys) {
    const v = presetCtx.read[k]();
    if (v === null) continue;
    if (k === "source") {
      form.set("source", v === "Duplex" ? "Feeder" : v);
      form.set("duplex", String(v === "Duplex"));
    } else form.set(k, v);
  }
  form.set("stamp", presetStamp);
  presetCtx.extra?.(form);
  return form;
}

async function presetPanelAction(b) {
  const what = b.dataset.preset;
  if (what === "cancel") {
    closePresetPanel();
    return;
  }
  let url = presetCtx.saveUrl;
  let form;
  if (what === "update") {
    const keys = changedKeys();
    url = presetCtx.updateUrl;
    form = presetForm(keys);
    for (const p of presetPath) form.append("p", p);
    if (keys.includes("title")) form.set("keep_title", "true");
  } else {
    const keep = $("preset-keep-title").checked && !$("preset-title-row").hidden;
    form = presetForm(presetCtx.keys.filter((k) => k !== "title" || keep));
    for (const p of $("preset-folder").value ? $("preset-folder").value.split(presetSep) : []) form.append("p", p);
    form.set("name", $("preset-name").value);
    if (keep) form.set("keep_title", "true");
    if (presetReplace) form.set("replace", "true");
  }
  const buttons = [...$("preset-panel").querySelectorAll("button[data-preset]")];
  for (const x of buttons) x.disabled = true;
  const asked = presetAsked;
  try {
    const res = await post(url, form);
    const text = (await res.text()).trim();
    if (res.ok) {
      closePresetPanel();
      say(text || "Saved.");
      // The panel closes on Escape also while the answer is on its way; a pick
      // made since then stands.
      if (asked === presetAsked) {
        if (what === "update") {
          for (const k of changedKeys()) presetSrc[k] = "own";
          presetBase = readPresetForm();
          refreshSources();
        } else {
          // The form is the new preset now. Picking it gives each field the
          // right source word; the select follows with the new list. The
          // button that had the focus is off until then.
          pickPreset([...form.getAll("p"), form.get("name")].join(presetSep), true).then(() => {
            if (document.activeElement === document.body) presetCtx.saveButton()?.focus();
          });
        }
      }
      loadPresets();
      return;
    }
    if (res.status === 409 && res.headers.get("X-Skra-Ask") === "replace") {
      presetReplace = true;
      presetSaveLabel();
      presetPanelNote(text, "need");
      return;
    }
    presetPanelNote(text || `skrá answered ${res.status}.`, res.headers.get("X-Skra-Class") ?? "bad");
    if (res.status === 409) loadPresets(); // the file changed: take its new stamp
  } catch (err) {
    presetPanelNote("Could not reach skrá. Is it still running?", "bad");
  } finally {
    for (const x of buttons) x.disabled = x.dataset.preset === "save" && !presetCtx.ready();
  }
}

// The panel takes the keyboard: Escape closes it, Tab stays inside, Enter in
// the name saves. The viewer's keys check presetOpen and do nothing.
document.addEventListener("keydown", (e) => {
  if (!presetOpen()) return;
  const panel = $("preset-panel");
  if (e.key === "Escape") {
    e.preventDefault();
    closePresetPanel();
  } else if (e.key === "Enter" && e.target.id === "preset-name") {
    e.preventDefault();
    const save = panel.querySelector('[data-preset="save"]');
    if (!save.disabled) presetPanelAction(save);
  } else if (e.key === "Tab") {
    const items = [...panel.querySelectorAll("input, select, button")].filter((x) => !x.disabled && !x.closest("[hidden]"));
    if (!items.length) return;
    const at = items.indexOf(document.activeElement);
    if (at < 0 || (e.shiftKey && at === 0) || (!e.shiftKey && at === items.length - 1)) {
      e.preventDefault();
      items[e.shiftKey && at >= 0 ? items.length - 1 : 0].focus();
    }
  }
});

document.addEventListener("click", (e) => {
  const pick = e.target.closest("#scan-form [data-pick], #scan-save [data-pick]");
  if (pick) {
    for (const x of pick.parentElement.children) {
      x.classList.toggle("on", x === pick);
      x.setAttribute("aria-pressed", String(x === pick));
    }
    if (pick.closest("#scan-dest")) pickDest(pick.dataset.pick);
    else if (pick.closest("#scan-save")) showScanPath();
    refreshSources();
    return;
  }
  const pb = e.target.closest("#preset-panel button[data-preset]");
  if (pb) {
    presetPanelAction(pb);
    return;
  }
  const b = e.target.closest("button[data-scan]");
  if (!b) return;
  const act = b.dataset.scan;
  if (act === "start") startScan(b);
  else if (act === "more") startScan(scanButton("start"));
  else if (act === "stop" && scanSession) send(`/scan/${encodeURIComponent(scanSession)}/stop`, undefined, b);
  else if (act === "find") {
    dropPreset(); // the form comes back with its defaults
    loadScanners();
  } else if (act === "view") openViewer(Number(b.dataset.n));
  else if (act === "rotate" || act === "drop") editPage(b);
  else if (act === "save") saveScan(b);
  else if (act === "discard") discardScan(b);
  else if (act === "continue") continueScan(b);
  else if (act === "preset") openPresetPanel();
});
document.addEventListener("click", (e) => {
  if (e.target.closest('button[data-print="preset"]')) openPresetPanel();
});
document.addEventListener("change", (e) => {
  if (e.target.id === presetCtx.select) {
    pickPreset(e.target.value);
    return;
  }
  if (e.target.closest("#preset-panel")) presetPanelEdited();
  if (e.target.id === "scan-scanner") {
    dropPreset();
    loadScanForm();
  }
  if (e.target.id === "scan-folder") {
    remember("skra.scan.folder", e.target.value);
    showScanPath();
  }
  refreshSources();
});
document.addEventListener("input", (e) => {
  if (e.target.closest("#preset-panel")) presetPanelEdited();
  if (e.target.id === "scan-title") showScanPath();
  if (e.target.id === "paperless-correspondent") showNewMark();
  refreshSources();
});
document.addEventListener("keydown", (e) => {
  if (e.target.id === "scan-title" && e.key === "Enter" && !scanButton("save").disabled) saveScan(scanButton("save"));
});
if ($("scan-scanners")) loadScanners();
if ($(presetCtx.slot)) loadPresets();

// --- the Settings tab ---
// Each part's tree is a fragment from the server. The script folds the
// folders, opens the edit panel under a row and posts what was touched; the
// server decides what a value comes to and what is refused. Names reach the
// page only through the server's escaped HTML or textContent.
const settingsFoldedKey = "skra.settings.folded";
const settingsAsked = {};

const foldButton = (row) => row.querySelector('[data-act="fold"]');
const foldKey = (row) => `${row.closest(".ptable").dataset.tree}:${row.dataset.p}`;

function setFold(btn, open) {
  btn.setAttribute("aria-expanded", String(open));
  btn.textContent = open ? "▾" : "▸";
}

// foldRows hides the rows below a folded folder.
function foldRows(table) {
  const rows = [...table.querySelectorAll(".prow")];
  const byPath = new Map(rows.map((r) => [r.dataset.p, r]));
  for (const row of rows) {
    let hide = false;
    for (let up = byPath.get(row.dataset.in); up && !hide; up = byPath.get(up.dataset.in)) {
      hide = foldButton(up)?.getAttribute("aria-expanded") === "false";
    }
    row.hidden = hide;
  }
}

// restoreFolds folds the folders that localStorage names. It keeps the folded
// ones and not the open ones, so that a new folder is open.
function restoreFolds(table) {
  let folded = [];
  try {
    const list = JSON.parse(remembered(settingsFoldedKey) ?? "null");
    if (Array.isArray(list)) folded = list;
  } catch (err) {}
  for (const row of table.querySelectorAll('.prow[data-folder="true"]')) {
    const btn = foldButton(row);
    if (btn) setFold(btn, !folded.includes(foldKey(row)));
  }
  foldRows(table);
}

function saveFolds() {
  const folded = [];
  for (const row of document.querySelectorAll('#settings-presets .prow[data-folder="true"]')) {
    if (foldButton(row)?.getAttribute("aria-expanded") === "false") folded.push(foldKey(row));
  }
  remember(settingsFoldedKey, JSON.stringify(folded));
}

async function loadTree(slot) {
  const mine = (settingsAsked[slot.id] = (settingsAsked[slot.id] ?? 0) + 1);
  try {
    const res = await fetch(slot.dataset.src, { cache: "no-store" });
    const text = await res.text();
    if (mine !== settingsAsked[slot.id]) return;
    if (!res.ok) {
      slot.textContent = text.trim() || `skrá answered ${res.status}.`;
      return;
    }
    // The panel for a new entry stays, with what was typed into it.
    const adding = slot.querySelector("#settings-new");
    const focus = adding?.contains(document.activeElement) ? document.activeElement : null;
    slot.innerHTML = text;
    if (adding) slot.querySelector(".phead")?.after(adding);
    focus?.focus();
  } catch (err) {
    if (mine === settingsAsked[slot.id]) slot.textContent = "Could not reach skrá. Is it still running?";
    return;
  }
  const table = slot.querySelector(".ptable");
  if (table) restoreFolds(table);
}

// loadTrees reloads both parts after a write: they are one file, so a change
// in one gives the other a new stamp too.
const loadTrees = () => Promise.all([...document.querySelectorAll(".ptree[data-src]")].map(loadTree));

const treeRow = (tree, p) => [...$(`settings-${tree}`).querySelectorAll(".prow")].find((r) => r.dataset.p === p);

// --- the edit panel ---

function closeEdit(focusBack = false) {
  const panel = $("preset-edit");
  if (!panel) return;
  const row = panel.previousElementSibling;
  panel.remove();
  row?.classList.remove("editing");
  if (focusBack) row?.querySelector('[data-act="edit"]')?.focus();
}

const editMode = (r) => r.querySelector('[data-mode="set"]').getAttribute("aria-pressed") === "true";

function syncEditRow(r) {
  const set = editMode(r);
  for (const b of r.querySelectorAll("[data-mode]")) {
    b.classList.toggle("on", (b.dataset.mode === "set") === set);
  }
  r.querySelector("[data-val]").disabled = !set;
}

function editNote(text, cls = "") {
  const el = $("pedit-note");
  if (el) setNote(el, text, cls);
}

async function openEdit(row) {
  closeEdit();
  closeAct();
  const q = new URLSearchParams({ t: row.closest(".ptable").dataset.tree });
  for (const p of JSON.parse(row.dataset.p)) q.append("p", p);
  let res, text;
  try {
    res = await fetch(`/settings/presets/edit?${q}`, { cache: "no-store" });
    text = (await res.text()).trim();
  } catch (err) {
    say("Could not reach skrá. Is it still running?", true);
    return;
  }
  if (!res.ok) {
    say(text || `skrá answered ${res.status}.`, true);
    return;
  }
  const holder = document.createElement("div");
  holder.innerHTML = text;
  const panel = holder.firstElementChild;
  if (!panel) return;
  closeEdit();
  row.after(panel);
  row.classList.add("editing");
  for (const r of panel.querySelectorAll(".frow[data-key]")) syncEditRow(r);
  panel.querySelector("button")?.focus();
  panel.scrollIntoView?.({ block: "nearest" });
}

// reopenEdit draws the tree again and, when the entry is still in it, its
// panel, so every row shows where its value comes from now.
async function reopenEdit(tree, p, text, cls) {
  await loadTrees();
  const row = treeRow(tree, p);
  if (row) {
    await openEdit(row);
    if (text) editNote(text, cls);
  } else if (text) say(text, true);
}

async function saveEdit() {
  const panel = $("preset-edit");
  if (!panel) return;
  const form = new URLSearchParams({ t: panel.dataset.t, stamp: panel.dataset.stamp });
  for (const p of JSON.parse(panel.dataset.p)) form.append("p", p);
  let touched = 0;
  for (const r of panel.querySelectorAll('.frow[data-touched="1"]')) {
    touched++;
    if (editMode(r)) form.append(`set.${r.dataset.key}`, r.querySelector("[data-val]").value);
    else form.append("inherit", r.dataset.key);
  }
  if (!touched) {
    editNote("Nothing was changed.");
    return;
  }
  const buttons = [...panel.querySelectorAll("button[data-pedit]")];
  const off = buttons.filter((x) => x.disabled); // save is off in a read-only file
  for (const x of buttons) x.disabled = true;
  const tree = panel.dataset.t;
  const path = panel.dataset.p;
  try {
    const res = await post("/settings/presets/set", form);
    const text = (await res.text()).trim() || `skrá answered ${res.status}.`;
    if (res.ok) {
      say(text);
      await reopenEdit(tree, path, "", "");
      return;
    }
    if (res.status === 409 || res.status === 404) {
      // The file changed, or the entry is gone: show what it is now.
      await reopenEdit(tree, path, text, res.headers.get("X-Skra-Class") ?? "need");
      return;
    }
    editNote(text, res.headers.get("X-Skra-Class") ?? "bad");
  } catch (err) {
    editNote("Could not reach skrá. Is it still running?", "bad");
  } finally {
    for (const x of buttons) x.disabled = off.includes(x);
  }
}

// --- adding a preset or a folder ---

function closeNew(focusBack = false) {
  const panel = $("settings-new");
  if (!panel) return;
  const slot = $(panel.dataset.slot);
  const opener = panel.dataset.opener;
  panel.remove();
  if (focusBack) slot?.querySelector(`[data-act="${opener}"]`)?.focus();
}

// mk makes an element with a class and a text; the text is never HTML.
function mk(tag, cls = "", text = "") {
  const el = document.createElement(tag);
  if (cls) el.className = cls;
  if (text) el.textContent = text;
  return el;
}

// labelled puts a field into a row with its label, as in the edit panel.
function labelled(text, field) {
  const row = mk("div", "frow");
  const label = mk("label", "k", text);
  label.htmlFor = field.id;
  row.append(label, field);
  return row;
}

// folderOptions lists the top of a tree and its folders as options, indented
// by depth. Those at or below skip, a path, are left out.
function folderOptions(table, skip = null) {
  const out = [new Option(table.dataset.tree, "[]")];
  for (const row of table.querySelectorAll('.prow[data-folder="true"]')) {
    const path = rowPath(row);
    if (skip && sameJson(path.slice(0, skip.length), skip)) continue;
    out.push(new Option("\u00a0\u00a0".repeat(path.length - 1) + row.dataset.name, row.dataset.p));
  }
  return out;
}

function openNew(btn) {
  const slot = btn.closest(".ptree");
  const table = slot.querySelector(".ptable");
  const folder = btn.dataset.act === "new-folder";
  closeNew();
  closeEdit();
  closeAct();
  const panel = document.createElement("div");
  panel.className = "panel pnew";
  panel.id = "settings-new";
  panel.dataset.slot = slot.id;
  panel.dataset.opener = btn.dataset.act;
  panel.dataset.folder = String(folder);
  const title = document.createElement("h3");
  title.textContent = folder ? "New folder" : "New preset";
  const name = document.createElement("input");
  name.className = "f";
  name.type = "text";
  name.id = "pnew-name";
  name.maxLength = 100;
  name.autocomplete = "off";
  name.spellcheck = false;
  const where = mk("select", "f");
  where.id = "pnew-in";
  where.append(...folderOptions(table));
  const whereRow = labelled("in", where);
  whereRow.hidden = where.hidden = slot.dataset.tree === "print";
  const note = document.createElement("div");
  note.className = "scanmsg";
  note.id = "pnew-note";
  note.hidden = true;
  const row = document.createElement("div");
  row.className = "row";
  const cancel = document.createElement("button");
  cancel.type = "button";
  cancel.className = "btn";
  cancel.dataset.pnew = "cancel";
  cancel.textContent = "cancel";
  const add = document.createElement("button");
  add.type = "button";
  add.className = "btn go";
  add.dataset.pnew = "add";
  add.textContent = "add";
  row.append(cancel, add);
  panel.append(title, labelled("name", name), whereRow, note, row);
  slot.querySelector(".phead").after(panel);
  name.focus();
}

async function addNew() {
  const panel = $("settings-new");
  if (!panel) return;
  if (panel.dataset.import === "true") return addImport();
  const slot = $(panel.dataset.slot);
  const table = slot.querySelector(".ptable");
  const note = $("pnew-note");
  const form = new URLSearchParams({ t: slot.dataset.tree, name: $("pnew-name").value, stamp: table?.dataset.stamp ?? "" });
  if (!$("pnew-in").hidden) for (const p of JSON.parse($("pnew-in").value)) form.append("p", p);
  if (panel.dataset.folder === "true") form.set("folder", "true");
  const buttons = [...panel.querySelectorAll("button")];
  for (const x of buttons) x.disabled = true;
  try {
    const res = await post("/settings/presets/new", form);
    const text = (await res.text()).trim() || `skrá answered ${res.status}.`;
    if (res.ok) {
      closeNew();
      say(text);
      await loadTrees();
      return;
    }
    note.textContent = text;
    note.className = `scanmsg ${res.headers.get("X-Skra-Class") ?? "bad"}`;
    note.hidden = false;
    if (res.status === 409) loadTrees(); // take the file's new stamp
  } catch (err) {
    note.textContent = "Could not reach skrá. Is it still running?";
    note.className = "scanmsg bad";
    note.hidden = false;
  } finally {
    for (const x of buttons) x.disabled = false;
  }
}

// --- rename, move, duplicate, delete and export ---
// The actions of a row sit behind its "more" button, in a panel under the
// row. What each one does, and what it refuses, is the server's to say; the
// panel posts the stamp of the tree it was opened from, or, for a move, the
// one of the list of changes it showed.
const rowPath = (row) => JSON.parse(row.dataset.p);
const sameJson = (a, b) => JSON.stringify(a) === JSON.stringify(b);
const rowAt = (tree, path) => [...$(`settings-${tree}`).querySelectorAll(".prow")].find((r) => sameJson(rowPath(r), path));
const actNote = (text, cls = "") => {
  const el = $("act-note");
  if (el) setNote(el, text, cls);
};
let actAsked = 0; // the newest question of the move list; an older answer is dropped

// visibleRow finds the row of a path, or the nearest folder above it that is
// shown, so that the focus has somewhere to go when a folder is folded.
function visibleRow(tree, path) {
  for (let p = path; p.length; p = p.slice(0, -1)) {
    const row = rowAt(tree, p);
    if (row && !row.hidden) return row;
  }
  return null;
}

function focusRow(tree, path) {
  const row = visibleRow(tree, path);
  const btn = row?.querySelector('[data-act="more"]') ?? row?.querySelector("button");
  (btn ?? $(`settings-${tree}`)?.querySelector('[data-act^="new-"]'))?.focus();
}

// neighbour is the path of the row to focus when this one goes: the next row
// that is not inside it, else the one before.
function neighbour(row) {
  const mine = rowPath(row);
  const rows = [...row.closest(".ptable").querySelectorAll(".prow")].filter((r) => !r.hidden);
  const i = rows.indexOf(row);
  const inside = (r) => rowPath(r).length > mine.length && sameJson(rowPath(r).slice(0, mine.length), mine);
  const next = rows.slice(i + 1).find((r) => !inside(r));
  return rowPath(next ?? rows[i - 1] ?? row);
}

function closeAct(focusBack = false) {
  actAsked++;
  const panel = $("settings-act");
  if (!panel) return;
  const row = panel.previousElementSibling;
  panel.remove();
  row?.classList.remove("editing");
  const more = row?.querySelector('[data-act="more"]');
  more?.setAttribute("aria-expanded", "false");
  if (focusBack) more?.focus();
}

function openAct(row, kind = "") {
  closeEdit();
  closeAct();
  const table = row.closest(".ptable");
  const tree = table.dataset.tree;
  const folder = row.dataset.folder === "true";
  const readonly = table.dataset.readonly === "true";
  const panel = mk("div", "panel pnew");
  panel.id = "settings-act";
  panel.dataset.tree = tree;
  panel.dataset.p = row.dataset.p;
  const title = mk("h3", "", row.dataset.name);
  title.append(mk("span", "", folder ? "folder" : `${tree} preset`));
  const group = mk("div", "seg");
  group.setAttribute("role", "group");
  group.setAttribute("aria-label", "Actions");
  const can = {
    rename: !readonly,
    move: !readonly && tree === "scan",
    duplicate: !readonly,
    export: !folder,
    delete: !readonly,
  };
  for (const [what, ok] of Object.entries(can)) {
    if (!ok) continue;
    const b = mk("button", "", what);
    b.type = "button";
    b.dataset.do = what;
    b.setAttribute("aria-pressed", "false");
    group.append(b);
  }
  const body = mk("div");
  body.id = "act-body";
  const note = mk("div", "scanmsg");
  note.id = "act-note";
  note.hidden = true;
  const close = mk("button", "btn", "close");
  close.type = "button";
  close.dataset.do = "close";
  const go = mk("button", "btn go");
  go.type = "button";
  go.id = "act-go";
  go.dataset.do = "go";
  go.hidden = true;
  const bar = mk("div", "row");
  bar.append(close, go);
  panel.append(title, group, body, note, bar);
  row.after(panel);
  row.classList.add("editing");
  row.querySelector('[data-act="more"]')?.setAttribute("aria-expanded", "true");
  if (["rename", "move", "duplicate"].includes(kind) && can[kind]) showAct(kind);
  else group.querySelector("button")?.focus();
  panel.scrollIntoView?.({ block: "nearest" });
}

// showAct draws the form of one action in the open panel.
function showAct(kind) {
  const panel = $("settings-act");
  if (!panel) return;
  actAsked++;
  const row = panel.previousElementSibling;
  const table = row.closest(".ptable");
  const folder = row.dataset.folder === "true";
  panel.dataset.kind = kind;
  for (const b of panel.querySelectorAll(".seg [data-do]")) {
    const on = b.dataset.do === kind;
    b.classList.toggle("on", on);
    b.setAttribute("aria-pressed", String(on));
  }
  const body = $("act-body");
  const go = $("act-go");
  body.replaceChildren();
  actNote("");
  go.hidden = false;
  go.disabled = false;
  delete go.dataset.stamp;
  const nameField = (value) => {
    const f = mk("input", "f");
    f.type = "text";
    f.id = "act-name";
    f.maxLength = 100;
    f.autocomplete = "off";
    f.spellcheck = false;
    f.value = value;
    return f;
  };
  let first;
  if (kind === "rename") {
    first = nameField(row.dataset.name);
    body.append(labelled("new name", first));
    go.textContent = "rename";
  } else if (kind === "move") {
    first = mk("select", "f");
    first.id = "act-to";
    const ask = new Option("pick a folder", "", true, true);
    ask.disabled = true;
    first.append(ask, ...folderOptions(table, folder ? rowPath(row) : null));
    first.onchange = previewMove;
    const preview = mk("div");
    preview.id = "act-preview";
    body.append(labelled("into", first), preview);
    go.textContent = "move"; // without a folder, actGo asks for one
  } else if (kind === "duplicate") {
    first = nameField([...`${row.dataset.name} copy`].slice(0, 100).join(""));
    const to = mk("select", "f");
    to.id = "act-to";
    to.append(...folderOptions(table));
    to.value = row.dataset.in;
    to.onchange = () => actNote("");
    const where = labelled("into", to);
    where.hidden = table.dataset.tree === "print";
    body.append(labelled("name of the copy", first), where);
    go.textContent = "copy";
  }
  first?.focus();
  if (first?.select) first.select();
}

// previewMove asks the server what the move would change and shows it above
// the button that moves. Picking another folder asks again; an answer that is
// not for the newest pick is dropped.
async function previewMove() {
  const panel = $("settings-act");
  const to = $("act-to");
  const go = $("act-go");
  const box = $("act-preview");
  if (!panel || !to || !go || !box) return;
  go.disabled = true;
  delete go.dataset.stamp;
  actNote("");
  const mine = ++actAsked;
  box.replaceChildren(mk("span", "wait", "looking at what changes"));
  const q = new URLSearchParams({ t: panel.dataset.tree, to: to.value });
  for (const p of JSON.parse(panel.dataset.p)) q.append("p", p);
  const shown = (text, cls) => box.replaceChildren(mk("div", cls ? `scanmsg ${cls}` : "scanmsg", text));
  try {
    const res = await fetch(`/settings/presets/move?${q}`, { cache: "no-store" });
    const text = (await res.text()).trim();
    if (mine !== actAsked) return;
    if (!res.ok) {
      shown(text || `skrá answered ${res.status}.`, res.headers.get("X-Skra-Class") ?? "bad");
      return;
    }
    box.innerHTML = text;
    const info = box.querySelector(".pmove");
    if (info && info.dataset.same !== "true") {
      go.dataset.stamp = info.dataset.stamp;
      go.disabled = false;
    }
  } catch (err) {
    if (mine === actAsked) shown("Could not reach skrá. Is it still running?", "bad");
  }
}

function actClick(b) {
  const panel = $("settings-act");
  const row = panel?.previousElementSibling;
  if (!row) return;
  const what = b.dataset.do;
  if (what === "close") closeAct(true);
  else if (what === "go") actGo();
  else if (what === "delete") askDelete(row);
  else if (what === "export") exportRow(row);
  else showAct(what);
}

// actGo posts the form of the open action.
async function actGo() {
  const panel = $("settings-act");
  const go = $("act-go");
  if (!panel || !go || go.disabled) return;
  const row = panel.previousElementSibling;
  const tree = panel.dataset.tree;
  const path = rowPath(row);
  const kind = panel.dataset.kind;
  if ((kind === "move" || kind === "duplicate") && !$("act-to").value) {
    actNote("Pick a folder first.", "need");
    $("act-to").focus();
    return;
  }
  const form = new URLSearchParams({ t: tree, stamp: row.closest(".ptable").dataset.stamp });
  for (const p of path) form.append("p", p);
  let after;
  if (kind === "rename") {
    const name = $("act-name").value;
    form.set("name", name);
    after = [...path.slice(0, -1), name];
  } else if (kind === "move") {
    form.set("to", $("act-to").value);
    form.set("stamp", go.dataset.stamp ?? form.get("stamp"));
    after = [...JSON.parse($("act-to").value), path.at(-1)];
  } else if (kind === "duplicate") {
    const name = $("act-name").value;
    form.set("name", name);
    form.set("to", $("act-to").value);
    after = [...JSON.parse($("act-to").value), name];
  } else return;
  await actPost(`/settings/presets/${kind}`, form, after);
}

// actPost sends one action of the open panel. When it worked the tree is
// drawn again and the focus goes to the row it names. When the file changed,
// or the entry is gone, the tree is drawn again and the panel opens again on
// the new tree, with the answer and what was typed.
async function actPost(url, form, after) {
  const panel = $("settings-act");
  if (!panel) return;
  const tree = panel.dataset.tree;
  const path = JSON.parse(panel.dataset.p);
  const kind = panel.dataset.kind;
  const typed = { name: $("act-name")?.value, to: $("act-to")?.value };
  const buttons = [...panel.querySelectorAll("button")];
  const off = buttons.filter((x) => x.disabled);
  for (const x of buttons) x.disabled = true;
  try {
    const res = await post(url, form);
    const text = (await res.text()).trim() || `skrá answered ${res.status}.`;
    const cls = res.headers.get("X-Skra-Class") ?? "bad";
    if (res.ok) {
      closeAct();
      say(text);
      await loadTrees();
      focusRow(tree, after);
      return;
    }
    if (res.status === 409 || res.status === 404) {
      await loadTrees();
      const row = rowAt(tree, path);
      if (!row) {
        say(text, true);
        focusRow(tree, path);
        return;
      }
      openAct(row, kind);
      if ($("act-name") && typed.name !== undefined) $("act-name").value = typed.name;
      if ($("act-to") && typed.to) {
        $("act-to").value = typed.to;
        // A folder that is gone by now leaves the select without one.
        if (kind === "move" && $("act-to").value) await previewMove();
      }
      actNote(text, cls);
      return;
    }
    actNote(text, cls);
  } catch (err) {
    actNote("Could not reach skrá. Is it still running?", "bad");
  } finally {
    for (const x of buttons) if (x.isConnected) x.disabled = off.includes(x);
  }
}

// askDelete names what goes, with the counts the server put on a folder's
// row, and deletes after a yes.
async function askDelete(row) {
  const name = row.dataset.name;
  const goes = row.dataset.goes ?? "";
  let text;
  if (row.dataset.folder !== "true") {
    text = `The preset "${name}" is deleted for good. Export it first if you want to keep a copy.`;
  } else if (goes) {
    text = `The folder "${name}" is deleted for good, with ${goes} in it. Export a preset first if you want to keep a copy.`;
  } else {
    text = `The empty folder "${name}" is deleted for good.`;
  }
  const yes = await confirmBox(`Delete "${name}"?`, text, "delete", "keep", null);
  if (!yes || !$("settings-act")) return;
  $("settings-act").dataset.kind = ""; // a stale answer reopens the actions, not a form
  const form = new URLSearchParams({ t: row.closest(".ptable").dataset.tree, stamp: row.closest(".ptable").dataset.stamp });
  for (const p of rowPath(row)) form.append("p", p);
  await actPost("/settings/presets/delete", form, neighbour(row));
}

// exportRow fetches the preset and hands it to the browser as a download, so
// that a refusal is shown in the footer and not as a page of its own.
async function exportRow(row) {
  const tree = row.closest(".ptable").dataset.tree;
  const q = new URLSearchParams({ t: tree });
  for (const p of rowPath(row)) q.append("p", p);
  let res;
  try {
    res = await fetch(`/settings/presets/export?${q}`, { cache: "no-store" });
    if (!res.ok) {
      say((await res.text()).trim() || `skrá answered ${res.status}.`, true);
      return;
    }
    const url = URL.createObjectURL(await res.blob());
    const a = mk("a");
    a.href = url;
    a.download = `${row.dataset.name}.json`;
    document.body.append(a);
    a.click();
    a.remove();
    setTimeout(() => URL.revokeObjectURL(url), 10000);
  } catch (err) {
    say("Could not reach skrá. Is it still running?", true);
    return;
  }
  say(`Exported "${row.dataset.name}".`);
  closeAct(true);
}

// --- importing a preset ---

function openImport(btn) {
  const slot = btn.closest(".ptree");
  const table = slot.querySelector(".ptable");
  closeNew();
  closeEdit();
  closeAct();
  const panel = mk("div", "panel pnew");
  panel.id = "settings-new";
  panel.dataset.slot = slot.id;
  panel.dataset.opener = btn.dataset.act;
  panel.dataset.import = "true";
  const title = mk("h3", "", "Import a preset");
  title.append(mk("span", "", "pick a file or drop it here"));
  const file = mk("input", "f");
  file.type = "file";
  file.id = "pnew-file";
  file.accept = ".json,application/json";
  const name = mk("input", "f");
  name.type = "text";
  name.id = "pnew-name";
  name.maxLength = 100;
  name.autocomplete = "off";
  name.spellcheck = false;
  name.placeholder = "the file's name";
  const where = mk("select", "f");
  where.id = "pnew-in";
  where.append(...folderOptions(table));
  const whereRow = labelled("in", where);
  whereRow.hidden = where.hidden = slot.dataset.tree === "print";
  const note = mk("div", "scanmsg");
  note.id = "pnew-note";
  note.hidden = true;
  const cancel = mk("button", "btn", "cancel");
  cancel.type = "button";
  cancel.dataset.pnew = "cancel";
  const add = mk("button", "btn go", "import");
  add.type = "button";
  add.dataset.pnew = "add";
  const row = mk("div", "row");
  row.append(cancel, add);
  panel.append(title, labelled("file", file), labelled("name", name), whereRow, note, row);
  // A new pick, name or folder is a new question: the replace asked for is off.
  const reset = () => {
    delete panel.dataset.replace;
    add.textContent = "import";
  };
  file.addEventListener("change", () => {
    reset();
    const picked = file.files[0];
    name.placeholder = picked ? picked.name.replace(/\.json$/i, "") : "the file's name";
  });
  name.addEventListener("input", reset);
  where.addEventListener("change", reset);
  panel.addEventListener("dragover", (e) => e.preventDefault());
  panel.addEventListener("drop", (e) => {
    e.preventDefault();
    if (!e.dataTransfer?.files?.length) return;
    file.files = e.dataTransfer.files;
    file.dispatchEvent(new Event("change"));
  });
  slot.querySelector(".phead").after(panel);
  file.focus();
}

async function addImport() {
  const panel = $("settings-new");
  if (!panel) return;
  const slot = $(panel.dataset.slot);
  const table = slot.querySelector(".ptable");
  const note = $("pnew-note");
  const show = (text, cls) => {
    note.textContent = text;
    note.className = `scanmsg ${cls}`;
    note.hidden = false;
  };
  const file = $("pnew-file").files[0];
  if (!file) {
    show("Pick a file to import.", "need");
    return;
  }
  const form = new FormData();
  form.set("t", slot.dataset.tree);
  form.set("stamp", table?.dataset.stamp ?? "");
  if ($("pnew-name").value) form.set("name", $("pnew-name").value);
  const folder = $("pnew-in").hidden ? [] : JSON.parse($("pnew-in").value);
  for (const p of folder) form.append("p", p);
  if (panel.dataset.replace === "true") form.set("replace", "true");
  form.set("file", file, file.name);
  const buttons = [...panel.querySelectorAll("button")];
  for (const x of buttons) x.disabled = true;
  try {
    const res = await post("/settings/presets/import", form);
    const text = (await res.text()).trim() || `skrá answered ${res.status}.`;
    if (res.ok) {
      const name = decodeURIComponent(res.headers.get("X-Skra-Name") ?? "");
      closeNew();
      say(text);
      await loadTrees();
      focusRow(slot.dataset.tree, [...folder, name]);
      return;
    }
    if (res.status === 409 && res.headers.get("X-Skra-Ask") === "replace") {
      panel.dataset.replace = "true";
      buttons.find((x) => x.dataset.pnew === "add").textContent = "replace";
      show(text, "need");
      return;
    }
    show(text, res.headers.get("X-Skra-Class") ?? "bad");
    if (res.status === 409) loadTrees(); // take the file's new stamp
  } catch (err) {
    show("Could not reach skrá. Is it still running?", "bad");
  } finally {
    for (const x of buttons) x.disabled = false;
  }
}

document.addEventListener("click", (e) => {
  const mode = e.target.closest("#preset-edit [data-mode]");
  if (mode) {
    const r = mode.closest(".frow");
    for (const b of r.querySelectorAll("[data-mode]")) b.setAttribute("aria-pressed", String(b === mode));
    r.dataset.touched = "1";
    syncEditRow(r);
    if (editMode(r)) r.querySelector("[data-val]").focus();
    return;
  }
  const pedit = e.target.closest("#preset-edit [data-pedit]");
  if (pedit) {
    if (pedit.dataset.pedit === "save") saveEdit();
    else closeEdit(true);
    return;
  }
  const pnew = e.target.closest("#settings-new [data-pnew]");
  if (pnew) {
    if (pnew.dataset.pnew === "add") addNew();
    else closeNew(true);
    return;
  }
  const act = e.target.closest("#settings-act [data-do]");
  if (act) {
    actClick(act);
    return;
  }
  const b = e.target.closest("#settings-presets button[data-act]");
  if (!b) return;
  const row = b.closest(".prow");
  if (b.dataset.act === "fold" && row) {
    setFold(b, b.getAttribute("aria-expanded") !== "true");
    foldRows(row.closest(".ptable"));
    saveFolds();
  } else if (b.dataset.act === "edit" && row) {
    if (row.nextElementSibling?.id === "preset-edit") closeEdit(true);
    else openEdit(row);
  } else if (b.dataset.act === "more" && row) {
    if (row.nextElementSibling?.id === "settings-act") closeAct(true);
    else openAct(row);
  } else if (b.dataset.act === "import") openImport(b);
  else if (b.dataset.act.startsWith("new-")) openNew(b);
});
const touchEdit = (e) => {
  const r = e.target.closest("#preset-edit .frow[data-key]");
  if (r && e.target.matches("[data-val]")) r.dataset.touched = "1";
};
document.addEventListener("input", touchEdit);
document.addEventListener("change", touchEdit);
document.addEventListener("keydown", (e) => {
  if (e.target.closest?.("#preset-edit")) {
    if (e.key === "Escape") {
      e.preventDefault();
      closeEdit(true);
    } else if (e.key === "Enter" && e.target.matches("input")) {
      e.preventDefault();
      saveEdit();
    }
  } else if (e.target.closest?.("#settings-act")) {
    if (e.key === "Escape") {
      e.preventDefault();
      closeAct(true);
    } else if (e.key === "Enter" && e.target.matches("input") && !$("act-go")?.disabled) {
      e.preventDefault();
      actGo();
    }
  } else if (e.target.closest?.("#settings-new")) {
    if (e.key === "Escape") {
      e.preventDefault();
      closeNew(true);
    } else if (e.key === "Enter" && e.target.matches("input")) {
      e.preventDefault();
      addNew();
    }
  }
});
loadTrees();

// --- clock ---
// A browser timer at minute resolution; the service itself never ticks.
let clockTimer = null;

function showClock() {
  const el = document.getElementById("clock");
  if (el) {
    const now = new Date();
    const two = (n) => String(n).padStart(2, "0");
    el.textContent = `${now.toLocaleString("en-GB", { weekday: "short" })} ` +
      `${now.getFullYear()}-${two(now.getMonth() + 1)}-${two(now.getDate())} ${two(now.getHours())}:${two(now.getMinutes())}`;
  }
  clockTimer = setTimeout(showClock, 60000 - (Date.now() % 60000) + 50);
}

// --- visibility ---
// A hidden tab holds no connection, so the service stops polling for it.
function watch() {
  clearTimeout(clockTimer);
  if (document.hidden) {
    disconnect();
  } else {
    showClock();
    connect();
  }
}
document.addEventListener("visibilitychange", watch);
readServerMsg();
renderOpts();
watch();
