// SPDX-License-Identifier: AGPL-3.0-or-later
"use strict";

// --- moving pages in the strip ---
// A page is dragged to its new place, with a mark where it lands, or moved one
// place with Alt+Left and Alt+Right while its button has the focus, which
// stays on the page after the strip is drawn again. A page never moves while a
// scan runs or a save or discard is on its way.
let dragPage = null;
let pageBusy = false;
let focusFile = ""; // the page to focus again once the strip is drawn

function movable() {
  return !scanRunning && !scanHeld && !pageBusy;
}

function pageFile(pg) {
  const src = pg.querySelector("img")?.getAttribute("src") ?? "";
  return new URL(src, location.href).searchParams.get("f") ?? "";
}

function focusPageFile() {
  if (!focusFile) return;
  const pg = [...document.querySelectorAll("#scan-job .strip .pg")].find((p) => pageFile(p) === focusFile);
  if (!pg) return;
  pg.querySelector(".th")?.focus();
  focusFile = "";
}

if ($("scan-job")) {
  new MutationObserver(focusPageFile).observe($("scan-job"), { childList: true });
}

async function moveOrder(id, files, n, keepFocus = "") {
  if (!id || pageBusy) return;
  pageBusy = true;
  if (keepFocus) focusFile = keepFocus;
  const form = new URLSearchParams({ files: files.join(",") });
  if (n) form.set("n", String(n));
  let ok = false;
  try {
    ok = await send(`/scan/${encodeURIComponent(id)}/order`, form, null);
  } catch (err) {
    ok = false;
  } finally {
    pageBusy = false;
  }
  if (!ok) {
    focusFile = "";
    return;
  }
  if (keepFocus) setTimeout(() => {
    if (focusFile === keepFocus) focusFile = "";
  }, 3000);
}

function clearDropMark() {
  for (const pg of document.querySelectorAll("#scan-job .strip .pg.drop-before, #scan-job .strip .pg.drop-after")) {
    pg.classList.remove("drop-before", "drop-after");
  }
}

// dropPlace says which page the pointer is over and whether the dragged page
// goes after it, or the nearest page when the pointer lies between them.
function dropPlace(strip, x, y) {
  const pages = [...strip.querySelectorAll(".pg")].filter((p) => p !== dragPage);
  if (!pages.length) return null;
  let best = null;
  let bestDist = Infinity;
  for (const pg of pages) {
    const r = pg.getBoundingClientRect();
    if (x >= r.left && x <= r.right && y >= r.top && y <= r.bottom) return { pg, after: x > r.left + r.width / 2 };
    const dist = (x - (r.left + r.width / 2)) ** 2 + (y - (r.top + r.height / 2)) ** 2;
    if (dist < bestDist) {
      bestDist = dist;
      best = pg;
    }
  }
  const r = best.getBoundingClientRect();
  let after;
  if (y > r.bottom) after = true;
  else if (y < r.top) after = false;
  else if (x < r.left) after = false;
  else if (x > r.right) after = true;
  else after = x > r.left + r.width / 2;
  return { pg: best, after };
}

document.addEventListener("dragstart", (e) => {
  const pg = e.target.closest?.("#scan-job .strip .pg");
  if (!pg) return;
  if (!movable() || !$("scan-job") || !shownJob()) {
    e.preventDefault();
    return;
  }
  dragPage = pg;
  e.dataTransfer.effectAllowed = "move";
  e.dataTransfer.setData("text/plain", pageFile(pg));
  pg.classList.add("dragging");
});

document.addEventListener("dragover", (e) => {
  if (!dragPage) return;
  const strip = dragPage.closest(".strip");
  if (!strip || !strip.contains(e.target) || !movable()) return;
  e.preventDefault();
  e.dataTransfer.dropEffect = "move";
  clearDropMark();
  const place = dropPlace(strip, e.clientX, e.clientY);
  if (place) place.pg.classList.add(place.after ? "drop-after" : "drop-before");
});

document.addEventListener("drop", (e) => {
  if (!dragPage) return;
  const pg = dragPage;
  const strip = pg.closest(".strip");
  const place = strip ? dropPlace(strip, e.clientX, e.clientY) : null;
  dragPage = null;
  clearDropMark();
  pg.classList.remove("dragging");
  if (!strip || !strip.contains(e.target) || !movable()) return;
  e.preventDefault();
  const job = shownJob();
  if (!job) return;
  const pages = [...strip.querySelectorAll(".pg")];
  const from = pages.indexOf(pg);
  const rest = pages.filter((p) => p !== pg);
  let at = rest.length;
  if (place) {
    const i = rest.indexOf(place.pg);
    if (i >= 0) at = i + (place.after ? 1 : 0);
  }
  if (from < 0 || at === from) return;
  const files = rest.map(pageFile);
  files.splice(at, 0, pageFile(pg));
  const n = Number(pg.querySelector(".th")?.dataset.n) || from + 1;
  moveOrder(job.dataset.session, files, n);
});

document.addEventListener("dragend", (e) => {
  if (!dragPage) return;
  dragPage.classList.remove("dragging");
  dragPage = null;
  clearDropMark();
});

document.addEventListener("keydown", (e) => {
  if (!e.altKey || e.ctrlKey || e.metaKey || e.shiftKey) return;
  if (e.key !== "ArrowLeft" && e.key !== "ArrowRight") return;
  const th = e.target.closest?.("#scan-job .strip .pg .th");
  if (!th || !movable()) return;
  const pg = th.closest(".pg");
  const strip = pg.closest(".strip");
  const job = $("scan-job") && shownJob();
  if (!job || !strip) return;
  const pages = [...strip.querySelectorAll(".pg")];
  const i = pages.indexOf(pg);
  const j = i + (e.key === "ArrowLeft" ? -1 : 1);
  if (i < 0 || j < 0 || j >= pages.length) return;
  e.preventDefault();
  const moving = pageFile(pg);
  const files = pages.map(pageFile);
  files.splice(i, 1);
  files.splice(j, 0, moving);
  const n = Number(th.dataset.n) || i + 1;
  moveOrder(job.dataset.session, files, n, moving);
});
