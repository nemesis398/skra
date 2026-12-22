// SPDX-License-Identifier: AGPL-3.0-or-later
"use strict";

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
let scanListAsked = 0; // the latest scanner list load; an older answer is dropped
let scanRetryTimer = null; // the one wake retry of the latest search
let scanPathAsked = 0;
let scanPathFor = "";
let scanHeld = false; // a save or discard of the shown scan is on its way
let scanPDFBusy = false; // a PDF upload is on its way
let titleAsking = false; // the title model or rules are reading the page
let lastScanFolder = ""; // the folder the save row held before another folder was opened
let scanFresh = false; // the stream connected and has sent no scan fragment yet
let scanWaiting = null; // the scan whose send this tab last said was waiting for Paperless
let copyPrint = null; // {id, preset} of a copy this page started and still owes a print
const scanEmpty = $("scan-job")?.innerHTML ?? "";

const scanButton = (which) => document.querySelector(`button[data-scan="${which}"]`);

function loadScanners(resetForm = false) {
  clearTimeout(scanRetryTimer);
  scanRetryTimer = null;
  const mine = ++scanListAsked;
  return (scanLoad = loadScannersNow(mine, resetForm));
}

// loadScannersNow draws the cached list at once when the server has one, then
// searches behind it. 204 says there was no earlier search, so the page asks
// as it did before. resetForm reloads the form even when the picked scanner
// stayed, for look again.
async function loadScannersNow(mine, resetForm) {
  const slot = $("scan-scanners");
  if (!slot) return;
  let cached = null;
  try {
    const res = await fetch(`${slot.dataset.src}?cached=1`, { cache: "no-store" });
    if (mine !== scanListAsked) return;
    if (res.status !== 204 && res.ok) cached = await res.text();
  } catch (err) {
    // The fresh search says so when skrá cannot be reached.
  }
  if (mine !== scanListAsked) return;
  let fresh;
  if (cached !== null) {
    const applied = applyScanners(cached, resetForm);
    resetForm = false;
    fresh = fetchScanners(mine);
    await applied;
    if (mine !== scanListAsked) return;
  } else {
    fresh = fetchScanners(mine);
  }
  const got = await fresh;
  if (!got) return;
  await applyScanners(got.text, resetForm);
  if (mine !== scanListAsked) return;
  if (got.unanswered) scheduleWake(mine);
}

// fetchScanners asks for the scanners afresh and returns the fragment and
// whether a scanner was seen but did not answer in time.
async function fetchScanners(mine) {
  const slot = $("scan-scanners");
  let res;
  try {
    res = await fetch(slot.dataset.src, { cache: "no-store" });
  } catch (err) {
    if (mine === scanListAsked) say("Could not reach skrá. Is it still running?", true);
    return null;
  }
  const text = await res.text();
  if (mine !== scanListAsked) return null;
  if (!res.ok) {
    say(text.trim() || `skrá answered ${res.status}.`, true);
    return null;
  }
  const t = document.createElement("template");
  t.innerHTML = text;
  return { text, unanswered: Boolean(t.content.querySelector("[data-unanswered]")) };
}

// applyScanners draws a scanner list fragment, keeping the scanner a person
// picked when it is still there and the scanner the shown scan is tied to
// even when it is gone. It loads the form only when the picked scanner
// changed, unless resetForm asks for its defaults.
async function applyScanners(text, resetForm = false) {
  const slot = $("scan-scanners");
  if (!slot) return;
  const oldSel = $("scan-scanner");
  const before = oldSel?.value ?? "";
  const names = new Map([...(oldSel?.options ?? [])].map((o) => [o.value, o.textContent]));
  const tied = shownJob()?.dataset.scanner ?? "";
  if (tied && !names.has(tied)) names.set(tied, tied);
  slot.innerHTML = text;
  let sel = $("scan-scanner");
  if (sel) {
    if (before && [...sel.options].some((o) => o.value === before)) sel.value = before;
    if (tied && ![...sel.options].some((o) => o.value === tied)) {
      const opt = document.createElement("option");
      opt.value = tied;
      opt.textContent = names.get(tied) ?? tied;
      sel.append(opt);
    }
    if (tied) sel.value = tied;
  } else if (tied) {
    sel = document.createElement("select");
    sel.className = "f";
    sel.id = "scan-scanner";
    sel.name = "scanner";
    const opt = document.createElement("option");
    opt.value = tied;
    opt.textContent = names.get(tied) ?? tied;
    sel.append(opt);
    slot.replaceChildren(sel);
  }
  const after = sel?.value ?? "";
  tieScanForm(true);
  if (after !== before || resetForm) await loadScanForm();
}

