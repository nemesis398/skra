// SPDX-License-Identifier: AGPL-3.0-or-later
"use strict";

// --- crop, straighten and black out in the viewer ---
// The overlay lies over the page as shown. Crop draws a frame on the
// straightened, uncropped picture and posts it in the fractions of that page;
// black out sends a dragged box in the fractions of the cropped page it is
// drawn on. Straighten sends the new angle to one decimal. Pointer events
// cover mouse, touch and pen, and every handle is a button that moves with
// the arrow keys, faster with Shift.
const noEdits = () => ({ straighten: 0, crop: null, boxes: [], keys: [] });
// editData is of one page only: it is emptied when another is shown, and the
// angle, crop and box tools stay locked until that page's data is there.
let editData = noEdits();
let editPageKey = ""; // the page editData belongs to
let editReadyFor = ""; // how that page lay when editData was read; "" says it is not there
let editLoadedFor = ""; // the page and picture editData was last read for
let editAskedFor = ""; // those of the question on its way
let editFailed = false; // the note says that the data did not come
let editLoading = 0;
let cropRect = null;
let selectedBox = -1;
let drag = null;
let angleBusy = false;
let boxBusy = false; // a box is on its way to the server or from it
let findBusy = false; // a search for numbers is on its way
let takeBusy = false; // suggestions are on their way as black boxes
let findAsked = 0; // a find answer older than the last tool change is dropped
let suggestions = []; // numbers found on the shown page: {kind, boxes: [{x, y, w, h}]}
let toolView = ""; // how the page lay when the tool opened: its file, turn, mirror, angle and crop

const CROP_HANDLES = [
  ["nw", "Move the top left corner"],
  ["n", "Move the top edge"],
  ["ne", "Move the top right corner"],
  ["e", "Move the right edge"],
  ["se", "Move the bottom right corner"],
  ["s", "Move the bottom edge"],
  ["sw", "Move the bottom left corner"],
  ["w", "Move the left edge"],
];

const editOverlay = () => $("viewer-overlay");

function editPageNow() {
  const job = shownJob();
  if (!viewerAt || !job) return null;
  const img = document.querySelectorAll("#scan-job .pg .th img")[viewerAt - 1];
  if (!img) return null;
  const src = img.getAttribute("src") || "";
  const params = new URL(src, location.href).searchParams;
  return { id: job.dataset.session, n: viewerAt, file: params.get("f") ?? "", view: img.dataset.view ?? "", thumb: src };
}

function editStamp(page) {
  return `${page.id}:${page.n}:${page.view}:${page.thumb}`;
}

const viewStamp = (page) => `${page.id}:${page.file}:${page.view}`;

// stillShown says whether the viewer is on page, however it lies by now.
function stillShown(page) {
  const now = editPageNow();
  return Boolean(now) && now.id === page.id && now.file === page.file;
}

// editsReady says whether editData is that of the shown page as it lies. A
// new black box changes the picture but not how the page lies.
function editsReady() {
  const page = editPageNow();
  return Boolean(page) && viewStamp(page) === editReadyFor;
}

// editsHeld says whether a save, a discard or turn all upright holds the scan.
const editsHeld = () => scanHeld || scanBusy();

// pictureStands says whether the viewer shows the page as it is now. While the
// next picture is drawn the last one is still seen, and what is dragged over
// that would land beside its text.
const pictureStands = () => !$("viewer-page")?.classList.contains("loading");

// rawEditURL is the straightened, uncropped picture with the boxes painted
// in, which the crop tool draws on.
function rawEditURL(page) {
  const u = new URL(page.thumb, location.href);
  u.searchParams.set("raw", "1");
  u.searchParams.set("straighten", "1");
  return u.pathname + u.search;
}

function showEditNote(text, cls = "") {
  const el = $("viewer-edit-note");
  if (!el) return;
  el.textContent = text;
  el.className = cls ? `scanmsg ${cls}` : "scanmsg";
  el.hidden = !text;
  editFailed = false;
}

