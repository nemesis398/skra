// SPDX-License-Identifier: AGPL-3.0-or-later
"use strict";

// --- the page viewer ---
// It shows page viewerAt of the shown scan as large as the window, drawn from
// the strip each time that changes, so a turn, a dropped page or a new one
// shows in both. 0 is closed.
let viewerAt = 0;
let viewerBig = false;
// edit.js uses these while a tool is open in the viewer: crop shows the
// straightened, uncropped picture, and the tools own the page's clicks and
// keys.
let viewerTool = "";
let viewerSrcOverride = null;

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
  if (viewerTool && typeof endEditTool === "function") endEditTool();
  viewerSrcOverride = null;
  setViewerWait(false);
  viewerAt = 0;
  $("viewer").hidden = true;
  $("viewer-img").removeAttribute("src");
  $("scan-job").querySelector(`button.th[data-n="${n}"]`)?.focus();
}

// setViewerWait marks the page picture as being drawn, which at 600 dpi can
// take up to a second.
function setViewerWait(show) {
  const wait = $("viewer-wait");
  if (wait) wait.hidden = !show;
  $("viewer-page")?.classList.toggle("loading", show);
}

// viewerImgDone ends the wait and fits the picture that arrived.
function viewerImgDone() {
  setViewerWait(false);
  sizeViewer();
  if (typeof syncEditOverlay === "function") syncEditOverlay();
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
  const src = viewerSrcOverride || from.getAttribute("src");
  if (img.getAttribute("src") !== src) {
    setViewerWait(true);
    img.src = src;
  }
  img.className = from.className;
  img.alt = from.alt;
  $("viewer-n").textContent = `page ${viewerAt} of ${pages.length}`;
  for (const b of v.querySelectorAll("[data-scan]")) {
    b.dataset.n = viewerAt;
    b.hidden = scanRunning;
    b.disabled = scanHeld || scanBusy();
  }
  v.querySelector('[data-view="-1"]').disabled = viewerAt === 1;
  v.querySelector('[data-view="1"]').disabled = viewerAt === pages.length;
  v.querySelector('[data-view="zoom"]').textContent = viewerBig ? "whole page" : "larger";
  v.hidden = false;
  sizeViewer();
  if (typeof syncEditOverlay === "function") syncEditOverlay();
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
  if (viewerTool && typeof endEditTool === "function") endEditTool();
  viewerAt = n;
  drawViewer();
  $("viewer-area").scrollTo(0, 0);
}

if ($("viewer")) {
  $("viewer-img").onload = viewerImgDone;
  $("viewer-img").onerror = viewerImgDone;
  addEventListener("resize", sizeViewer);
  $("viewer").addEventListener("click", (e) => {
    const b = e.target.closest("[data-view]");
    if (b) {
      if (b.dataset.view === "close") closeViewer();
      else if (b.dataset.view === "zoom") zoomViewer();
      else turnViewer(Number(b.dataset.view));
    } else if (viewerTool) return;
    else if (e.target.closest("#viewer-page")) zoomViewer(e);
    else if (e.target === $("viewer-area")) closeViewer();
  });
  document.addEventListener("keydown", (e) => {
    if (!viewerAt || !$("dialog").hidden || presetOpen() || e.ctrlKey || e.metaKey || e.altKey) return;
    if (viewerTool) return; // edit.js handles the keys of an open tool
    if (e.key === "Escape") closeViewer();
    else if (e.target.closest?.("input, textarea, select, [contenteditable], #viewer-tools")) return;
    else if (e.key === "ArrowLeft") turnViewer(-1);
    else if (e.key === "ArrowRight") turnViewer(1);
  });
}
