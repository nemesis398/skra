// SPDX-License-Identifier: AGPL-3.0-or-later
"use strict";

// --- adding a PDF to a scan ---
// The button beside scan, and a PDF dropped on the pages strip or on the
// empty pages panel, send the file to the server. A PDF picked while a scan
// is shown goes into that scan. The form fields go first, session before file.
const pdfNoteText = "The pages of a PDF are added as pictures; their text layer is not kept.";
const pdfOnlyText = "Only a PDF can be added here.";
const pdfClosedText = "The scan was closed before the file was added.";
const pdfNoted = new Set();

// addPDFs adds the files to one scan, one after the other in their order.
// The first that fails stops the rest, and with more than one file the
// message names it and counts those left.
async function addPDFs(files) {
  if (!files.length) return;
  if (scanRunning) {
    scanNote("A scan is running. Wait for it or stop it.", "need");
    return;
  }
  if (scanPDFBusy) return;
  scanPDFBusy = true;
  showScanButtons();
  try {
    for (const file of files) {
      if (!(await isPDF(file))) {
        scanNote(pdfOnlyText, "need");
        return;
      }
    }
    let id = "";
    for (const [i, file] of files.entries()) {
      let failed;
      if (i > 0 && scanSession !== id) {
        failed = { why: pdfClosedText, cls: "need" };
      } else {
        const before = pdfState(scanSession);
        failed = await sendPDF(file, i === 0);
        id = scanSession;
        // The server takes the next file only once this one's pages are drawn.
        if (!failed && files.length > 1) failed = await pdfJobEnd(id, before);
      }
      if (!failed) continue;
      if (files.length === 1) {
        if (failed.unreachable) say(failed.why, true);
        else scanNote(failed.why, failed.cls);
        return;
      }
      const left = files.length - i - 1;
      const rest = left === 0 ? "" : left === 1 ? " 1 file after it was not added." : ` ${left} files after it were not added.`;
      scanNote(`${file.name}: ${failed.why}${rest}`, failed.cls);
      return;
    }
  } finally {
    scanPDFBusy = false;
    showScanButtons();
  }
}

// isPDF looks at the start of a file, as the server does, so that nothing is
// added when one of several files is something else.
async function isPDF(file) {
  try {
    return (await file.slice(0, 5).text()) === "%PDF-";
  } catch (err) {
    return false; // a folder, for one, cannot be read
  }
}

// sendPDF uploads one file into the shown scan, or into a new one, and
// returns nothing once the server draws its pages, else why it does not.
async function sendPDF(file, first) {
  const form = new FormData();
  form.append("session", scanSession || "");
  form.append("file", file, file.name || "document.pdf");
  try {
    const res = await post("/scan/pdf", form);
    const text = (await res.text()).trim();
    if (res.status !== 202) {
      return { why: text || `skrá answered ${res.status}.`, cls: res.headers.get("X-Skra-Class") ?? "bad" };
    }
    scanSession = text;
    scanRunning = true;
    if (!pdfNoted.has(text)) {
      pdfNoted.add(text);
      scanNote(pdfNoteText, "");
    } else if (first) {
      scanNote("");
    }
    showScans(); // the first news may have come before the answer
  } catch (err) {
    return { why: "Could not reach skrá. Is it still running?", cls: "bad", unreachable: true };
  }
}

// pdfState is scan id as the last scan fragment has it, or null.
function pdfState(id) {
  const t = document.createElement("template");
  t.innerHTML = lastScans;
  const job = t.content.querySelector(`.scanjob[data-session="${id}"]`);
  if (!job) return null;
  const msg = job.querySelector(".scanmsg");
  return {
    running: job.dataset.running === "true",
    busy: job.dataset.busy === "true",
    complete: job.dataset.complete === "true",
    pages: job.dataset.pages,
    msg: msg?.textContent ?? "",
    cls: msg?.classList.contains("bad") ? "bad" : "need",
  };
}

// pdfJobEnd waits until the job that draws the PDF just sent to scan id has
// ended, and returns nothing when its pages are in, else why not. The last
// fragment may still be from before the job, so an idle scan counts only once
// it was seen running, or its pages or sentence differ from those before. A
// busy scan is still the one the upload holds.
function pdfJobEnd(id, before) {
  return new Promise((resolve) => {
    let ran = false;
    const watch = new MutationObserver(() => look());
    const end = (failed) => {
      watch.disconnect();
      resolve(failed);
    };
    const look = () => {
      const job = pdfState(id);
      if (job?.running) ran = true;
      if (job && !job.running && !job.busy && (ran || job.pages !== before?.pages || job.msg !== before?.msg)) {
        end(job.complete ? undefined : { why: job.msg || "skrá did not finish adding it.", cls: job.cls });
      } else if (scanSession !== id) {
        end({ why: pdfClosedText, cls: "need" });
      }
    };
    watch.observe($("scan-job"), { childList: true });
    look();
  });
}

if (scanButton("pdf")) {
  const input = document.createElement("input");
  input.type = "file";
  input.accept = "application/pdf,.pdf";
  input.multiple = true;
  input.hidden = true;
  document.body.append(input);
  input.addEventListener("change", () => {
    const files = [...(input.files ?? [])]; // a copy: clearing empties the list
    input.value = "";
    addPDFs(files);
  });
  document.addEventListener("click", (e) => {
    if (!e.target.closest('button[data-scan="pdf"]')) return;
    input.click();
  });
  const pdfZone = (e) => e.target.closest?.("#scan-job .strip, #scan-job > .empty");
  document.addEventListener("dragover", (e) => {
    if (!pdfZone(e) || !e.dataTransfer?.types?.includes("Files")) return;
    e.preventDefault();
    e.dataTransfer.dropEffect = "copy";
  });
  document.addEventListener("drop", (e) => {
    if (!pdfZone(e)) return;
    if (!e.dataTransfer?.types?.includes("Files")) {
      // A page dragged to reorder has no Files; pages.js handles that drop.
      if (document.querySelector("#scan-job .pg.dragging")) return;
      e.preventDefault();
      scanNote(pdfOnlyText, "need");
      return;
    }
    e.preventDefault();
    const files = [...(e.dataTransfer.files ?? [])];
    if (!files.length) {
      scanNote(pdfOnlyText, "need");
      return;
    }
    addPDFs(files);
  });
}
