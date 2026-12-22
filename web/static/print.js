// SPDX-License-Identifier: AGPL-3.0-or-later
"use strict";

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
