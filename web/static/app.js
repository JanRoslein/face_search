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

  var pickerCase = document.getElementById("picker-case");
  var pickerFaces = document.getElementById("picker-faces");
  var pickedFace = document.getElementById("picked-face");
  if (pickerCase && pickerFaces && pickedFace) {
    async function loadPicker() {
      var cid = pickerCase.value;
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
            d.style.outline = "2px solid rgb(var(--c-primary))";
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

  /* ---------- progress polling (case detail) — 2 s interval, no full reloads ---------- */
  var prog = document.getElementById("progress");
  if (prog && prog.getAttribute("data-status") === "processing") {
    var caseId = prog.getAttribute("data-case-id");
    var pbar = document.getElementById("progress-bar");
    var ptxt = document.getElementById("progress-text");
    function tick() {
      fetch("/case/" + encodeURIComponent(caseId) + "/status", { headers: { "Accept": "application/json" } })
        .then(function (r) { if (!r.ok) throw new Error(r.status); return r.json(); })
        .then(function (d) {
          var total = d.image_count || 0, done = d.processed_count || 0;
          var pct = total ? Math.round((done / total) * 100) : 0;
          if (pbar) pbar.style.width = pct + "%";
          if (ptxt) {
            var fail = d.failed_count || 0;
            ptxt.textContent = done + " / " + total + " (" + pct + "%)" + (fail ? " · " + fail + " failed" : "");
          }
          if (d.status === "ready" || d.status === "error") { location.reload(); return; }
          setTimeout(tick, 2000);
        })
        .catch(function () { setTimeout(tick, 5000); }); // transient failure: back off, keep trying
    }
    tick();
  }

  /* ---------- dashboard auto-refresh while ANY case is processing (5 s) ---------- */
  if (document.querySelector(".badge-processing")) {
    setTimeout(function () { location.reload(); }, 5000);
  }
})();