// showToolButtons fits the tool row to the open tool and the scan's state.
function showToolButtons() {
  const tools = $("viewer-tools");
  if (!tools) return;
  const active = Boolean(viewerTool);
  const held = editsHeld();
  const ready = editsReady();
  for (const b of tools.querySelectorAll('[data-edit="crop"], [data-edit="black"]')) {
    const on = b.dataset.edit === viewerTool;
    b.classList.toggle("on", on);
    b.setAttribute("aria-pressed", String(on));
    b.disabled = scanRunning || held || (!on && !ready);
  }
  for (const b of tools.querySelectorAll('[data-edit="edge"], [data-edit="split"]')) {
    b.disabled = scanRunning || held || active;
  }
  const cropOpen = viewerTool === "crop";
  for (const b of tools.querySelectorAll('[data-edit="apply"], [data-edit="cancel"], [data-edit="whole"]')) {
    b.hidden = !cropOpen;
    b.disabled = held || (b.dataset.edit !== "cancel" && !ready);
  }
  const remove = tools.querySelector('[data-edit="unblack"]');
  if (remove) {
    remove.hidden = viewerTool !== "black" || selectedBox < 0;
    remove.disabled = held || !ready || findBusy || takeBusy || boxBusy;
  }
  const find = tools.querySelector('[data-edit="find"]');
  if (find) {
    find.hidden = viewerTool !== "black";
    find.disabled = scanRunning || held || !ready || findBusy || takeBusy || boxBusy;
  }
  const takeAll = tools.querySelector('[data-edit="takeall"]');
  if (takeAll) {
    takeAll.hidden = viewerTool !== "black" || suggestions.length === 0;
    takeAll.disabled = held || !ready || findBusy || takeBusy || boxBusy;
  }
  const lockAngle = scanRunning || held || !ready || angleBusy || active;
  const angle = $("viewer-angle");
  if (angle) {
    angle.disabled = lockAngle;
    if (ready && !angleBusy && document.activeElement !== angle) angle.value = editData.straighten.toFixed(1);
  }
  for (const b of tools.querySelectorAll('[data-edit="angle"]')) b.disabled = lockAngle;
}

// ownEdits empties what is kept of another page's edits once page is shown,
// so that no tool builds on them and a late answer about them is dropped.
function ownEdits(page) {
  const key = `${page.id}:${page.file}`;
  if (key === editPageKey) return;
  editPageKey = key;
  editData = noEdits();
  editReadyFor = "";
  editLoadedFor = "";
  editAskedFor = "";
  editLoading++;
  selectedBox = -1;
  if (editFailed) showEditNote("");
  const angle = $("viewer-angle");
  if (angle) angle.value = "";
}

// failEdits says why the edits of the shown page did not come and leaves the
// tools locked. The next news of the scan asks again.
function failEdits(text, cls) {
  editReadyFor = "";
  editLoadedFor = "";
  showEditNote(text, cls);
  editFailed = true;
  showToolButtons();
}

// fillTool draws the open tool from editData. The crop frame starts at the
// page's crop once that is known.
function fillTool() {
  if (viewerTool === "crop" && !cropRect) {
    const c = editData.crop;
    cropRect = c ? { x: c.x, y: c.y, w: c.w, h: c.h } : { x: 0, y: 0, w: 1, h: 1 };
  }
  if (viewerTool) drawOverlay();
}

// refreshEdits reads the edits of the shown page, unless they are there or on
// their way for the picture shown; force reads them again after an edit.
async function refreshEdits(force = false) {
  const page = editPageNow();
  if (!page) return;
  ownEdits(page);
  const stamp = editStamp(page);
  if (!force && (stamp === editLoadedFor || stamp === editAskedFor)) return;
  const mine = ++editLoading;
  editAskedFor = stamp;
  try {
    const res = await fetch(`/scan/${encodeURIComponent(page.id)}/page/${page.n}/edits`, { cache: "no-store" });
    const text = await res.text();
    if (mine !== editLoading || !stillShown(page)) return;
    if (!res.ok) {
      failEdits(text.trim() || `skrá answered ${res.status}.`, res.headers.get("X-Skra-Class") ?? "bad");
      return;
    }
    const data = JSON.parse(text);
    if (String(data.keys ?? "") !== String(editData.keys ?? "")) selectedBox = -1; // the numbers moved
    editData = {
      straighten: Number(data.straighten) || 0,
      crop: data.crop && typeof data.crop === "object" ? data.crop : null,
      boxes: Array.isArray(data.boxes) ? data.boxes : [],
      keys: Array.isArray(data.keys) ? data.keys : [],
    };
    // A field that waited for this data is filled even where the focus is in it.
    const angle = $("viewer-angle");
    if (angle && !editReadyFor && !angleBusy) angle.value = editData.straighten.toFixed(1);
    editLoadedFor = stamp;
    editReadyFor = viewStamp(page);
    if (editFailed) showEditNote("");
    fillTool();
    showToolButtons();
  } catch (err) {
    if (mine === editLoading && stillShown(page)) failEdits("Could not reach skrá. Is it still running?", "bad");
  } finally {
    if (mine === editLoading) editAskedFor = "";
  }
}

