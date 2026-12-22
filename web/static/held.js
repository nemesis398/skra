// SPDX-License-Identifier: AGPL-3.0-or-later
"use strict";

// --- preview before printing ---
// With pdftoppm on the server, a file dropped on the Overview goes to
// /print/file first, and this panel shows what will print. The print row and
// the pages-per-sheet choice beside it act at once and redraw only the sheets.
// A second drop replaces the first, whose drop is sent. Canceling stops an
// upload in flight; a file already uploaded is dropped on the server. Leaving
// the page sends no drop: the server's thirty minutes clear it.
const atOnceKey = "skra.print.atonce";
const maxHeldThumbs = 200;
const heldPerSheet = [1, 2, 4, 6, 9, 16];
const maxHeldPage = 2147483647;
let heldDrawn = ""; // the choices the sheets were drawn for
let held = null; // {id, name, pages, format, note, ctl, tiles}

function previewOn() {
  return $("drop")?.dataset.preview === "true";
}

function atOnceOn() {
  return Boolean($("print-atonce")?.checked);
}

// A browser may refuse localStorage. The box then counts until the page is left.
const atOnceBox = $("print-atonce");
if (atOnceBox) {
  try {
    atOnceBox.checked = localStorage.getItem(atOnceKey) === "true";
  } catch (err) {
    atOnceBox.checked = false;
  }
  atOnceBox.addEventListener("change", () => {
    try {
      localStorage.setItem(atOnceKey, String(atOnceBox.checked));
    } catch (err) {
      // see above
    }
  });
}

function heldEls() {
  return {
    panel: $("held"),
    name: $("held-name"),
    note: $("held-note"),
    pages: $("held-pages"),
    more: $("held-more"),
    print: $("held-print"),
    cancel: $("held-cancel"),
    drop: $("drop"),
  };
}

function showHeldPanel(open) {
  const e = heldEls();
  if (!e.panel) return;
  e.panel.hidden = !open;
  e.drop?.classList.toggle("has-held", open);
}

function clearHeldPanel() {
  const e = heldEls();
  if (e.pages) e.pages.replaceChildren();
  if (e.more) e.more.replaceChildren();
  if (e.note) {
    e.note.hidden = true;
    e.note.textContent = "";
  }
  showHeldPanel(false);
}

// closeHeld aborts an upload on its way, forgets the file and gives the focus
// back to choose. It sends no drop; callers that cancel send one themselves.
function closeHeld() {
  if (held?.ctl) held.ctl.abort();
  held = null;
  closeCard();
  clearHeldPanel();
  $("choose")?.focus();
}

// openHeldReading shows the panel while an upload runs, with cancel to stop it.
function openHeldReading(name) {
  const e = heldEls();
  if (!e.panel) return;
  e.name.textContent = `Reading "${name}".`;
  e.note.hidden = true;
  e.note.textContent = "";
  e.pages.replaceChildren();
  e.more.replaceChildren();
  e.print.disabled = true;
  showHeldPanel(true);
  e.cancel.focus();
}

async function holdFile(file) {
  if (cardBusy() || cardStale) {
    say("A card is being printed. Wait until this pass is done.", true);
    return;
  }
  const old = held;
  if (old) {
    if (old.ctl) old.ctl.abort();
    if (old.id) send(`/print/file/${encodeURIComponent(old.id)}/drop`);
  }
  const ctl = new AbortController();
  const state = { id: "", name: file.name, pages: 0, format: "", note: "", ctl, tiles: [] };
  held = state;
  closeCard();
  openHeldReading(file.name);
  const form = new FormData();
  form.append("file", file);
  let res;
  try {
    res = await fetch("/print/file", {
      method: "POST",
      headers: { "X-Skra-Token": token },
      body: form,
      signal: ctl.signal,
    });
  } catch (err) {
    if (err?.name === "AbortError" || held !== state) return;
    closeHeld();
    say("Could not reach skrá. Is it still running?", true);
    return;
  }
  if (held !== state) {
    // The panel moved on to another file while this answer was on its way.
    if (res.ok) res.json().then((reply) => post(`/print/file/${encodeURIComponent(reply.id)}/drop`)).catch(() => {});
    return;
  }
  if (!res.ok) {
    const text = (await res.text()).trim();
    closeHeld();
    say(text || `skrá answered ${res.status}.`, true);
    return;
  }
  let reply;
  try {
    reply = await res.json();
  } catch (err) {
    closeHeld();
    say("skrá answered something that is not a file. Try again.", true);
    return;
  }
  if (held !== state) {
    if (reply?.id) post(`/print/file/${encodeURIComponent(reply.id)}/drop`).catch(() => {});
    return;
  }
  state.id = reply.id || "";
  state.name = reply.name || file.name;
  state.pages = Number(reply.pages) || 0;
  state.format = reply.format || "";
  state.note = reply.note || "";
  state.card = Boolean(reply.card);
  state.ctl = null;
  renderHeld();
}

// buildHeldTiles makes each page element once, so a change of pages or per
// sheet moves the same pictures and never loads them again.
function buildHeldTiles() {
  const h = held;
  h.tiles = [];
  if (h.format === "text/plain") {
    const tile = document.createElement("div");
    tile.className = "held-page held-text";
    tile.textContent = h.name;
    h.tiles.push({ n: 1, el: tile });
    return;
  }
  const count = Math.min(h.pages, maxHeldThumbs);
  for (let n = 1; n <= count; n++) {
    const tile = document.createElement("div");
    tile.className = "held-page";
    const img = document.createElement("img");
    img.loading = "lazy";
    img.alt = `page ${n}`;
    img.src = `/print/file/${encodeURIComponent(h.id)}/page/${n}`;
    tile.append(img);
    h.tiles.push({ n, el: tile });
  }
}

