// SPDX-License-Identifier: AGPL-3.0-or-later
"use strict";

// --- adding a PDF to a scan ---
// The button beside scan, and a PDF dropped on the pages strip or on the
// empty pages panel, send the file to the server. A PDF picked while a scan
// is shown goes into that scan. The form fields go first, session before file.
const pdfNoteText = "The pages of a PDF are added as pictures; their text layer is not kept.";
const pdfOnlyText = "Only a PDF can be added here.";
const pdfNoted = new Set();

async function addPDF(file) {
  if (!file || scanPDFBusy) return;
  if (scanRunning) {
    scanNote("A scan is running. Wait for it or stop it.", "need");
    return;
  }
  scanPDFBusy = true;
  showScanButtons();
  const form = new FormData();
  form.append("session", scanSession || "");
  form.append("file", file, file.name || "document.pdf");
  try {
    const res = await post("/scan/pdf", form);
    const text = (await res.text()).trim();
    if (res.status !== 202) {
      scanNote(text || `skrá answered ${res.status}.`, res.headers.get("X-Skra-Class") ?? "bad");
      return;
    }
    scanSession = text;
    scanRunning = true;
    if (!pdfNoted.has(text)) {
      pdfNoted.add(text);
      scanNote(pdfNoteText, "");
    } else {
      scanNote("");
    }
    showScans(); // the first news may have come before the answer
  } catch (err) {
    say("Could not reach skrá. Is it still running?", true);
  } finally {
    scanPDFBusy = false;
    showScanButtons();
  }
}

if (scanButton("pdf")) {
  const input = document.createElement("input");
  input.type = "file";
  input.accept = "application/pdf,.pdf";
  input.hidden = true;
  document.body.append(input);
  input.addEventListener("change", () => {
    const file = input.files?.[0];
    input.value = "";
    if (file) addPDF(file);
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
    const file = e.dataTransfer.files?.[0];
    if (!file) {
      scanNote(pdfOnlyText, "need");
      return;
    }
    addPDF(file);
  });
}