// editRequest posts an edit and shows its sentence. It leaves the tool as it
// is; the caller redraws what changed.
async function editRequest(url, fields) {
  try {
    const res = await post(url, fields);
    const text = (await res.text()).trim();
    if (!res.ok) {
      showEditNote(text || `skrá answered ${res.status}.`, res.headers.get("X-Skra-Class") ?? "bad");
      return false;
    }
    showEditNote("");
    if (text) say(text, false);
    return true;
  } catch (err) {
    showEditNote("Could not reach skrá. Is it still running?", "bad");
    return false;
  }
}

// fractions writes a rectangle as a form takes it: x and y first, and the size
// so that the far edge never passes the page's by a rounded digit.
function fractions(r) {
  const cut = (v) => Math.floor(v * 1e6) / 1e6;
  const x = cut(r.x);
  const y = cut(r.y);
  return { x, y, w: cut(Math.min(r.x + r.w, 1) - x), h: cut(Math.min(r.y + r.h, 1) - y) };
}

function pct(v) {
  return `${(v * 100).toFixed(4)}%`;
}

function placeRect(el, r) {
  el.style.left = pct(r.x);
  el.style.top = pct(r.y);
  el.style.width = pct(r.w);
  el.style.height = pct(r.h);
}

function clamp(v, lo, hi) {
  return Math.min(hi, Math.max(lo, v));
}

function pointIn(e, box) {
  if (!box.width || !box.height) return { x: 0, y: 0 };
  return {
    x: clamp((e.clientX - box.left) / box.width, 0, 1),
    y: clamp((e.clientY - box.top) / box.height, 0, 1),
  };
}

function buildCropOverlay(o) {
  if (!cropRect) return;
  o.replaceChildren();
  const frame = document.createElement("div");
  frame.className = "crop-frame";
  frame.id = "crop-frame";
  frame.addEventListener("pointerdown", (e) => {
    if (viewerTool !== "crop" || !cropRect) return;
    e.preventDefault();
    e.stopPropagation();
    beginDrag(e, "crop-move", "", frame);
  });
  for (const [id, label] of CROP_HANDLES) {
    const b = document.createElement("button");
    b.type = "button";
    b.className = "crop-handle";
    b.dataset.handle = id;
    b.setAttribute("aria-label", label);
    b.addEventListener("pointerdown", (e) => {
      if (viewerTool !== "crop" || !cropRect) return;
      e.stopPropagation();
      e.preventDefault();
      beginDrag(e, "crop-resize", id, b);
    });
    b.addEventListener("keydown", (e) => onCropKey(e, id));
    b.addEventListener("click", (e) => e.preventDefault());
    frame.append(b);
  }
  o.append(frame);
  updateCropFrame();
}

function updateCropFrame() {
  const frame = $("crop-frame");
  if (!frame || !cropRect) return;
  placeRect(frame, cropRect);
}

function resizeCrop(r, handle, dx, dy) {
  const minSize = 0.011; // the server keeps at least 0.01, and fractions rounds down
  let x = r.x;
  let y = r.y;
  let w = r.w;
  let h = r.h;
  if (handle.includes("w")) {
    const nx = clamp(r.x + dx, 0, r.x + r.w - minSize);
    x = nx;
    w = r.x + r.w - nx;
  }
  if (handle.includes("e")) {
    const nr = clamp(r.x + r.w + dx, r.x + minSize, 1);
    w = nr - r.x;
  }
  if (handle.includes("n")) {
    const ny = clamp(r.y + dy, 0, r.y + r.h - minSize);
    y = ny;
    h = r.y + r.h - ny;
  }
  if (handle.includes("s")) {
    const nb = clamp(r.y + r.h + dy, r.y + minSize, 1);
    h = nb - r.y;
  }
  return { x, y, w, h };
}