// scheduleWake says the scanner is waking and asks once more after three
// seconds. It does not ask when the tab is hidden, and the retry never
// schedules another, so a scanner that stays silent is asked once only.
function scheduleWake(mine) {
  clearTimeout(scanRetryTimer);
  const slot = $("scan-scanners");
  if (!slot) return;
  const wait = document.createElement("span");
  wait.className = "wait";
  wait.textContent = "The scanner is waking up. Asking again.";
  slot.replaceChildren(wait);
  scanRetryTimer = setTimeout(() => {
    scanRetryTimer = null;
    if (mine !== scanListAsked) return;
    if (document.hidden) {
      const missed = document.createElement("span");
      missed.className = "wait";
      missed.textContent = "No scanner answered in time. Press look again.";
      slot.replaceChildren(missed);
      return;
    }
    scanLoad = retryScanners(mine);
  }, 3000);
}

async function retryScanners(mine) {
  const slot = $("scan-scanners");
  if (!slot) return;
  const got = await fetchScanners(mine);
  if (!got) return;
  await applyScanners(got.text);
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
  const job = $("scan-job").querySelector(".scanjob");
  const pdfJob = job?.dataset.pdf === "true";
  start.disabled = scanRunning || scanHeld || scanBusy() || presetBusy || pdfJob || !document.querySelector("#scan-form [data-group]");
  const copy = scanButton("copy");
  if (copy) {
    // A copy is a scan of its own, so it waits until the shown one is saved or
    // discarded; otherwise that would go out of sight.
    const open = Boolean($("scan-job").querySelector(".pg"));
    copy.disabled = start.disabled || open;
    copy.title = open ? "Save or discard the scan first" : "Scan and print it at once";
  }
  scanButton("stop").hidden = !scanRunning;
  const pdf = scanButton("pdf");
  if (pdf) pdf.disabled = scanRunning || scanHeld || scanBusy() || scanPDFBusy;
  start.querySelector("span").textContent = $("scan-job").querySelector(".pg") && !pdfJob ? "scan more" : "scan";
  for (const more of document.querySelectorAll('button[data-scan="more"]')) more.disabled = start.disabled;
  for (const b of document.querySelectorAll('#scan-job button[data-scan="rotate"], #scan-job button[data-scan="drop"], #scan-job button[data-scan="skip"], #scan-job button[data-scan="mark"], #scan-job button[data-scan="more"], #scan-job button[data-scan="upright"]')) b.disabled = scanHeld || scanBusy();
  tieScanForm();
  showSaveRow();
  drawViewer();
}

// shownJob is the shown scan when it is this page's and has pages.
function shownJob() {
  const job = $("scan-job").querySelector(".scanjob");
  return job && job.dataset.session === scanSession && job.querySelector(".pg") ? job : null;
}

// scanBusy says the shown scan is held by turn all upright, as by a save.
const scanBusy = () => shownJob()?.dataset.busy === "true";

