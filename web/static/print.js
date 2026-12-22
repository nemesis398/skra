// SPDX-License-Identifier: AGPL-3.0-or-later
"use strict";

// --- printing a file ---
// The choices live in the #opts fragment as JSON; what was picked stays here
// across swaps. A choice that the queue does not offer falls back to its default.
// The server decides what a queue offers: quality, paper, trays, types and
// borderless are in the list only when the queue offers them, and a control
// for one is drawn only when there is a choice, so offer says which of them
// the form sends.
const opts = {
  printer: "", sides: "", color: "", quality: "", paper: "",
  tray: "", type: "", borderless: false, pages: "", per_sheet: "1", scaling: "fit",
  copies: "1", hold: false, more: false,
};
const offer = { quality: false, paper: false, tray: false, type: false, borderless: false };
const perSheetChoices = ["1", "2", "4", "6", "9", "16"];
const borderlessNote = "Borderless prints come out about 2 % larger, so the edges fall off the sheet. Keep text away from them.";
const edgeNote = "This paper is borderless, and the printer cannot print borderless on both sides.";
const maxUpload = 200 * 1024 * 1024;
let wasSides = "";
let wasBorderless = false;

// While a preset is on its way into the form, nothing may start with the values
// that are in it: presetBusy is true from the pick until it is in, failed or
// was dropped, and holds the buttons. A file that comes meanwhile waits for the
// end of it, and is not printed when the preset did not load or its printer is
// gone: the row then shows another one.
let presetBusy = false;
let presetFailed = false; // the newest pick ended, and no file that waited for it may print
let presetGone = ""; // the printer the newest pick names, when it is not here
let presetWaiters = [];

async function presetSettled() {
  while (presetBusy) await new Promise((done) => presetWaiters.push(done));
}

// presetMissed says why a file that waited for a preset was not printed.
const presetMissed = () => (presetGone ? `the preset names the printer "${presetGone}", which is not here` : "the preset did not load");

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
  const sideChoices = [
    ["one-sided", "1-sided"],
    ["two-sided-long-edge", "2-sided"],
    ["two-sided-short-edge", "2-sided short edge"],
  ].filter(([v]) => sides.includes(v));
  const colors = p.color || [];
  if (!sideChoices.some(([v]) => v === opts.sides)) {
    opts.sides = sideChoices.some(([v]) => v === p.sidesDefault) ? p.sidesDefault : sideChoices[0]?.[0] || "";
  }
  if (!colors.includes(opts.color)) opts.color = p.colorDefault || colors[0] || "";
  const words = p.words || {};
  const qualities = (p.quality || []).map(String);
  if (!qualities.includes(opts.quality)) opts.quality = qualities.includes(String(p.qualityDefault)) ? String(p.qualityDefault) : qualities[0] || "";
  const media = p.media || [];
  if (!media.includes(opts.paper)) opts.paper = media.includes(p.mediaDefault) ? p.mediaDefault : media[0] || "";

  // Borderless and 2-sided exclude each other: a new pick of one clears the
  // other. A paper that is borderless itself has no switch and stays 1-sided.
  const edge = (p.edge || []).includes(opts.paper);
  const two = opts.sides.startsWith("two-sided");
  if (two && (edge || (opts.borderless && !wasBorderless))) {
    opts.sides = sideChoices.some(([v]) => v === "one-sided") ? "one-sided" : "";
  } else if (two && !wasSides.startsWith("two-sided")) {
    opts.borderless = false;
  }

  const trays = p.trays || [];
  offer.tray = trays.length > 1;
  if (!offer.tray) opts.tray = "";
  else if (!trays.some((t) => t.value === opts.tray)) opts.tray = trays[0].value;
  const types = p.types || [];
  offer.type = types.length > 1;
  if (!offer.type) opts.type = "";
  else if (!types.some((t) => t.value === opts.type)) opts.type = types[0].value;
  offer.quality = qualities.length > 1;
  offer.paper = media.length > 1;
  offer.borderless = (p.borderless || []).includes(opts.paper);
  if (!offer.borderless) opts.borderless = false;
  if (!perSheetChoices.includes(opts.per_sheet)) opts.per_sheet = "1";
  if (opts.scaling !== "fit" && opts.scaling !== "actual") opts.scaling = "fit";

  el.replaceChildren(
    seg("printer", printers.map((x) => [x.name, x.label])),
    ...(sideChoices.length > 1 ? [seg("sides", sideChoices)] : []),
    ...(colors.includes("color") ? [seg("color", [["color", "color"], ["monochrome", "gray"]])] : []),
    ...(offer.quality ? [seg("quality", qualities.map((q) => [q, words[q] || q]))] : []),
    ...(offer.paper ? [paperSelect(media, words)] : []),
    ...(offer.borderless ? [checkField("borderless", "borderless")] : []),
    ...(offer.borderless && opts.borderless ? [borderlessHint(borderlessNote)] : []),
    ...(edge && sideChoices.length > 1 ? [borderlessHint(edgeNote)] : []),
    copiesField(),
    checkField("hold", "wait in the queue until released"),
    moreOptions(trays, types),
  );
  wasSides = opts.sides;
  wasBorderless = opts.borderless;
  // A printer switch or a swap of the row must not lose which fields still
  // hold what a preset gave.
  if (presetCtx.kind === "print") refreshSources();
  if (typeof renderHeldSheets === "function") renderHeldSheets();
}