// moveCropHandle moves one handle in the fractions of the page. A handle on
// an edge moves the whole frame along the axis it cannot resize.
function moveCropHandle(handle, dx, dy) {
  if (!cropRect) return;
  if (dx !== 0) {
    if (handle.includes("w") || handle.includes("e")) {
      cropRect = resizeCrop(cropRect, handle, dx, 0);
    } else {
      cropRect = { ...cropRect, x: clamp(cropRect.x + dx, 0, 1 - cropRect.w) };
    }
  }
  if (dy !== 0) {
    if (handle.includes("n") || handle.includes("s")) {
      cropRect = resizeCrop(cropRect, handle, 0, dy);
    } else {
      cropRect = { ...cropRect, y: clamp(cropRect.y + dy, 0, 1 - cropRect.h) };
    }
  }
  updateCropFrame();
}

function onCropKey(e, handle) {
  if (e.ctrlKey || e.metaKey || e.altKey) return;
  const step = e.shiftKey ? 0.05 : 0.01;
  let dx = 0;
  let dy = 0;
  if (e.key === "ArrowLeft") dx = -step;
  else if (e.key === "ArrowRight") dx = step;
  else if (e.key === "ArrowUp") dy = -step;
  else if (e.key === "ArrowDown") dy = step;
  else return;
  e.preventDefault();
  e.stopPropagation();
  moveCropHandle(handle, dx, dy);
}

function boxCoords(point) {
  const c = editData.crop || { x: 0, y: 0, w: 1, h: 1 };
  if (!(c.w > 0 && c.h > 0)) return null;
  return { x: (point.x - c.x) / c.w, y: (point.y - c.y) / c.h };
}

function displayedBox(box) {
  let minX = Infinity;
  let minY = Infinity;
  let maxX = -Infinity;
  let maxY = -Infinity;
  for (const pt of box) {
    const p = boxCoords(pt);
    if (!p) return null;
    minX = Math.min(minX, p.x);
    maxX = Math.max(maxX, p.x);
    minY = Math.min(minY, p.y);
    maxY = Math.max(maxY, p.y);
  }
  const x = clamp(minX, 0, 1);
  const y = clamp(minY, 0, 1);
  const x2 = clamp(maxX, 0, 1);
  const y2 = clamp(maxY, 0, 1);
  if (x2 <= x || y2 <= y) return null;
  return { x, y, w: x2 - x, h: y2 - y };
}

function buildBlackOverlay(o) {
  o.replaceChildren();
  editData.boxes.forEach((box, i) => {
    const r = displayedBox(box);
    if (!r) return;
    const b = document.createElement("button");
    b.type = "button";
    b.className = "blackbox";
    b.dataset.box = String(i);
    b.setAttribute("aria-label", `Black box ${i + 1}`);
    b.classList.toggle("selected", i === selectedBox);
    placeRect(b, r);
    b.addEventListener("click", (e) => {
      e.stopPropagation();
      selectBox(i);
    });
    o.append(b);
  });
  suggestions.forEach((m, i) => {
    for (const r of m.boxes) {
      if (!(r.w > 0 && r.h > 0)) continue;
      const b = document.createElement("button");
      b.type = "button";
      b.className = "blackbox findbox";
      b.dataset.find = String(i);
      // The box is as small as the number, so its kind stands beside it.
      b.title = `Black out this ${m.kind}`;
      b.setAttribute("aria-label", b.title);
      placeRect(b, r);
      b.addEventListener("click", (e) => {
        e.stopPropagation();
        takeSuggestion(i);
      });
      o.append(b);
    }
  });
}

function paintSelection() {
  const o = editOverlay();
  if (!o) return;
  for (const b of o.querySelectorAll(".blackbox")) {
    if (b.dataset.find !== undefined) continue;
    b.classList.toggle("selected", Number(b.dataset.box) === selectedBox);
  }
  showToolButtons();
}

