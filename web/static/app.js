/* FaceSearch — vanilla JS (no dependencies) */
(function () {
  "use strict";

  /* ---------- theme toggle (light/dark) ---------- */
  var themeBtn = document.getElementById("theme-toggle");
  function syncThemeIcons() {
    var dark = document.documentElement.classList.contains("dark");
    var moon = document.getElementById("icon-moon"), sun = document.getElementById("icon-sun");
    if (moon && sun) { moon.classList.toggle("hidden", dark); sun.classList.toggle("hidden", !dark); }
  }
  if (themeBtn) {
    themeBtn.addEventListener("click", function () {
      var root = document.documentElement;
      root.classList.toggle("dark");
      try { localStorage.setItem("fs_theme", root.classList.contains("dark") ? "dark" : "light"); } catch (e) {}
      syncThemeIcons();
    });
  }
  syncThemeIcons();

  var csrfMeta = document.querySelector('meta[name="csrf"]');
  function csrf() { return csrfMeta ? csrfMeta.content : ""; }

  /* ---------- bounding-box overlays ---------- */
  function drawBoxes(img) {
    var raw = img.getAttribute("data-bboxes");
    if (!raw) return;
    let boxes;
    try { boxes = JSON.parse(raw); } catch (e) { return; }
    if (!Array.isArray(boxes)) return;
    var wrap = img.parentElement;
    function place() {
      var scale = img.clientWidth / (img.naturalWidth || img.clientWidth);
      wrap.querySelectorAll(".bbox").forEach(function (b) { b.remove(); });
      boxes.forEach(function (bb) {
        if (!Array.isArray(bb) || bb.length < 4) return;
        var d = document.createElement("div");
        d.className = "bbox";
        d.style.left = (bb[0] * scale) + "px";
        d.style.top = (bb[1] * scale) + "px";
        d.style.width = (bb[2] * scale) + "px";
        d.style.height = (bb[3] * scale) + "px";
        wrap.appendChild(d);
      });
    }
    if (img.complete && img.naturalWidth) place();
    else {
      img.addEventListener("load", place, { once: true });
      window.addEventListener("resize", function onR() { place(); }, { passive: true });
    }
  }
  document.querySelectorAll("img[data-bboxes]").forEach(drawBoxes);

  /* ---------- tag / untag faces (fetch + CSRF header) ---------- */
  var tagLabel = null, untagLabel = null, flagLabel = null;
  document.querySelectorAll("[data-tagface]").forEach(function (b) {
    if (b.getAttribute("data-on") === "0" && !tagLabel) tagLabel = b.textContent.trim();
    if (b.getAttribute("data-on") === "1" && !untagLabel) untagLabel = b.textContent.trim();
  });
  var existingFlag = document.querySelector(".face-chip .tag-flag");
  if (existingFlag) flagLabel = existingFlag.textContent.trim();

  async function toggleTag(btn) {
    var faceId = btn.getAttribute("data-tagface");
    var on = btn.getAttribute("data-on") === "1";
    var method = on ? "DELETE" : "POST";
    try {
      var r = await fetch("/faces/" + encodeURIComponent(faceId) + "/tag", {
        method: method,
        headers: { "X-CSRF-Token": csrf(), "Accept": "application/json", "X-Requested-With": "fetch" },
      });
      if (!r.ok) throw new Error(r.status);
      var chip = btn.closest(".face-chip");
      if (chip) chip.classList.toggle("tagged", !on);
      btn.setAttribute("data-on", on ? "0" : "1");
      btn.className = "btn btn-sm " + (on ? "btn-tonal" : "btn-outlined");
      var flag = chip ? chip.querySelector(".tag-flag") : null;
      if (!on) {
        // became tagged: swap label, show flag
        if (untagLabel) btn.textContent = untagLabel;
        if (chip && !flag) {
          var s = document.createElement("span");
          s.className = "tag-flag";
          s.textContent = flagLabel || "";
          chip.insertBefore(s, btn);
        }
      } else {
        // became untagged: swap label back, drop flag
        if (tagLabel) btn.textContent = tagLabel;
        if (flag) flag.remove();
      }
    } catch (e) {
      alert("Tag update failed — please reload.");
    }
  }
  document.querySelectorAll("[data-tagface]").forEach(function (b) {
    b.addEventListener("click", function () { toggleTag(b); });
  });

  /* ---------- confirm forms ---------- */
  document.querySelectorAll("form.confirm-form").forEach(function (f) {
    f.addEventListener("submit", function (ev) {
      var msg = f.getAttribute("data-confirm") ||
        (document.querySelector('meta[name="confirm-delete"]') || {}).content || "Are you sure?";
      if (!window.confirm(msg)) ev.preventDefault();
    });
  });

  /* ---------- folder picker toggle (case detail upload) ---------- */
  var pf = document.getElementById("pickfolder");
  var upf = document.getElementById("upfiles");
  if (pf && upf) {
    pf.addEventListener("click", function () {
      if (!upf.hasAttribute("webkitdirectory")) {
        upf.setAttribute("webkitdirectory", "");
        upf.setAttribute("directory", "");
      } else {
        upf.removeAttribute("webkitdirectory");
        upf.removeAttribute("directory");
      }
      upf.click();
    });
  }

  /* ---------- search page: source radios + face picker ---------- */
  var srcRadios = document.querySelectorAll('input[name="source"]');
  var existingBox = document.getElementById("existing-box");
  var probeBox = document.getElementById("probe-box");
  function syncSource() {
    var v = (document.querySelector('input[name="source"]:checked') || {}).value;
    if (v === "existing") {
      if (existingBox) existingBox.style.display = "";
      if (probeBox) probeBox.style.display = "none";
    } else {
      if (existingBox) existingBox.style.display = "none";
      if (probeBox) probeBox.style.display = "";
    }
  }
  srcRadios.forEach(function (r) { r.addEventListener("change", syncSource); });
  syncSource();

  var searchForm = document.getElementById('searchform');
  if (searchForm) {
    searchForm.addEventListener('submit', function (e) {
      var v = (document.querySelector('input[name="source"]:checked') || {}).value;
      if (v === 'existing') {
        var pf = document.getElementById('picked-face');
        if (!pf || !pf.value) { e.preventDefault(); alert('Select a face first.'); return; }
      } else {
        var probe = document.getElementById('probe-file');
        if (!probe || !probe.files || !probe.files.length) { e.preventDefault(); alert('Select a probe image first.'); return; }
      }
      var checked = searchForm.querySelectorAll('input[name="case_ids"]:checked');
      if (!checked.length) { e.preventDefault(); alert('Select at least one case to search in.'); return; }
    });
  }

  var pickerCase = document.getElementById("picker-case");
  var pickerFaces = document.getElementById("picker-faces");
  var pickedFace = document.getElementById("picked-face");
  if (pickerCase && pickerFaces && pickedFace) {
    async function loadPicker() {
      var cid = pickerCase.value;
      // keep scope checkbox in sync with the picked case
      if (cid) {
        document.querySelectorAll('input[name="case_ids"]').forEach(function (cb) { if (cb.value === cid) cb.checked = true; });
      }
      pickerFaces.innerHTML = "";
      pickedFace.value = "";
      if (!cid) return;
      try {
        var r = await fetch("/faces-picker?case_id=" + encodeURIComponent(cid), { headers: { "Accept": "application/json" } });
        if (!r.ok) throw new Error(r.status);
        var faces = await r.json();
        faces.slice(0, 60).forEach(function (f) {
          var d = document.createElement("div");
          d.className = "picker-item relative rounded-eds overflow-hidden border cursor-pointer transition hover:shadow-eds-hover";
          d.style.borderColor = "rgb(var(--c-outline-variant))";
          d.title = f.file + " (" + f.score.toFixed(3) + ")";
          var img = document.createElement("img");
          img.src = "/img/" + encodeURIComponent(f.img);
          img.loading = "lazy";
          img.className = "w-full h-auto block";
          img.setAttribute("data-bboxes", JSON.stringify([[f.bx, f.by, f.bw, f.bh]]));
          d.appendChild(img);
          d.addEventListener("click", function () {
            pickerFaces.querySelectorAll(".picker-item").forEach(function (x) { x.classList.remove("selected"); x.style.outline = ""; });
            d.classList.add("selected");
            d.style.outline = "2px solid rgb(var(--c-accent))";
            pickedFace.value = f.id;
            var pbox = document.getElementById("picked-face-box");
            var pimg = document.getElementById("picked-face-img");
            if (pbox && pimg) {
              pimg.src = "/img/" + encodeURIComponent(f.img);
              pimg.setAttribute("data-bboxes", JSON.stringify([[f.bx, f.by, f.bw, f.bh]]));
              pbox.style.display = "";
              requestAnimationFrame(function () { drawBoxes(pimg); });
            }
          });
          pickerFaces.appendChild(d);
        });
        // draw boxes on the newly added thumbnails
        requestAnimationFrame(function () {
          pickerFaces.querySelectorAll("img[data-bboxes]").forEach(drawBoxes);
        });
      } catch (e) { /* ignore */ }
    }
    pickerCase.addEventListener("change", loadPicker);
    if (pickerCase.value) loadPicker(); // preselected case (from ?face_id= link)
  }

  /* ---------- search page: live preview of the selected probe file ---------- */
  var probeFile = document.getElementById("probe-file");
  if (probeFile) {
    var probePrev = document.getElementById("probe-preview");
    var prevImg = document.getElementById("probe-preview-img");
    var prevName = document.getElementById("probe-preview-name");
    var prevURL = null;
    probeFile.addEventListener("change", function () {
      if (prevURL) URL.revokeObjectURL(prevURL);
      var f = probeFile.files && probeFile.files[0];
      if (!f || !probePrev) return;
      prevURL = URL.createObjectURL(f);
      prevImg.src = prevURL;
      prevName.textContent = f.name + " (" + (f.size / 1048576).toFixed(1) + " MB)";
      probePrev.style.display = "flex";
    });
  }

  /* ---------- results page: cutoff slider ---------- */
  var cutoff = document.getElementById("cutoff");
  if (cutoff) {
    var valEl = document.getElementById("cutoff-val");
    var dlScore = document.getElementById("dl-score");
    function applyCutoff() {
      var v = parseFloat(cutoff.value);
      if (valEl) valEl.textContent = v.toFixed(2);
      if (dlScore) {
        var u = new URL(dlScore.href, location.origin);
        u.searchParams.set("min_score", v.toFixed(2));
        dlScore.href = u.toString();
      }
      document.querySelectorAll(".hit-card").forEach(function (card) {
        var s = parseFloat(card.getAttribute("data-score") || "0");
        card.classList.toggle("dimmed", s < v);
      });
    }
    cutoff.addEventListener("input", applyCutoff);
    applyCutoff();
  }

  /* ---------- copy token ---------- */
  var copyBtn = document.getElementById("copytok");
  if (copyBtn) {
    copyBtn.addEventListener("click", function () {
      var t = copyBtn.getAttribute("data-tok") || "";
      navigator.clipboard.writeText(t).then(function () {
        copyBtn.textContent = "✓";
        setTimeout(function () { copyBtn.textContent = "⧉"; }, 1500);
      });
    });
  }

  /* ---------- case detail: upload progress + indexing progress polling ---------- */
  var prog = document.getElementById("progress");
  var uploadForm = document.getElementById("upload-form");
  var upBox = document.getElementById("upload-progress");
  var upBar = document.getElementById("upload-progress-bar");
  var upText = document.getElementById("upload-progress-text");
  var upNote = document.getElementById("upload-progress-note");
  var upSubmit = document.getElementById("upload-submit");

  function fmtBytes(n) {
    if (n < 1024) return n + " B";
    var u = ["KB", "MB", "GB"], i = -1;
    do { n = n / 1024; i++; } while (n >= 1024 && i < u.length - 1);
    return n.toFixed(n >= 10 ? 1 : 2) + " " + u[i];
  }

  function showIndexingProgress(d) {
    if (!prog) return;
    prog.classList.remove("hidden");
    var pbar = document.getElementById("progress-bar");
    var ptxt = document.getElementById("progress-text");
    var pmeta = document.getElementById("progress-meta");
    var plabel = document.getElementById("progress-label");
    var stopForm = document.getElementById("stop-form");
    var resumeForm = document.getElementById("resume-form");
    var total = (d && d.image_count) || 0;
    var done = (d && d.processed_count) || 0;
    var pending = (d && d.pending_count) || 0;
    var fail = (d && d.failed_count) || 0;
    var pct = total ? Math.round((done / total) * 100) : 0;
    if (pbar) pbar.style.width = pct + "%";
    if (ptxt) ptxt.textContent = done + " / " + total + " (" + pct + "%)";
    if (plabel) {
      if (d && d.status === "stopped") plabel.textContent = plabel.getAttribute("data-stopped") || plabel.textContent;
      else plabel.textContent = plabel.getAttribute("data-processing") || plabel.textContent;
    }
    if (pmeta) {
      var pendingLabel = (prog && prog.getAttribute('data-pending-label')) || 'pending';
      var failedLabel = (prog && prog.getAttribute('data-failed-label')) || 'failed';
      var parts = [];
      if (pending > 0) parts.push(pending + " " + pendingLabel);
      if (fail > 0) parts.push(fail + " " + failedLabel);
      pmeta.textContent = parts.join(" · ");
      if (fail > 0) pmeta.style.color = "rgb(var(--c-error))";
    }
    if (stopForm) stopForm.classList.toggle("hidden", !(d && d.status === "processing"));
    if (resumeForm) resumeForm.classList.toggle("hidden", !(d && d.status === "stopped" && pending > 0));
  }

  function startIndexingPoll(caseId) {
    if (!caseId) return;
    var stopped = false;
    function tick() {
      if (stopped) return;
      fetch("/case/" + encodeURIComponent(caseId) + "/status", { headers: { "Accept": "application/json" } })
        .then(function (r) { if (!r.ok) throw new Error(r.status); return r.json(); })
        .then(function (d) {
          showIndexingProgress(d);
          if (d.status === "ready" || d.status === "error") { location.reload(); return; }
          if (d.status === "stopped") { location.reload(); return; }
          setTimeout(tick, 2000);
        })
        .catch(function () { setTimeout(tick, 5000); });
    }
    tick();
  }

  if (prog && prog.getAttribute("data-status") === "processing") {
    startIndexingPoll(prog.getAttribute("data-case-id"));
  }

  // Prevent browser from navigating away when files are dropped outside the zone.
  document.addEventListener('dragover', function (e) { if (e.dataTransfer && e.dataTransfer.types && Array.prototype.indexOf.call(e.dataTransfer.types, 'Files') !== -1) { e.preventDefault(); } });
  document.addEventListener('drop', function (e) { if (dropZone && e.dataTransfer && e.dataTransfer.types && Array.prototype.indexOf.call(e.dataTransfer.types, 'Files') !== -1 && !dropZone.contains(e.target)) { e.preventDefault(); } });

  // Drag-and-drop upload area
  var dropZone = document.getElementById('drop-zone');
  var dropZoneFiles = document.getElementById('drop-zone-files');
  function setDropFiles(files) {
    if (!files || !files.length) return;
    try {
      var dt = new DataTransfer();
      for (var i = 0; i < files.length; i++) dt.items.add(files[i]);
      if (upf) upf.files = dt.files;
    } catch (e) { /* DataTransfer not supported; fall back to native input */ }
    if (dropZoneFiles) {
      var names = [];
      for (var j = 0; j < files.length && j < 3; j++) names.push(files[j].name);
      var extra = files.length > 3 ? " +" + (files.length - 3) : "";
      dropZoneFiles.textContent = files.length + " file(s): " + names.join(", ") + extra;
    }
  }
  if (upf) {
    upf.addEventListener('change', function () { if (upf.files && upf.files.length) setDropFiles(upf.files); });
  }
  if (dropZone) {
    ['dragenter','dragover'].forEach(function (evt) {
      dropZone.addEventListener(evt, function (e) { e.preventDefault(); e.stopPropagation(); dropZone.style.borderColor = 'rgb(var(--c-accent))'; dropZone.style.background = 'rgb(var(--c-accent) / 0.06)'; });
    });
    ['dragleave','drop'].forEach(function (evt) {
      dropZone.addEventListener(evt, function (e) { e.preventDefault(); e.stopPropagation(); dropZone.style.borderColor = 'rgb(var(--c-outline-variant))'; dropZone.style.background = 'rgb(var(--c-surface-container-low))'; });
    });
    dropZone.addEventListener('drop', function (e) {
      var files = e.dataTransfer && e.dataTransfer.files;
      if (files && files.length) setDropFiles(files);
    });
    // also allow clicking the drop zone to open file picker
    dropZone.addEventListener('click', function (e) {
      if (e.target && e.target.id === 'upfiles') return;
      if (upf) upf.click();
    });
    dropZone.addEventListener('keydown', function (e) {
      if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); if (upf) upf.click(); }
    });
  }

  // Upload via XHR so we can show a real upload progress bar.
  if (uploadForm && upBox && upBar && upText) {
    uploadForm.addEventListener("submit", function (ev) {
      var input = document.getElementById("upfiles");
      if (!input || !input.files || input.files.length === 0) return; // let browser validation handle
      ev.preventDefault();
      var caseId = (prog && prog.getAttribute("data-case-id")) || (function(){ var m = uploadForm.action.match(/\/case\/([^/]+)\/upload/); return m?m[1]:""; })();
      var fd = new FormData(uploadForm);
      var xhr = new XMLHttpRequest();
      upBox.classList.remove("hidden");
      upBar.style.width = "0%";
      upText.textContent = "0%";
      if (upNote) upNote.textContent = "";
      if (upSubmit) upSubmit.disabled = true;

      xhr.upload.addEventListener("progress", function (e) {
        if (!e.lengthComputable) return;
        var pct = Math.round((e.loaded / e.total) * 100);
        upBar.style.width = pct + "%";
        upText.textContent = pct + "% (" + fmtBytes(e.loaded) + " / " + fmtBytes(e.total) + ")";
      });
      xhr.addEventListener("load", function () {
        if (upSubmit) upSubmit.disabled = false;
        if (xhr.status >= 200 && xhr.status < 300) {
          upBar.style.width = "100%";
          upText.textContent = "100%";
          try {
            var resp = JSON.parse(xhr.responseText);
            var accepted = (resp && resp.accepted) || 0;
            var rejected = (resp && resp.rejected) || 0;
            var note = (upBox.getAttribute('data-done') || "Upload complete. Indexing started.");
            var skippedTpl = (upBox.getAttribute('data-skipped') || "{n} file(s) skipped (not a supported image).");
            var noneValid = (upBox.getAttribute('data-none-valid') || "No valid images were uploaded.");
            if (rejected > 0) note += " " + skippedTpl.replace("{n}", String(rejected));
            if (accepted === 0 && rejected > 0) note = skippedTpl.replace("{n}", String(rejected)) + " " + noneValid;
            if (upNote) upNote.textContent = note;
            if (accepted > 0) {
              setTimeout(function () { startIndexingPoll(caseId); }, 300);
              setTimeout(function () { location.reload(); }, 1200);
            }
          } catch (e) {
            if (upNote) upNote.textContent = (upBox.getAttribute('data-done') || "Upload complete.");
            location.reload();
          }
        } else {
          var msg = "Upload failed (" + xhr.status + ")";
          try {
            var err = JSON.parse(xhr.responseText);
            if (err && err.error) msg = err.error;
            if (err && err.rejected) msg += " (" + err.rejected + " file(s) skipped)";
          } catch (e2) {}
          if (upNote) upNote.textContent = msg;
          upText.textContent = "Error";
          upBar.style.width = "0%";
        }
      });
      xhr.addEventListener("error", function (e) {
        if (upSubmit) upSubmit.disabled = false;
        console.error("upload xhr error", e, "status=", xhr.status);
        if (upNote) upNote.textContent = "Network error during upload (connection lost). Please check server logs and try again.";
        upText.textContent = "Error";
      });
      xhr.addEventListener("abort", function () {
        if (upSubmit) upSubmit.disabled = false;
        if (upNote) upNote.textContent = "Upload aborted.";
        upText.textContent = "Aborted";
      });
      xhr.open("POST", uploadForm.action);
      xhr.setRequestHeader("Accept", "application/json");
      xhr.setRequestHeader("X-Requested-With", "fetch");
      xhr.setRequestHeader("X-CSRF-Token", csrf());
      xhr.send(fd);
    });
  }

  /* ---------- dashboard auto-refresh while ANY case is processing (5 s) ---------- */
  if (document.querySelector(".badge-processing")) {
    setTimeout(function () { location.reload(); }, 5000);
  }
})();