// tieScanForm holds the scanner and the resolution to those of the shown
// scan's pages, which the server keeps for the whole scan, and frees them
// when the scan has none. A scan continued from before may be on another
// scanner than the one picked; its form is loaded then, and the preset that
// was in the old form is dropped. With newList the scanner list itself is new
// and its form not loaded yet, so there is nothing to drop.
function tieScanForm(newList = false) {
  const tied = shownJob();
  const tiedScanner = tied?.dataset.scanner ?? "";
  const scanner = $("scan-scanner");
  if (scanner) {
    if (tiedScanner && scanner.value !== tiedScanner && [...scanner.options].some((o) => o.value === tiedScanner)) {
      scanner.value = tiedScanner;
      if (!newList) dropPreset();
      loadScanForm();
    }
    scanner.disabled = Boolean(tied);
    scanner.title = tied ? (tiedScanner ? "This scan stays on this scanner. Save it to change." : "This scan began with a PDF file.") : "";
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

async function startScan(b, copy = false) {
  b.disabled = true;
  try {
    const fields = scanFields();
    if (copy) {
      fields.delete("session");
      fields.set("copy", "true");
    }
    const res = await post("/scan/start", fields);
    const text = (await res.text()).trim();
    if (res.status !== 202) {
      scanNote(text || `skrá answered ${res.status}.`, res.headers.get("X-Skra-Class") ?? "bad");
      return;
    }
    scanNote("");
    scanSession = text;
    scanRunning = true;
    if (copy) copyPrint = { id: text, preset: $("copy-preset")?.value ?? "" };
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
  // A send that ended partly no longer waits: its waiting line goes.
  if (scanWaiting && (t.content.querySelector(`.kept[data-kept="${scanWaiting.id}"]`) ||
      !t.content.querySelector(`.scanjob[data-session="${scanWaiting.id}"]`))) {
    if ($("scan-note")?.textContent === scanWaiting.text) scanNote("");
    scanWaiting = null;
  }
  showFiled(t.content);
  const jobs = [...t.content.querySelectorAll(".scanjob")];
  if (!scanSession) scanSession = jobs.findLast((j) => j.dataset.running === "true")?.dataset.session ?? "";
  const mine = jobs.find((j) => j.dataset.session === scanSession);
  if (!mine) {
    // Saved or discarded in another tab, or ended with no page while the
    // page was hidden and gone with the process. A scan just started may
    // not be in the list yet, and it runs, so it stays; on a stream that
    // just connected it goes, and the next fragment brings it back.
    if (copyPrint && copyPrint.id === scanSession) copyPrint = null;
    if (scanSession && (fresh || !scanRunning) && $("scan-job").querySelector(".scanjob")) forgetScan();
    return;
  }
  $("scan-job").replaceChildren(mine);
  scanRunning = mine.dataset.running === "true";
  if (mine.dataset.gone === "true") scanSession = "";
  if (copyPrint && copyPrint.id === mine.dataset.session && !scanRunning) {
    const pending = copyPrint;
    copyPrint = null;
    if (mine.dataset.complete === "true") printCopy(pending);
  }
  showScanButtons();
}

// printCopy prints a copy whose scan ended well, with the print preset chosen
// beside the button or the queue's own settings. The server discards the copy
// once CUPS has the job; a refusal keeps it as any other scan.
async function printCopy(pending) {
  const form = new URLSearchParams({ copy: "true" });
  if (pending.preset) form.set("preset", pending.preset);
  else if (opts.printer) form.set("printer", opts.printer);
  try {
    const res = await post(`/scan/${encodeURIComponent(pending.id)}/print`, form);
    const text = (await res.text()).trim();
    if (!res.ok) {
      scanNote(text || `skrá answered ${res.status}.`, res.headers.get("X-Skra-Class") ?? "bad", "save-note");
      return;
    }
    if (scanSession === pending.id) forgetScan();
    scanNote(text, res.headers.get("X-Skra-Class") ?? "", "save-note");
  } catch (err) {
    scanNote("Could not reach skrá. Is it still running?", "bad", "save-note");
  }
}

// --- printing the shown scan ---
// print this scan opens the Overview's print options, the same opts fragment
// and print.js, in a dialog for the shown scan.
let printScanBack = null;
const printScanOpen = () => Boolean($("scan-print")) && !$("scan-print").hidden;

function showPrintScan(on) {
  const panel = $("scan-print");
  if (!panel) return;
  if (on) printScanBack = document.activeElement;
  panel.hidden = !on;
  for (const el of panel.parentElement.children) if (el !== panel) el.inert = on;
}

function openPrintScan() {
  if (!$("scan-print")) return;
  renderOpts();
  setNote($("scan-print-note"), "");
  showPrintScan(true);
}

function closePrintScan() {
  showPrintScan(false);
  const back = printScanBack?.isConnected ? printScanBack : scanButton("print");
  back?.focus?.();
  printScanBack = null;
}

async function printScanNow(b) {
  const id = shownJob()?.dataset.session || scanSession;
  if (!id) return;
  const form = new URLSearchParams(printFields());
  form.set("title", $("scan-title")?.value ?? "");
  const pages = opts.pages;
  b.disabled = true;
  try {
    const res = await post(`/scan/${encodeURIComponent(id)}/print`, form);
    const text = (await res.text()).trim();
    if (!res.ok) {
      setNote($("scan-print-note"), text || `skrá answered ${res.status}.`, res.headers.get("X-Skra-Class") ?? "bad");
      return;
    }
    clearPages(pages);
    closePrintScan();
    scanNote(text, res.headers.get("X-Skra-Class") ?? "", "save-note");
  } catch (err) {
    setNote($("scan-print-note"), "Could not reach skrá. Is it still running?", "bad");
  } finally {
    if (b.isConnected) b.disabled = false;
  }
}

document.addEventListener("keydown", (e) => {
  if (printScanOpen() && e.key === "Escape") {
    e.preventDefault();
    closePrintScan();
  }
});

// showFiled draws the fragment's lines of the sends Paperless filed, and of
// the kept scans whose send ended partial or overdue, into their slot, which
// the Scan tab has only with Paperless. A filed scan is gone from the
// fragment, so its line must not wait for the shown scan. The fragment is the
// same for every tab, so a line of a kept scan is left out here when this tab
// shows the scan or has its unsaved row above the form. A list of documents
// that was open stays open over the redraw.
function showFiled(frag) {
  const slot = $("scan-filed");
  if (!slot) return;
  const open = new Set([...slot.querySelectorAll("details[open] > summary")].map((s) => s.textContent));
  const lines = [...frag.querySelectorAll(".filed, .kept")].filter((l) => {
    const id = l.dataset.kept;
    return !id || (id !== scanSession && !document.querySelector(`[data-unsaved="${id}"]`));
  });
  for (const l of lines) {
    const summary = l.matches("details.filed") ? l.querySelector("summary") : null;
    if (summary && open.has(summary.textContent)) l.open = true;
  }
  slot.replaceChildren(...lines);
  slot.hidden = !lines.length;
}

// forgetScan clears the strip once the shown scan is saved or discarded.
function forgetScan() {
  if (copyPrint && copyPrint.id === scanSession) copyPrint = null;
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
  for (const b of row.querySelectorAll("button[data-scan]")) b.disabled = scanRunning || scanHeld || scanBusy() || (presetBusy && b.dataset.scan !== "discard") || (b.dataset.scan === "suggest" && titleAsking);
  showSaveLabel();
  showSplitRows();
  showSplitNote();
  showSearchableRow();
  const key = job ? `${job.dataset.session} ${job.dataset.pages} ${job.dataset.out} ${job.dataset.docs}` : "";
  if (key.split(" ")[0] !== scanPathFor.split(" ")[0]) {
    scanNote("", "", "save-note");
    if ($("scan-one")) $("scan-one").checked = false; // it was said of the last scan
  }
  if (key && key !== scanPathFor) {
    scanPathFor = key;
    showScanPath();
  }
  if (!key) scanPathFor = "";
}

// showSplitRows shows the split name and the switch to save as one file only
// while the scan makes more than one document, and only for a folder.
function showSplitRows() {
  const job = shownJob();
  const many = Boolean(job) && Number(job.dataset.docs ?? 0) > 1;
  for (const id of ["scan-split-row", "scan-one-row"]) {
    const el = $(id);
    if (el) el.hidden = scanDest === "paperless" || !many;
  }
}

// showSearchableRow shows the switch for searchable text only for a PDF into
// a folder, and only when the page has it (Tesseract is there).
function showSearchableRow() {
  const row = $("scan-searchable-row");
  if (row) row.hidden = scanDest === "paperless" || saveFormat() !== "pdf";
}

// showSplitNote says what Paperless does with stickers, separator sheets and
// marks a person set by hand.
function showSplitNote() {
  const box = $("scan-split-note");
  if (!box) return;
  const job = shownJob();
  const paperless = scanDest === "paperless";
  const split = paperless && job?.dataset.split === "true";
  const marks = paperless && job?.dataset.marks === "true";
  const a = $("scan-paperless-split");
  const b = $("scan-paperless-marks");
  if (a) a.hidden = !split;
  if (b) b.hidden = !marks;
  box.hidden = !split && !marks;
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

// The last three folders picked with another folder, kept in localStorage.
// A browser that refuses storage or a value that is not a list of strings
// leaves the list empty.
const recentFoldersKey = "skra.scan.folders";
function recentFolders() {
  let list;
  try {
    list = JSON.parse(localStorage.getItem(recentFoldersKey) || "[]");
  } catch (err) {
    return [];
  }
  if (!Array.isArray(list)) return [];
  return list.filter((v) => typeof v === "string" && v).slice(0, 3);
}
function rememberRecentFolders(list) {
  remember(recentFoldersKey, JSON.stringify(list.slice(0, 3)));
}
function addRecentOption(sel, value) {
  if (!sel || [...sel.options].some((o) => o.value === value)) return;
  const opt = document.createElement("option");
  opt.value = value;
  opt.textContent = value;
  opt.dataset.recent = "1";
  const more = sel.querySelector('option[data-more]');
  sel.insertBefore(opt, more ?? null);
}
function addRecentFolder(value) {
  if (!value) return;
  rememberRecentFolders([value, ...recentFolders().filter((v) => v !== value)]);
  addRecentOption($("scan-folder"), value);
}

// The server marks a refusal that is about the folder with this header. No
// other refusal, such as a scan with every page left out, touches the folder.
const folderGone = (res) => res.headers.get("X-Skra-Folder") === "gone";

// markFolder says in the list whether skrá refused the folder at value. A
// refused folder stays picked and remembered, so nothing is saved to another
// one without a word; it goes from the list once a person picks another.
function markFolder(value, gone) {
  const opt = [...($("scan-folder")?.options ?? [])].find((o) => !o.dataset.more && o.value === value);
  if (!opt || gone === Boolean(opt.dataset.gone)) return;
  if (gone) {
    opt.dataset.gone = opt.textContent;
    opt.textContent += " (gone)";
  } else {
    opt.textContent = opt.dataset.gone;
    delete opt.dataset.gone;
    scanNote("", "", "save-note"); // it said the folder is gone
  }
}

// takeFolder keeps the folder a person picked in the select, and drops the
// refused ones.
function takeFolder(path) {
  lastScanFolder = path;
  remember("skra.scan.folder", path);
  markFolder(path, false);
  for (const o of [...$("scan-folder").options]) {
    if (!o.dataset.gone) continue;
    rememberRecentFolders(recentFolders().filter((v) => v !== o.value));
    o.remove();
  }
  scanNote("", "", "save-note");
  showScanPath();
}

// folderHold says why a save to the folder has to wait for a person, or
// nothing when it can go.
function folderHold() {
  const sel = $("scan-folder");
  if (!sel) return "";
  if (sel.selectedOptions[0]?.dataset.gone) return `skrá cannot save to ${sel.value}. Pick another folder, then save again.`;
  return sel.value ? "" : "No folder is picked. Pick one, then save again.";
}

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

// showSaveLabel names the save button for where the scan goes. A send takes
// the separator sheets along, which a save leaves out.
function showSaveLabel() {
  const b = scanButton("save");
  if (!b) return;
  const n = Number(shownJob()?.dataset.send ?? 0);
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
  showSplitRows();
  showSplitNote();
  showSearchableRow();
  if (dest === "paperless") {
    if (byHand) loadPaperless();
  } else showScanPath();
}

// The last choices come back with the page.
{
  const folder = $("scan-folder");
  if (folder?.dataset.picker) for (const p of recentFolders()) addRecentOption(folder, p);
  const was = remembered("skra.scan.folder");
  if (folder && was && [...folder.options].some((o) => !o.dataset.more && o.value === was)) folder.value = was;
  lastScanFolder = folder && !folder.selectedOptions[0]?.dataset.more ? folder.value : "";
  if ($("scan-dest") && remembered("skra.scan.dest") === "paperless") pickDest("paperless");
}

// --- the folder picker's panel ---
let folderBack = null;

const folderPanelOpen = () => Boolean($("folder-panel")) && !$("folder-panel").hidden;

// showFolderPanel opens or closes the panel. The page behind it takes no
// click and no key meanwhile.
function showFolderPanel(on) {
  const panel = $("folder-panel");
  if (!panel) return;
  if (on) folderBack = document.activeElement;
  panel.hidden = !on;
  for (const el of panel.parentElement.children) if (el !== panel) el.inert = on;
}

function closeFolderPanel() {
  showFolderPanel(false);
  const back = folderBack?.isConnected ? folderBack : $("scan-folder");
  back?.focus?.();
  folderBack = null;
}

// loadFolder asks for the fragment of one folder or, without a path, of the
// roots to start at, and shows its answer or the sentence of a refusal.
async function loadFolder(path) {
  const url = path ? `/folders?path=${encodeURIComponent(path)}` : "/folders";
  let res;
  try {
    res = await fetch(url, { cache: "no-store" });
  } catch (err) {
    setNote($("folder-note"), "Could not reach skrá. Is it still running?", "bad");
    return null;
  }
  const text = await res.text();
  if (!res.ok) {
    setNote($("folder-note"), text.trim() || `skrá answered ${res.status}.`, res.headers.get("X-Skra-Class") ?? "bad");
    return res;
  }
  $("folder-view").innerHTML = text;
  setNote($("folder-note"), "");
  return res;
}

async function openFolderPanel(start) {
  if (!$("folder-panel")) return;
  showFolderPanel(true);
  setNote($("folder-note"), "");
  const wait = document.createElement("span");
  wait.className = "wait";
  wait.textContent = "looking for folders";
  $("folder-view").replaceChildren(wait);
  if (start) {
    const res = await loadFolder(start);
    if (!res || !folderGone(res)) return;
  }
  if (folderPanelOpen()) await loadFolder("");
}

async function createFolder() {
  const view = $("folder-view");
  const parent = view.querySelector("[data-folder-use]")?.dataset.folderUse ?? "";
  const input = $("folder-new-name");
  const name = input?.value ?? "";
  if (!parent) {
    setNote($("folder-note"), "Pick a folder first.", "need");
    return;
  }
  if (!name.trim()) {
    setNote($("folder-note"), "Type a name for the new folder.", "need");
    return;
  }
  const b = view.querySelector("[data-folder-new]");
  if (b) b.disabled = true;
  try {
    const res = await post("/folders/new", new URLSearchParams({ path: parent, name }));
    const text = (await res.text()).trim();
    if (!res.ok) {
      setNote($("folder-note"), text || `skrá answered ${res.status}.`, res.headers.get("X-Skra-Class") ?? "bad");
      return;
    }
    const next = parent.endsWith("/") ? `${parent}${name}` : `${parent}/${name}`;
    await loadFolder(next);
  } catch (err) {
    setNote($("folder-note"), "Could not reach skrá. Is it still running?", "bad");
  } finally {
    if (b?.isConnected) b.disabled = false;
  }
}

// useFolder takes the folder the panel shows as the save row's folder.
function useFolder(path) {
  const sel = $("scan-folder");
  addRecentFolder(path);
  if (sel) {
    if (![...sel.options].some((o) => o.value === path)) addRecentOption(sel, path);
    sel.value = path;
    takeFolder(path);
  }
  closeFolderPanel();
}

// showScanPath asks the server for the path a save would write now.
async function showScanPath() {
  const job = shownJob();
  if (!job || scanDest === "paperless") return;
  const mine = ++scanPathAsked;
  const q = new URLSearchParams({ title: $("scan-title").value, format: saveFormat() });
  const folder = saveFolder();
  if (folder === "") return; // no folder is picked, and the default is not the answer
  if (folder) q.set("path", folder);
  const split = $("scan-split-name")?.value ?? "";
  if (split.trim()) q.set("split_name", split);
  if ($("scan-one")?.checked) q.set("one", "true");
  try {
    const res = await fetch(`/scan/${encodeURIComponent(job.dataset.session)}/name?${q}`, { cache: "no-store" });
    const text = await res.text();
    if (mine !== scanPathAsked) return;
    if (res.ok) {
      $("scan-path").textContent = text;
      markFolder(folder, false); // it is back
    } else {
      if (folderGone(res)) markFolder(folder, true);
      scanNote(text.trim() || `skrá answered ${res.status}.`, res.headers.get("X-Skra-Class") ?? "bad", "save-note");
    }
  } catch (err) {
    if (mine === scanPathAsked) scanNote("Could not reach skrá. Is it still running?", "bad", "save-note");
  }
}

// setTitleNote puts the sentence beside the title saying where the suggestion
// came from, or hides it when text is empty.
function setTitleNote(text) {
  const el = $("scan-title-note");
  if (!el) return;
  el.textContent = text;
  el.hidden = !text;
}

// firstOutPicture names the picture of the first page that goes out, by its
// file and its edits. The page's number is left out, as it says nothing of them.
function firstOutPicture() {
  const pages = [...(shownJob()?.querySelectorAll(".pg") ?? [])];
  const img = pages.find((pg) => !pg.dataset.leftOut)?.querySelector(".th img");
  return img ? new URL(img.src).search : "";
}

// suggestTitle asks skrá for a title from the first page and fills the title
// field, which stays editable. A title typed while skrá reads the page is not
// replaced without asking. When the page changed meanwhile the title is dropped,
// as it may hold what a black box covers by now.
async function suggestTitle(b) {
  const id = shownJob()?.dataset.session;
  const field = $("scan-title");
  if (!id || !field || titleAsking) return;
  const label = b.textContent;
  const before = field.value;
  const picture = firstOutPicture();
  const changed = () => {
    if (shownJob()?.dataset.session === id && firstOutPicture() === picture) return false;
    scanNote("The first page has changed since skrá read it. Try again.", "need", "save-note");
    return true;
  };
  setTitleNote("");
  titleAsking = true;
  b.textContent = "suggesting…";
  showSaveRow();
  try {
    const res = await post(`/scan/${encodeURIComponent(id)}/title`);
    const text = await res.text();
    if (!res.ok) {
      scanNote(text.trim() || `skrá answered ${res.status}.`, res.headers.get("X-Skra-Class") ?? "bad", "save-note");
      return;
    }
    let ans;
    try {
      ans = JSON.parse(text);
    } catch (err) {
      scanNote("skrá gave an answer that is not a title. Try again.", "bad", "save-note");
      return;
    }
    if (shownJob()?.dataset.session !== id) return; // another scan is shown by now
    if (changed()) return;
    const suggestion = typeof ans.suggest === "string" ? ans.suggest : "";
    const fallback = typeof ans.note === "string" ? ans.note : "";
    if (suggestion) {
      if (field.value === before) field.value = suggestion;
      else if (field.value !== suggestion) {
        const ok = await confirmBox(
          "Replace the title?",
          `You typed a title while skrá read the page. Replace it with "${suggestion}"?`,
          "replace it", "keep mine", '#scan-save [data-scan="suggest"]');
        if (ok && changed()) return;
        if (ok) field.value = suggestion;
      }
      showScanPath();
    }
    if (fallback) setTitleNote(fallback);
    else if (!suggestion) setTitleNote("Found no date, sender or subject on the first page.");
  } catch (err) {
    scanNote("Could not reach skrá. Is it still running?", "bad", "save-note");
  } finally {
    titleAsking = false;
    if (b.isConnected) b.textContent = label;
    showSaveRow();
  }
}

// saveScan saves the shown scan into the folder, or sends it to Paperless.
// A 200 or a 202 forgets it: a send answered 202 is in Paperless's hands and
// the server waits for it. A save or send with questions answers 409, the key
// of them in X-Skra-Question; after a yes it goes out again with sure=yes and
// that key. What came up in between has another key and is asked in turn.
async function saveScan(b) {
  const id = scanSession;
  if (!id) return;
  const paperless = scanDest === "paperless";
  const hold = paperless ? "" : folderHold();
  if (hold) {
    scanNote(hold, "need", "save-note");
    return;
  }
  const form = new URLSearchParams({ title: $("scan-title").value });
  if (paperless) {
    form.set("document_type", $("paperless-type")?.value ?? "");
    for (const [k, v] of Object.entries(correspondentFields())) form.set(k, v);
  } else {
    form.set("format", saveFormat());
    if (saveFolder()) form.set("path", saveFolder());
    const split = $("scan-split-name")?.value ?? "";
    if (split.trim()) form.set("split_name", split);
    if ($("scan-one")?.checked) form.set("one", "true");
    if (saveFormat() === "pdf" && $("scan-searchable")?.checked) form.set("searchable", "true");
  }
  scanHeld = true;
  showScanButtons();
  try {
    const url = `/scan/${encodeURIComponent(id)}/${paperless ? "send" : "save"}`;
    let res = await post(url, form);
    let text = (await res.text()).trim();
    let cls = res.headers.get("X-Skra-Class") ?? "bad";
    for (let key; res.status === 409 && (key = res.headers.get("X-Skra-Question")); ) {
      const ok = await confirmBox(paperless ? "Send this scan?" : "Save this scan?", text, paperless ? "send anyway" : "save anyway", "cancel", '#scan-save [data-scan="save"]');
      if (!ok) return;
      form.set("sure", "yes");
      form.set("sure_key", key);
      res = await post(url, form);
      text = (await res.text()).trim();
      cls = res.headers.get("X-Skra-Class") ?? "bad";
    }
    if (!res.ok) {
      if (!paperless && folderGone(res)) markFolder(form.get("path"), true);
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
    if (paperless) scanWaiting = { id, text };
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

// uprightScan asks the server to turn all pages upright. It runs outside the
// request; the strip says how it goes and disables what it holds.
async function uprightScan(b) {
  const id = shownJob()?.dataset.session;
  if (!id) return;
  scanHeld = true;
  showScanButtons();
  try {
    const res = await post(`/scan/${encodeURIComponent(id)}/upright`);
    const text = (await res.text()).trim();
    if (!res.ok) scanNote(text || `skrá answered ${res.status}.`, res.headers.get("X-Skra-Class") ?? "bad", "save-note");
  } catch (err) {
    say("Could not reach skrá. Is it still running?", true);
  } finally {
    scanHeld = false;
    if (b.isConnected) b.disabled = false;
    showScanButtons();
  }
}

// editPage turns or drops a page, from the strip or from the viewer; both
// change with the event stream.
function editPage(b) {
  const id = shownJob()?.dataset.session;
  if (!id) return;
  const act = b.dataset.scan === "mark" ? "start" : b.dataset.scan;
  const url = `/scan/${encodeURIComponent(id)}/page/${encodeURIComponent(b.dataset.n)}/${act}`;
  // The picture's file goes along, so a click on a page that moved since,
  // after a drop that the strip does not show yet, edits no other page.
  const img = viewerAt ? $("viewer-img") : b.closest(".pg")?.querySelector("img");
  const file = new URL(img?.src || location.href, location.href).searchParams.get("f") ?? "";
  const fields = new URLSearchParams({ file });
  if (b.dataset.scan === "rotate") fields.set("by", b.dataset.by);
  else if (b.dataset.scan === "mirror") fields.set("axis", b.dataset.axis);
  else if (b.dataset.scan === "skip") fields.set("skip", b.dataset.skip);
  else if (b.dataset.scan === "mark") fields.set("start", b.dataset.start);
  send(url, fields, b);
}

// --- the folder picker's clicks and keys ---
document.addEventListener("click", (e) => {
  if (!e.target.closest("#folder-panel")) return;
  const go = e.target.closest("[data-folder-go]");
  if (go) {
    if (go.tagName === "A") e.preventDefault();
    loadFolder(go.dataset.folderGo);
    return;
  }
  if (e.target.closest("[data-folder-new]")) {
    createFolder();
    return;
  }
  const use = e.target.closest("[data-folder-use]");
  if (use) {
    useFolder(use.dataset.folderUse);
    return;
  }
  if (e.target.closest("[data-folder=cancel]")) closeFolderPanel();
});
document.addEventListener("keydown", (e) => {
  if (!folderPanelOpen()) return;
  if (e.key === "Escape") {
    closeFolderPanel();
    return;
  }
  if (e.key === "Enter" && e.target.id === "folder-new-name") {
    e.preventDefault();
    createFolder();
  }
});
