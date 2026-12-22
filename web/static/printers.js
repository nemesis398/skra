// SPDX-License-Identifier: AGPL-3.0-or-later
"use strict";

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
    // A size typed but not added yet stays when its own queue loads again.
    const typed = panelFor === name ? $("size-form") : null;
    panel.innerHTML = text;
    if (typed) $("size-form")?.replaceWith(typed);
    panelFor = name;
    markSelected();
  } catch (err) {
    if (mine === panelAsked) say("Could not reach skrá. Is it still running?", true);
  }
}

// reloadSizes shows what a change of the paper sizes did: their list and the
// default papers. Everything else in the panel may hold what was typed and not
// saved, so it stays, and so does a default paper picked but not saved.
async function reloadSizes(name) {
  const mine = ++panelAsked;
  try {
    const res = await fetch(`/printers/${encodeURIComponent(name)}/settings`, { cache: "no-store" });
    const text = await res.text();
    if (mine !== panelAsked || panelFor !== name || !res.ok) return;
    const fresh = document.createElement("template");
    fresh.innerHTML = text;
    const list = fresh.content.getElementById("size-list");
    if (list) $("size-list")?.replaceWith(list);
    const was = $("c-media");
    const media = fresh.content.getElementById("c-media");
    if (!was || !media) return;
    if (was.value !== was.dataset.was && [...media.options].some((o) => o.value === was.value)) media.value = was.value;
    was.replaceWith(media);
  } catch (err) {
    // The answer of the change stands in the footer; the list is old until
    // the panel is opened again.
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
    case "size-add": {
      const root = $("size-form");
      if (!root || !(await send(`${base}/sizes/add`, addForm(root), b))) return;
      for (const el of root.querySelectorAll("input")) el.value = "";
      root.querySelector('[data-pick="no"]')?.click();
      await reloadSizes(q);
      return;
    }
    case "size-remove":
      if (await send(`${base}/sizes/remove`, new URLSearchParams({ size: b.dataset.size }), b)) await reloadSizes(q);
      return;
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

// addForm reads every field of the add panel or of the form for a paper size: the fields by name and the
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