function selectBox(i) {
  selectedBox = i;
  paintSelection();
}

function buildCropFrameForTool() {
  const o = editOverlay();
  if (!o || viewerTool !== "crop") return;
  if (!$("crop-frame")) buildCropOverlay(o);
  else updateCropFrame();
}

function drawOverlay() {
  const o = editOverlay();
  if (!o) return;
  if (!viewerTool) {
    o.hidden = true;
    o.replaceChildren();
    return;
  }
  o.hidden = false;
  if (viewerTool === "crop") buildCropFrameForTool();
  else if (viewerTool === "black") buildBlackOverlay(o);
}

function beginDrag(e, kind, handle, el) {
  const pageEl = $("viewer-page");
  if (!pageEl || !pictureStands()) return;
  const p = pointIn(e, pageEl.getBoundingClientRect());
  drag = {
    kind,
    handle,
    pointerId: e.pointerId,
    startX: p.x,
    startY: p.y,
    rect: kind === "black" ? null : { ...cropRect },
    temp: null,
  };
  if (el && el.setPointerCapture) {
    try {
      el.setPointerCapture(e.pointerId);
    } catch (err) {}
  }
  window.addEventListener("pointermove", onPointerMove);
  window.addEventListener("pointerup", onPointerUp);
  window.addEventListener("pointercancel", onPointerCancel);
}

function stopDrag() {
  window.removeEventListener("pointermove", onPointerMove);
  window.removeEventListener("pointerup", onPointerUp);
  window.removeEventListener("pointercancel", onPointerCancel);
  drag = null;
}

function rectBetween(x1, y1, x2, y2) {
  return {
    x: Math.min(x1, x2),
    y: Math.min(y1, y2),
    w: Math.abs(x2 - x1),
    h: Math.abs(y2 - y1),
  };
}

function onPointerMove(e) {
  if (!drag || e.pointerId !== drag.pointerId) return;
  const pageEl = $("viewer-page");
  if (!pageEl) return;
  const p = pointIn(e, pageEl.getBoundingClientRect());
  if (drag.kind === "black") {
    drag.rect = rectBetween(drag.startX, drag.startY, p.x, p.y);
    if (drag.temp) placeRect(drag.temp, drag.rect);
    return;
  }
  if (!cropRect) return;
  const dx = p.x - drag.startX;
  const dy = p.y - drag.startY;
  if (drag.kind === "crop-move") {
    const r = drag.rect;
    cropRect = {
      x: clamp(r.x + dx, 0, 1 - r.w),
      y: clamp(r.y + dy, 0, 1 - r.h),
      w: r.w,
      h: r.h,
    };
  } else {
    cropRect = resizeCrop(drag.rect, drag.handle, dx, dy);
  }
  updateCropFrame();
}

function onPointerUp(e) {
  if (!drag || e.pointerId !== drag.pointerId) return;
  const d = drag;
  stopDrag();
  if (d.kind !== "black") return;
  if (d.temp) d.temp.remove();
  if (d.rect && d.rect.w >= 0.005 && d.rect.h >= 0.005) sendBox(fractions(d.rect));
}

function onPointerCancel(e) {
  if (!drag || e.pointerId !== drag.pointerId) return;
  const d = drag;
  stopDrag();
  if (d.temp) d.temp.remove();
}

function startBlackDrag(e) {
  if (e.pointerType === "mouse" && e.button !== 0) return;
  e.preventDefault();
  if (boxBusy || takeBusy || editsHeld() || !editsReady() || !pictureStands()) return;
  selectedBox = -1;
  paintSelection();
  const o = editOverlay();
  if (!o) return;
  const temp = document.createElement("div");
  temp.className = "blackdrag";
  o.append(temp);
  beginDrag(e, "black", "", o);
  if (drag) drag.temp = temp;
}

function endEditTool() {
  if (drag && drag.temp) drag.temp.remove();
  stopDrag();
  viewerTool = "";
  viewerSrcOverride = null;
  cropRect = null;
  selectedBox = -1;
  suggestions = [];
  findAsked++;
  findBusy = false;
  takeBusy = false;
  showEditNote("");
  const o = editOverlay();
  if (o) {
    o.hidden = true;
    o.replaceChildren();
  }
  showToolButtons();
}

