// SPDX-License-Identifier: AGPL-3.0-or-later
"use strict";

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
const presetKeys = ["scanner", "source", "blank", "color", "resolution", "size", "turn", "destination", "folder", "format", "title", "split_name", "searchable", "document_type", "correspondent"];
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
  scanner: () => $("scan-scanner")?.value || null,
  source: () => groupOn("#scan-form", "source"),
  blank: () => groupOn("#scan-form", "blank"),
  color: () => groupOn("#scan-form", "color"),
  resolution: () => groupOn("#scan-form", "resolution"),
  size: () => groupOn("#scan-form", "size"),
  turn: () => groupOn("#scan-form", "turn"),
  destination: () => ($("scan-dest") ? scanDest : null),
  folder: () => $("scan-folder")?.value ?? null,
  format: () => groupOn("#scan-save", "format"),
  title: () => $("scan-title")?.value ?? null,
  split_name: () => $("scan-split-name")?.value ?? null,
  searchable: () => ($("scan-searchable") ? String($("scan-searchable").checked) : null),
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
  blank: () => (groupOn("#scan-form", "source") === "Duplex" ? "leave-out" : "keep"),
  color: () => groupWas("#scan-form", "color"),
  resolution: () => groupWas("#scan-form", "resolution"),
  size: () => groupWas("#scan-form", "size"),
  turn: () => groupWas("#scan-form", "turn"),
  format: () => groupWas("#scan-save", "format"),
  split_name: () => "",
  searchable: () => ($("scan-searchable") ? "false" : null),
  destination: () => (!$("scan-dest") ? null : remembered("skra.scan.dest") === "paperless" ? "paperless" : "folder"),
  folder: () => {
    const f = $("scan-folder");
    const opts = [...(f?.options ?? [])].filter((o) => !o.dataset.more);
    const was = remembered("skra.scan.folder");
    return f && was && opts.some((o) => o.value === was) ? was : opts[0]?.value ?? null;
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
  blank: (v) => setGroup("#scan-form", "blank", v),
  color: (v) => setGroup("#scan-form", "color", v),
  resolution: (v) => setGroup("#scan-form", "resolution", v),
  size: (v) => setGroup("#scan-form", "size", v),
  turn: (v) => setGroup("#scan-form", "turn", v),
  format: (v) => setGroup("#scan-save", "format", v),
  destination: (v) => {
    if (!$("scan-dest") || (v !== "folder" && v !== "paperless")) return false;
    pickDest(v, false);
    return true;
  },
  folder: (v) => {
    const f = $("scan-folder");
    if (!f) return false;
    for (const o of [...f.options]) if (o.dataset.preset) o.remove();
    if (![...f.options].some((o) => o.value === v)) {
      const opt = document.createElement("option");
      opt.value = v;
      opt.textContent = v;
      opt.dataset.preset = "1";
      f.insertBefore(opt, f.querySelector('option[data-more]') ?? null);
    }
    f.value = v;
    lastScanFolder = v; // where another folder … comes back to
    return true;
  },
  title: (v) => {
    $("scan-title").value = v;
    return true;
  },
  split_name: (v) => {
    const input = $("scan-split-name");
    if (!input) return false;
    input.value = v;
    return true;
  },
  searchable: (v) => {
    const input = $("scan-searchable");
    if (!input) return false;
    input.checked = v === "true";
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
const printKeys = ["printer", "sides", "color", "quality", "paper", "tray", "type", "borderless", "pages", "per_sheet", "scaling", "copies", "hold"];
const printRead = {
  printer: () => opts.printer || null,
  sides: () => opts.sides || null,
  color: () => opts.color || null,
  quality: () => (offer.quality ? opts.quality : null),
  paper: () => (offer.paper ? opts.paper : null),
  tray: () => (offer.tray ? opts.tray : null),
  type: () => (offer.type ? opts.type : null),
  // On a paper that cannot print it, a preset's borderless reads as off, so
  // that an update takes it out of the preset too.
  borderless: () => (offer.borderless || presetBase.borderless === "true" ? String(opts.borderless) : null),
  pages: () => opts.pages.trim(),
  per_sheet: () => String(opts.per_sheet),
  scaling: () => opts.scaling,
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
    showSearchableRow();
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
  presetGone = "";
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
  presetGone = "";
  holdForPreset(true);
  try {
    await loadPreset(value, mine, saved);
  } finally {
    // After a newer pick the select and the buttons are that one's.
    if (mine === presetAsked) {
      const missing = presetValue !== value;
      presetFailed = missing || Boolean(presetGone);
      if (missing) {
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
  presetGone = ans.gone ?? "";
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
    } else {
      presetGone = want; // the row stays on another printer
      notes.push(`${name} names a printer that this page does not know yet. Reload the page.`);
    }
  }
  const asked = {};
  for (const key of printKeys) {
    const f = fields[key];
    if (!f || key === "printer") continue;
    asked[key] = f.value;
    if (key === "copies") opts.copies = f.value ?? "1";
    else if (key === "hold") opts.hold = f.value === "true";
    else if (key === "borderless") opts.borderless = f.value === "true";
    else opts[key] = f.value ?? ""; // renderOpts takes the queue's default for ""
  }
  if (["tray", "type", "pages", "per_sheet", "scaling"].some((k) => fields[k]?.value != null)) opts.more = true;
  wasBorderless = false; // what the preset says counts as picked just now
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
    if (pick.parentElement.dataset.group === "source") {
      setGroup("#scan-form", "blank", pick.dataset.pick === "Duplex" ? "leave-out" : "keep");
    }
    if (pick.closest("#scan-dest")) pickDest(pick.dataset.pick);
    else if (pick.closest("#scan-save")) {
      showSearchableRow();
      showScanPath();
    }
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
  else if (act === "copy") startScan(b, true);
  else if (act === "more") startScan(scanButton("start"));
  else if (act === "stop" && scanSession) send(`/scan/${encodeURIComponent(scanSession)}/stop`, undefined, b);
  else if (act === "find") {
    dropPreset(); // the form comes back with its defaults
    loadScanners(true);
  } else if (act === "view") openViewer(Number(b.dataset.n));
  else if (act === "rotate" || act === "drop" || act === "mirror" || act === "skip" || act === "mark") editPage(b);
  else if (act === "save") saveScan(b);
  else if (act === "suggest") suggestTitle(b);
  else if (act === "upright") uprightScan(b);
  else if (act === "discard") discardScan(b);
  else if (act === "continue") continueScan(b);
  else if (act === "preset") openPresetPanel();
  else if (act === "print") openPrintScan();
  else if (act === "print-cancel") closePrintScan();
  else if (act === "print-go") printScanNow(b);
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
    if (e.target.selectedOptions[0]?.dataset.more) {
      const folders = [...e.target.options].filter((o) => !o.dataset.more).map((o) => o.value);
      if (!folders.includes(lastScanFolder)) lastScanFolder = folders[0] ?? "";
      e.target.value = lastScanFolder;
      openFolderPanel(lastScanFolder);
      return;
    }
    takeFolder(e.target.value);
  }
  if (e.target.id === "scan-one") showScanPath();
  refreshSources();
});
document.addEventListener("input", (e) => {
  if (e.target.closest("#preset-panel")) presetPanelEdited();
  if (e.target.id === "scan-title" || e.target.id === "scan-split-name") showScanPath();
  if (e.target.id === "scan-title") setTitleNote("");
  if (e.target.id === "paperless-correspondent") showNewMark();
  refreshSources();
});
document.addEventListener("keydown", (e) => {
  if (e.target.id === "scan-title" && e.key === "Enter" && !scanButton("save").disabled) saveScan(scanButton("save"));
});
if ($("scan-scanners")) loadScanners();
if ($(presetCtx.slot)) loadPresets();
