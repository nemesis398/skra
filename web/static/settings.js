// SPDX-License-Identifier: AGPL-3.0-or-later
"use strict";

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

// --- ASN labels ---
// The next free number is a fragment of its own, so asking Paperless never
// holds up the page. A sheet comes as the answer to a post and is handed to the
// browser as a download.
async function loadASN() {
  const slot = $("asn-next");
  if (!slot?.dataset.src) return;
  try {
    const res = await fetch(slot.dataset.src, { cache: "no-store" });
    const text = await res.text();
    if (!res.ok) {
      slot.textContent = text.trim() || `skrá answered ${res.status}.`;
      return;
    }
    slot.innerHTML = text;
  } catch (err) {
    slot.textContent = "Could not reach skrá. Is it still running?";
  }
}

async function downloadASN(url) {
  const buttons = document.querySelectorAll("#settings-asn [data-asn]");
  for (const x of buttons) x.disabled = true;
  try {
    const res = await post(url);
    if (!res.ok) {
      say((await res.text()).trim() || `skrá answered ${res.status}.`, true);
      return;
    }
    const m = /filename="?([^";]+)"?/.exec(res.headers.get("Content-Disposition") ?? "");
    const name = m ? m[1] : "asn-labels.pdf";
    const blob = URL.createObjectURL(await res.blob());
    const a = mk("a");
    a.href = blob;
    a.download = name;
    document.body.append(a);
    a.click();
    a.remove();
    setTimeout(() => URL.revokeObjectURL(blob), 10000);
    say(`Downloaded ${name}.`);
    setTimeout(() => location.reload(), 1000); // show the new last printed number
  } catch (err) {
    say("Could not reach skrá. Is it still running?", true);
  } finally {
    for (const x of buttons) x.disabled = false;
  }
}

document.addEventListener("click", (e) => {
  const sheet = e.target.closest("#settings-asn [data-asn]");
  if (sheet) {
    downloadASN(sheet.dataset.asn);
    return;
  }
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
loadASN();