function startCrop() {
  const page = editPageNow();
  if (!page) return;
  if (viewerTool) endEditTool();
  viewerTool = "crop";
  toolView = viewStamp(page);
  viewerSrcOverride = rawEditURL(page);
  cropRect = null;
  selectedBox = -1;
  const o = editOverlay();
  if (o) {
    o.hidden = false;
    o.replaceChildren();
  }
  showToolButtons();
  refreshEdits(true); // draws the frame when the answer is there
  drawViewer();
}

function startBlack() {
  const page = editPageNow();
  if (!page) return;
  if (viewerTool) endEditTool();
  viewerTool = "black";
  toolView = viewStamp(page);
  viewerSrcOverride = null;
  selectedBox = -1;
  suggestions = [];
  const o = editOverlay();
  if (o) {
    o.hidden = false;
    o.replaceChildren();
  }
  showToolButtons();
  showEditNote("Drag over what has to go. Click a box to take it away again.");
  refreshEdits(true);
  drawViewer();
}

// applyCrop sends the frame, or with whole brings the whole page back, which
// takes the straightening off too.
async function applyCrop(whole = false) {
  if ((!whole && !cropRect) || editsHeld() || !editsReady()) return;
  const page = editPageNow();
  if (!page) return;
  const fields = new URLSearchParams({ file: page.file, view: page.view, ...(whole ? { whole: "true" } : fractions(cropRect)) });
  const ok = await editRequest(`/scan/${encodeURIComponent(page.id)}/page/${page.n}/crop`, fields);
  if (!ok) return;
  endEditTool();
  await refreshEdits(true);
  drawViewer();
}

// findEdge asks the server to find the edge of the sheet on the shown page
// and refreshes the page's edits when it answers.
async function findEdge() {
  const page = editPageNow();
  if (!page) return;
  if (viewerTool) endEditTool();
  const fields = new URLSearchParams({ file: page.file });
  try {
    const res = await post(`/scan/${encodeURIComponent(page.id)}/page/${page.n}/edge`, fields);
    const text = (await res.text()).trim();
    const cls = res.headers.get("X-Skra-Class") ?? (res.ok ? "" : "bad");
    if (!res.ok) {
      showEditNote(text || `skrá answered ${res.status}.`, cls);
      return;
    }
    if (cls) showEditNote(text, cls);
    else {
      showEditNote("");
      if (text) say(text, false);
    }
    await refreshEdits(true);
    drawViewer();
  } catch (err) {
    showEditNote("Could not reach skrá. Is it still running?", "bad");
  }
}

// splitPage asks how to cut the shown page, into two pages or the outside and
// inside of a folded sheet, and posts it. The view stays on the first half,
// which is page n still.
async function splitPage() {
  const page = editPageNow();
  if (!page) return;
  const imgs = document.querySelectorAll("#scan-job .pg .th img");
  const next = imgs[page.n];
  const inside = next ? new URL(next.getAttribute("src") || "", location.href).searchParams.get("f") ?? "" : "";
  const how = await confirmBox("Split the page?", "Split it into two pages, or the outside and inside of a folded sheet?",
    "split", "keep it whole", '[data-edit="split"]', [["two", "two pages"], ["folded", "folded sheet"]], "go");
  if (!how) return;
  const folded = how === "folded";
  const fields = new URLSearchParams({ file: page.file, folded: String(folded) });
  if (folded) fields.set("inside", inside);
  if (!(await editRequest(`/scan/${encodeURIComponent(page.id)}/page/${page.n}/split`, fields))) return;
  drawViewer();
}

// sendBox posts a new box, or one to remove. Only one is on its way at a time,
// and nothing stays selected meanwhile, so a second press removes no second box.
async function sendBox(fields) {
  const page = editPageNow();
  if (!page || boxBusy) return false;
  boxBusy = true;
  selectedBox = -1;
  paintSelection();
  const ok = await editRequest(`/scan/${encodeURIComponent(page.id)}/page/${page.n}/black`,
    new URLSearchParams({ file: page.file, view: page.view, ...fields }));
  if (ok) await refreshEdits(true);
  boxBusy = false;
  showToolButtons();
  if (viewerTool === "black") drawOverlay();
  return ok;
}