// checkField is an option that is on or off. Two buttons beside each other would
// read as things to do, and nothing would happen on a press.
function checkField(key, text) {
  const label = document.createElement("label");
  label.className = "chk";
  const input = document.createElement("input");
  input.type = "checkbox";
  input.checked = Boolean(opts[key]);
  input.dataset.field = key;
  label.append(input, ` ${text}`);
  return label;
}

function borderlessHint(text) {
  const hint = document.createElement("span");
  hint.className = "hint";
  hint.id = "borderless-hint";
  hint.textContent = text;
  return hint;
}

function moreOptions(trays, types) {
  const d = document.createElement("details");
  d.id = "more-opts";
  d.open = Boolean(opts.more);
  d.addEventListener("toggle", () => {
    opts.more = d.open;
  });
  const summary = document.createElement("summary");
  summary.textContent = moreText(trays, types);
  d.append(summary);
  // A row of its own: a browser that keeps the content of details in a box of
  // its own does not lay it out by the style of details.
  const row = document.createElement("div");
  row.className = "row";
  if (offer.tray) row.append(choiceSelect("tray", "Tray", trays));
  if (offer.type) row.append(choiceSelect("type", "Paper type", types));
  row.append(pagesField(), perSheetSelect(), seg("scaling", [["fit", "fit to page"], ["actual", "actual size"]]));
  d.append(row);
  return d;
}

// moreText names what is set behind "more options", so that nothing unusual is
// printed unseen while they are closed.
function moreText(trays, types) {
  const set = [];
  const picked = (list, value) => { if (list.length > 1 && value !== list[0].value) set.push(list.find((c) => c.value === value)?.label); };
  picked(trays, opts.tray);
  picked(types, opts.type);
  if (opts.pages.trim()) set.push(`pages ${opts.pages.trim()}`);
  if (opts.per_sheet !== "1") set.push(`${opts.per_sheet} per sheet`);
  if (opts.scaling === "actual") set.push("actual size");
  return ["more options", ...set].join(" · ");
}

function choiceSelect(field, aria, choices) {
  const sel = document.createElement("select");
  sel.dataset.field = field;
  sel.setAttribute("aria-label", aria);
  for (const c of choices) {
    const o = document.createElement("option");
    o.value = c.value;
    o.textContent = c.label;
    sel.append(o);
  }
  sel.value = opts[field];
  return sel;
}