// parseRangeText reads a page range as the server's ParseRanges does. An
// invalid range is marked invalid, and then no page is pale and no error is
// shown: the server will say what is wrong when print is pressed.
function parseRangeText(text) {
  const raw = String(text ?? "").trim();
  if (!raw) return { valid: true, all: true, ranges: [] };
  const parts = raw.split(",");
  if (parts.length > 100) return { valid: false };
  const bound = (s) => {
    s = s.trim();
    if (!s || !/^\d+$/.test(s)) return null;
    const n = Number(s);
    if (!Number.isSafeInteger(n) || n > maxHeldPage) return null;
    return n;
  };
  const ranges = [];
  for (const part of parts) {
    const p = part.trim();
    if (!p) return { valid: false };
    const dash = p.indexOf("-");
    let loText = p;
    let hiText = "";
    let hasDash = false;
    if (dash >= 0) {
      loText = p.slice(0, dash);
      hiText = p.slice(dash + 1);
      hasDash = true;
    }
    const lo = bound(loText);
    if (lo === null || lo < 1) return { valid: false };
    let hi = lo;
    if (hasDash) {
      hiText = hiText.trim();
      if (hiText === "") {
        hi = maxHeldPage;
      } else {
        hi = bound(hiText);
        if (hi === null || hi < lo) return { valid: false };
      }
    }
    ranges.push([lo, hi]);
  }
  return { valid: true, all: false, ranges };
}

function pageInRange(n, parsed) {
  if (!parsed.valid || parsed.all) return true;
  return parsed.ranges.some(([lo, hi]) => n >= lo && n <= hi);
}

function renderHeldSheets() {
  const e = heldEls();
  const h = held;
  if (!e.pages || !h?.id) return;
  // The print row is redrawn often; the sheets keep their place meanwhile.
  const choices = `${opts.per_sheet}|${opts.pages}`;
  if (choices === heldDrawn) return;
  heldDrawn = choices;
  e.pages.replaceChildren();
  e.more.replaceChildren();
  const per = heldPerSheet.includes(Number(opts.per_sheet)) ? Number(opts.per_sheet) : 1;
  const parsed = parseRangeText(opts.pages);
  const included = [];
  const outside = [];
  for (const tile of h.tiles) {
    if (pageInRange(tile.n, parsed)) {
      included.push(tile);
    } else {
      tile.el.classList.add("pale");
      outside.push(tile);
    }
  }
  for (const tile of included) tile.el.classList.remove("pale");
  for (let i = 0; i < included.length; i += per) {
    const sheet = document.createElement("div");
    sheet.className = `held-sheet n${per}`;
    for (const tile of included.slice(i, i + per)) sheet.append(tile.el);
    e.pages.append(sheet);
  }
  // A page outside the range is pale and stands on no sheet.
  for (const tile of outside) e.pages.append(tile.el);
  if (h.pages > maxHeldThumbs) {
    const rest = h.pages - maxHeldThumbs;
    const more = document.createElement("div");
    more.className = "held-more";
    more.textContent = `and ${rest} more pages`;
    e.more.append(more);
  }
}

function renderHeld() {
  const e = heldEls();
  if (!e.panel || !held) return;
  e.name.textContent = held.name;
  if (held.note) {
    e.note.textContent = held.note;
    e.note.hidden = false;
  } else {
    e.note.textContent = "";
    e.note.hidden = true;
  }
  buildHeldTiles();
  heldDrawn = "";
  renderHeldSheets();
  e.print.disabled = false;
  cardOffer();
  showHeldPanel(true);
  ($("held-card").hidden ? e.print : $("held-card")).focus();
}

function cancelHeld() {
  const cur = held;
  if (!cur) return;
  const id = cur.id;
  closeHeld();
  if (id) send(`/print/file/${encodeURIComponent(id)}/drop`);
}

async function printHeld() {
  const e = heldEls();
  if (!held || !held.id) return;
  const id = held.id;
  if (presetBusy) {
    e.print.disabled = true;
    await presetSettled();
    e.print.disabled = false;
    if (held?.id !== id) return;
    if (presetFailed) {
      say(`"${held.name}" was not printed, because ${presetMissed()}. Press print again to print it as the form stands.`, true);
      return;
    }
  }
  const form = new URLSearchParams();
  for (const [key, value] of printFields()) form.append(key, value);
  form.append("held", id);
  const sent = opts.pages;
  const ok = await send("/print", form, e.print);
  if (!ok) return;
  clearPages(sent);
  if (held && held.id === id) closeHeld();
}
if ($("held-print")) $("held-print").onclick = printHeld;
if ($("held-cancel")) $("held-cancel").onclick = cancelHeld;

document.addEventListener("keydown", (e) => {
  if (held && !cardRun && e.key === "Escape" && $("dialog").hidden && !presetOpen()) {
    e.preventDefault();
    cancelHeld();
  }
});

// Loaded after print.js, so opts holds the choice when these run.
document.addEventListener("input", renderHeldSheets);
document.addEventListener("change", renderHeldSheets);