function removeBox(i) {
  if (editsHeld() || !editsReady()) return;
  const key = editData.keys?.[i];
  if (key) sendBox({ remove: key });
}

// findNumbers asks the server to find the IBANs, tax IDs and health insurance
// numbers on the shown page and draws them as suggestions over it. The answer
// holds no text of the numbers, only their kinds and boxes.
async function findNumbers() {
  const page = editPageNow();
  if (!page || viewerTool !== "black" || findBusy || takeBusy || boxBusy) return;
  const mine = ++findAsked;
  findBusy = true;
  showToolButtons();
  try {
    const res = await post(`/scan/${encodeURIComponent(page.id)}/page/${page.n}/find`,
      new URLSearchParams({ file: page.file, view: page.view }));
    const text = (await res.text()).trim();
    if (mine !== findAsked || viewerTool !== "black") return;
    const now = editPageNow();
    if (!now || viewStamp(now) !== toolView) return;
    if (!res.ok) {
      suggestions = [];
      showEditNote(text || `skrá answered ${res.status}.`, res.headers.get("X-Skra-Class") ?? "bad");
      return;
    }
    let data = null;
    try {
      data = JSON.parse(text);
    } catch (err) {
      suggestions = [];
      showEditNote("Could not read the answer from skrá. Try again.", "bad");
      return;
    }
    suggestions = [];
    for (const m of Array.isArray(data?.matches) ? data.matches : []) {
      if (!m || typeof m.kind !== "string" || !Array.isArray(m.boxes)) continue;
      const boxes = [];
      for (const r of m.boxes) {
        if (!r || typeof r !== "object") continue;
        const x = Number(r.x);
        const y = Number(r.y);
        const w = Number(r.w);
        const h = Number(r.h);
        if (![x, y, w, h].every(Number.isFinite) || !(w > 0 && h > 0)) continue;
        boxes.push({ x: clamp(x, 0, 1), y: clamp(y, 0, 1), w, h });
      }
      if (boxes.length) suggestions.push({ kind: m.kind, boxes });
    }
    if (!suggestions.length) {
      showEditNote("Found no IBAN, tax ID or health insurance number on this page. Look yourself too.");
    } else {
      showEditNote(`Found: ${suggestions.map((m) => m.kind).join(", ")}. Look yourself too.`);
    }
  } catch (err) {
    if (mine === findAsked) showEditNote("Could not reach skrá. Is it still running?", "bad");
  } finally {
    if (mine === findAsked) {
      findBusy = false;
      showToolButtons();
      if (viewerTool === "black") drawOverlay();
    }
  }
}

// takeSuggestion sends the boxes of one suggestion as black boxes one after
// another, through the same route a drawn box takes.
async function takeSuggestion(i) {
  if (takeBusy || boxBusy || findBusy || editsHeld() || !editsReady()) return;
  const m = suggestions[i];
  if (!m || viewerTool !== "black") return;
  takeBusy = true;
  showToolButtons();
  try {
    for (const box of m.boxes) {
      if (viewerTool !== "black") return;
      const page = editPageNow();
      if (!page || viewStamp(page) !== toolView) return;
      if (!(await sendBox(fractions(box)))) return;
    }
    const at = suggestions.indexOf(m);
    if (at >= 0) suggestions.splice(at, 1);
    if (viewerTool === "black") drawOverlay();
  } finally {
    takeBusy = false;
    showToolButtons();
  }
}

// takeAll sends every suggestion as black boxes one after another and stops
// at the first refusal, whose sentence is already shown.
async function takeAll() {
  if (takeBusy || boxBusy || findBusy || editsHeld() || !editsReady() || !suggestions.length) return;
  takeBusy = true;
  showToolButtons();
  try {
    while (suggestions.length) {
      if (viewerTool !== "black") return;
      const m = suggestions[0];
      for (const box of m.boxes) {
        if (viewerTool !== "black") return;
        const page = editPageNow();
        if (!page || viewStamp(page) !== toolView) return;
        if (!(await sendBox(fractions(box)))) return;
      }
      if (suggestions[0] === m) suggestions.shift();
      if (viewerTool === "black") drawOverlay();
    }
  } finally {
    takeBusy = false;
    showToolButtons();
  }
}