function pagesField() {
  const label = document.createElement("label");
  label.className = "num";
  const input = document.createElement("input");
  input.type = "text";
  input.value = opts.pages;
  input.placeholder = "1-3, 5";
  input.dataset.field = "pages";
  input.setAttribute("aria-label", "Pages");
  label.append(input, " pages");
  return label;
}

function perSheetSelect() {
  const sel = document.createElement("select");
  sel.dataset.field = "per_sheet";
  sel.setAttribute("aria-label", "Pages per sheet");
  for (const n of perSheetChoices) {
    const o = document.createElement("option");
    o.value = n;
    o.textContent = n === "1" ? "1 page per sheet" : `${n} pages per sheet`;
    sel.append(o);
  }
  sel.value = opts.per_sheet;
  return sel;
}

// refreshMore puts the summary right without drawing the row again, which would
// take the focus from the field.
function refreshMore() {
  const p = currentPrinter();
  const summary = document.querySelector("#more-opts summary");
  if (p && summary) summary.textContent = moreText(p.trays || [], p.types || []);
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
  if (e.target.dataset?.field === "pages") opts.pages = e.target.value;
});
document.addEventListener("change", (e) => {
  const f = e.target.dataset?.field;
  if (f === "paper") {
    opts.paper = e.target.value;
    renderOpts();
    return;
  }
  if (f === "borderless") {
    opts.borderless = e.target.checked;
    renderOpts();
    return;
  }
  if (f === "hold") opts.hold = e.target.checked;
  if (["tray", "type", "pages", "per_sheet"].includes(f)) {
    opts[f] = e.target.value;
    refreshMore();
  }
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
      say(`"${file.name}" was not printed, because ${presetMissed()}. Drop it again to print it as the form stands.`, true);
      return;
    }
  }
  if (!opts.printer) {
    say("There is no printer to send it to.", true);
    return;
  }
  // With pdftoppm the file goes to the preview panel first, unless print at
  // once is on, which keeps the upload straight to CUPS as before.
  // held.js is loaded on the Overview only.
  if (typeof holdFile === "function" && previewOn() && !atOnceOn()) return holdFile(file);
  // The server reads the form as it arrives, so the file has to come last.
  const form = new FormData();
  for (const [key, value] of printFields()) form.append(key, value);
  form.append("file", file);
  say(`Sending "${file.name}".`);
  const sent = opts.pages;
  if (await send("/print", form)) clearPages(sent);
}

// clearPages empties the pages field once a print went out with the pages
// sent: they were picked for that one, and left standing they would print only
// a part of the next. A preset that names pages keeps them, and so does a range
// typed while the print was on its way.
function clearPages(sent) {
  if (!sent || opts.pages !== sent) return;
  opts.pages = (presetValue && presetBase.pages) || "";
  renderOpts();
}

// currentPrinter is the queue the row shows, with what it offers.
function currentPrinter() {
  return parseList($("opts")?.dataset.printers).find((p) => p.name === opts.printer);
}

// printFields are the print row's choices as the server reads them. A tray, a
// type, pages, a number per sheet or a size that is the queue's own default is
// left out, so that the queue decides.
function printFields() {
  const fields = [["printer", opts.printer]];
  const add = (key, value) => { if (value) fields.push([key, value]); };
  add("sides", opts.sides);
  add("color", opts.color);
  const copies = Math.round(Number(opts.copies));
  if (copies >= 1 && copies <= 99) add("copies", String(copies));
  if (offer.quality) add("quality", opts.quality);
  if (offer.paper) add("paper", opts.paper);
  const p = currentPrinter();
  if (offer.tray && opts.tray !== p?.trays?.[0]?.value) add("tray", opts.tray);
  if (offer.type && opts.type !== p?.types?.[0]?.value) add("type", opts.type);
  if (offer.borderless && opts.borderless) add("borderless", "true");
  add("pages", opts.pages.trim());
  if (opts.per_sheet !== "1") add("per_sheet", opts.per_sheet);
  if (opts.scaling === "actual") add("scaling", "actual");
  add("hold", String(opts.hold));
  return fields;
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