async function sendAngle(value) {
  if (angleBusy) return;
  const page = editPageNow();
  if (!page) return;
  const v = Math.round(clamp(value, -15, 15) * 10) / 10;
  angleBusy = true;
  showToolButtons();
  const fields = new URLSearchParams({ file: page.file, by: v.toFixed(1) });
  const ok = await editRequest(`/scan/${encodeURIComponent(page.id)}/page/${page.n}/straighten`, fields);
  angleBusy = false;
  // The answer may come when another page is shown, whose angle it is not.
  if (stillShown(page)) {
    const field = $("viewer-angle");
    if (ok) editData.straighten = v;
    if (field && (ok || editsReady())) field.value = editData.straighten.toFixed(1);
    if (ok) await refreshEdits(true);
  }
  showToolButtons();
}

function stepAngle(delta) {
  if (editsHeld() || !editsReady()) return;
  const field = $("viewer-angle");
  const typed = field ? parseFloat(field.value) : NaN;
  const base = Number.isFinite(typed) ? typed : editData.straighten;
  const v = Math.round(clamp(base + delta, -15, 15) * 10) / 10;
  if (field) field.value = v.toFixed(1);
  if (v !== editData.straighten) sendAngle(v);
}

function onAngleChange() {
  const field = $("viewer-angle");
  if (!field || editsHeld() || !editsReady()) return;
  const raw = parseFloat(field.value);
  if (!Number.isFinite(raw) || raw < -15 || raw > 15) {
    showEditNote("The angle must be a number from -15 to 15 degrees.", "bad");
    field.value = editData.straighten.toFixed(1);
    return;
  }
  const v = Math.round(raw * 10) / 10;
  field.value = v.toFixed(1);
  if (v !== editData.straighten) sendAngle(v);
}

// syncEditOverlay is called by viewer.js whenever the shown page changes.
function syncEditOverlay() {
  if (!viewerAt) return;
  const page = editPageNow();
  if (!page) return;
  if (viewerTool && viewStamp(page) !== toolView) {
    // Another page, or this one turned or cropped, here or in another tab: the
    // frame and the selection belong to what was there before.
    endEditTool();
    showEditNote("The page has changed, so the tool was closed.");
    drawViewer();
    return;
  }
  refreshEdits();
  if (!viewerTool) {
    const o = editOverlay();
    if (o && !o.hidden) {
      o.hidden = true;
      o.replaceChildren();
    }
  } else {
    drawOverlay();
  }
  showToolButtons();
}

if ($("viewer-tools")) {
  $("viewer-tools").addEventListener("click", (e) => {
    const b = e.target.closest("[data-edit]");
    if (!b || b.disabled) return;
    const act = b.dataset.edit;
    if (act === "crop") {
      if (viewerTool === "crop") {
        endEditTool();
        drawViewer();
      } else startCrop();
    } else if (act === "black") {
      if (viewerTool === "black") {
        endEditTool();
        drawViewer();
      } else startBlack();
    } else if (act === "edge") findEdge();
    else if (act === "split") splitPage();
    else if (act === "apply") applyCrop();
    else if (act === "whole") applyCrop(true);
    else if (act === "unblack") removeBox(selectedBox);
    else if (act === "find") findNumbers();
    else if (act === "takeall") takeAll();
    else if (act === "cancel") {
      endEditTool();
      drawViewer();
    } else if (act === "angle") stepAngle(Number(b.dataset.by));
  });
  $("viewer-angle")?.addEventListener("change", onAngleChange);
  editOverlay()?.addEventListener("pointerdown", (e) => {
    if (viewerTool !== "black") return;
    if (e.target.closest(".blackbox")) return;
    startBlackDrag(e);
  });
  document.addEventListener("keydown", (e) => {
    if (!viewerAt || !viewerTool || !$("dialog").hidden || presetOpen() || e.ctrlKey || e.metaKey || e.altKey) return;
    if (e.key === "Escape") {
      e.preventDefault();
      endEditTool();
      drawViewer();
      return;
    }
    if (viewerTool === "black" && selectedBox >= 0 && (e.key === "Delete" || e.key === "Backspace")) {
      e.preventDefault();
      removeBox(selectedBox);
    }
  });
  showToolButtons();
}
