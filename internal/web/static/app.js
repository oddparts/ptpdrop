(function () {
  "use strict";

  const PRESETS = {
    flat: "",
    year: "{{ .Year }}",
    month: "{{ .Year }}/{{ .Month }}",
    date: "{{ .Year }}/{{ .Date }}",
    folder: "{{ .Folder }}",
    camera_year: "{{ .Camera }}/{{ .Year }}",
  };
  const EXAMPLES = {
    flat: { preset: "flat", dir: "", name: "{{ .Filename }}" },
    year: { preset: "year", dir: "{{ .Year }}", name: "{{ .Filename }}" },
    month: { preset: "month", dir: "{{ .Year }}/{{ .Month }}", name: "{{ .Filename }}" },
    date: { preset: "date", dir: "{{ .Year }}/{{ .Date }}", name: "{{ .Filename }}" },
    folder: { preset: "folder", dir: "{{ .Folder }}", name: "{{ .Filename }}" },
    stamp: { preset: "custom", dir: "", name: "{{ .Camera }}-{{ .Timestamp }}-{{ .Basename }}{{ .Ext }}" },
  };

  const cardEls = new Map();
  const cardManual = new Map();
  let lastSnapshot = null;

  function fmtBytes(n) {
    n = Number(n || 0);
    if (n >= 1e12) return (n / 1e12).toFixed(2) + " TB";
    if (n >= 1e9) return (n / 1e9).toFixed(2) + " GB";
    if (n >= 1e6) return (n / 1e6).toFixed(1) + " MB";
    if (n >= 1e3) return (n / 1e3).toFixed(1) + " KB";
    return n + " B";
  }

  function el(tag, cls, text) {
    const e = document.createElement(tag);
    if (cls) e.className = cls;
    if (text !== undefined && text !== null) e.textContent = String(text);
    return e;
  }

  function badgeClassForState(state) {
    switch (state) {
      case "idle": return "badge green";
      case "downloading": return "badge blue";
      case "pairing_required":
      case "paused": return "badge amber";
      case "mode_unsupported":
      case "storage_missing": return "badge red";
      default: return "badge neutral";
    }
  }

  async function api(path, method, body) {
    const opts = { method: method || "GET", headers: {} };
    if (body !== undefined) {
      opts.headers["Content-Type"] = "application/json";
      opts.body = JSON.stringify(body);
    }
    const r = await fetch("./api/" + path, opts);
    if (!r.ok) throw new Error("HTTP " + r.status);
    return r.json();
  }

  function makeCard(cam) {
    const root = el("div", "card");
    const head = el("div", "card-head");
    const titleWrap = el("div");
    const title = el("h2", "card-title", cam.name);
    const model = el("div", "card-sub", "");
    titleWrap.append(title, model);
    const badge = el("span", "badge neutral", "…");
    head.append(titleWrap, badge);

    const sub = el("div", "card-sub");
    const banner = el("div", "banner");
    banner.hidden = true;
    const bannerMsg = el("span");
    const bannerDetails = el("details");
    const summary = el("summary", "", "technical detail");
    const bannerPre = el("pre");
    bannerDetails.append(summary, bannerPre);
    banner.append(bannerMsg, bannerDetails);

    const progWrap = el("div", "progress-wrap");
    progWrap.hidden = true;
    const pFile = el("div", "progress-file");
    const pTrack = el("div", "bar-track");
    const pFill = el("div", "bar-fill");
    pTrack.append(pFill);
    const pMeta = el("div", "progress-meta");
    const pLeft = el("span");
    const pRight = el("span");
    pMeta.append(pLeft, pRight);
    progWrap.append(pFile, pTrack, pMeta);

    const stats = el("div", "stats");
    const stLine1 = el("div");
    const stLine2 = el("div");
    const stPartials = el("div");
    stats.append(stLine1, stLine2, stPartials);
    const lastBatch = el("div", "last-batch");
    const modeLine = el("div", "muted small");

    const actions = el("div", "actions");
    const bScan = el("button", "btn", "Scan now");
    bScan.type = "button";
    const bDl = el("button", "btn primary", "Download new");
    bDl.type = "button";
    const bPause = el("button", "btn subtle", "Pause");
    bPause.type = "button";
    actions.append(bScan, bDl, bPause);

    const msg = el("div", "action-msg");

    const recentDetails = el("details", "recent");
    const recentSummary = el("summary", "", "Recent uploads (0)");
    const recentList = el("ul", "recent-list");
    recentDetails.append(recentSummary, recentList);

    // Manual selection box.
    const mbox = el("div", "manual-box");
    mbox.hidden = true;
    const mbar = el("div", "manual-bar");
    const bFilterNew = el("button", "chip", "New only");
    bFilterNew.type = "button";
    const bFilterAll = el("button", "chip", "All");
    bFilterAll.type = "button";
    const bMRefresh = el("button", "chip", "Refresh list");
    bMRefresh.type = "button";
    const mCount = el("span", "muted small", "");
    mbar.append(bFilterNew, bFilterAll, bMRefresh, mCount);
    const mList = el("ul", "manual-files");
    const mPager = el("div", "manual-bar");
    const bPrev = el("button", "btn subtle", "Prev");
    const bNext = el("button", "btn subtle", "Next");
    bPrev.type = bNext.type = "button";
    const mPageText = el("span", "muted small", "");
    mPager.append(bPrev, bNext, mPageText);
    const mAct = el("div", "actions");
    const bMDl = el("button", "btn primary", "Download selected (0)");
    bMDl.type = "button";
    const bMForce = el("button", "btn subtle", "Re-download selected");
    bMForce.type = "button";
    mAct.append(bMDl, bMForce);
    mbox.append(mbar, mList, mPager, mAct);

    root.append(head, sub, banner, progWrap, stats, lastBatch, modeLine, actions, msg, recentDetails, mbox);
    document.getElementById("camera-grid").append(root);

    const mstate = {
      offset: 0, limit: 100, pendingOnly: true, selected: new Set(), forceArmedUntil: 0, lastTotal: 0,
    };
    cardManual.set(cam.name, mstate);

    const showMsg = (t) => { msg.textContent = t; setTimeout(() => { if (msg.textContent === t) msg.textContent = ""; }, 6000); };

    bScan.addEventListener("click", async () => {
      bScan.disabled = true;
      try { await api("cameras/" + encodeURIComponent(cam.name) + "/scan", "POST"); showMsg("Scan requested."); }
      catch (e) { showMsg("Scan failed: " + e.message); }
      finally { setTimeout(() => { bScan.disabled = false; }, 800); }
    });
    bDl.addEventListener("click", async () => {
      try { await api("cameras/" + encodeURIComponent(cam.name) + "/download", "POST", { all_new: true }); showMsg("Download started."); }
      catch (e) { showMsg("Download trigger failed: " + e.message); }
    });
    bPause.addEventListener("click", async () => {
      try {
        await api("cameras/" + encodeURIComponent(cam.name) + (bPause.dataset.paused === "1" ? "/resume" : "/pause"), "POST");
      } catch (e) { showMsg("Pause/resume failed: " + e.message); }
    });

    bFilterNew.addEventListener("click", () => { mstate.pendingOnly = true; mstate.offset = 0; loadManualFiles(cam.name); });
    bFilterAll.addEventListener("click", () => { mstate.pendingOnly = false; mstate.offset = 0; loadManualFiles(cam.name); });
    bMRefresh.addEventListener("click", () => loadManualFiles(cam.name));
    bPrev.addEventListener("click", () => { mstate.offset = Math.max(0, mstate.offset - mstate.limit); loadManualFiles(cam.name); });
    bNext.addEventListener("click", () => {
      if (mstate.offset + mstate.limit < mstate.lastTotal) mstate.offset += mstate.limit;
      loadManualFiles(cam.name);
    });
    bMDl.addEventListener("click", async () => {
      if (mstate.selected.size === 0) return;
      await api("cameras/" + encodeURIComponent(cam.name) + "/download", "POST", { handles: Array.from(mstate.selected), force: false });
      mstate.selected.clear();
      showMsg("Selected download queued.");
      setTimeout(() => loadManualFiles(cam.name), 800);
    });
    bMForce.addEventListener("click", async () => {
      if (mstate.selected.size === 0) return;
      const now = Date.now();
      if (now > mstate.forceArmedUntil) {
        mstate.forceArmedUntil = now + 5000;
        bMForce.textContent = "Click again to confirm re-download (timestamp names)";
        setTimeout(() => { bMForce.textContent = "Re-download selected"; }, 5000);
        return;
      }
      mstate.forceArmedUntil = 0;
      bMForce.textContent = "Re-download selected";
      await api("cameras/" + encodeURIComponent(cam.name) + "/download", "POST", { handles: Array.from(mstate.selected), force: true });
      mstate.selected.clear();
      showMsg("Force re-download queued (no files overwritten).");
    });

    cardEls.set(cam.name, {
      root, model, badge, sub, banner, bannerMsg, bannerPre, bannerDetails,
      progWrap, pFile, pFill, pLeft, pRight, stLine1, stLine2, stPartials, lastBatch, modeLine,
      bPause, recentSummary, recentList, recentSig: "", mbox,
    });
    if (cam.mode === "manual") loadManualFiles(cam.name);
  }

  async function loadManualFiles(name) {
    const st = cardManual.get(name);
    if (!st) return;
    try {
      const res = await api("cameras/" + encodeURIComponent(name) + "/objects?limit=" + st.limit +
        "&offset=" + st.offset + (st.pendingOnly ? "&pending=1" : ""));
      st.lastTotal = res.total || 0;
      renderManualList(name, res);
    } catch (e) { /* keep old list on transient error */ }
  }

  function renderManualList(name, data) {
    const st = cardManual.get(name);
    const card = cardEls.get(name);
    if (!st || !card) return;
    card.mbox.querySelector(".manual-bar .muted").textContent = (data.total || 0) + " files";
    mPageTextSet(card, data);
    const ul = card.mbox.querySelector(".manual-files");
    ul.textContent = "";
    (data.items || []).forEach((it) => {
      const li = el("li");
      const cb = document.createElement("input");
      cb.type = "checkbox";
      cb.checked = st.selected.has(it.handle);
      cb.addEventListener("change", () => {
        if (cb.checked) st.selected.add(it.handle); else st.selected.delete(it.handle);
        const btn = card.mbox.querySelector(".btn.primary");
        if (btn) btn.textContent = "Download selected (" + st.selected.size + ")";
      });
      const fn = el("span", "fname", it.filename);
      const sz = el("span", "muted", fmtBytes(it.size));
      const tag = el("span", "tag " + (it.status === "new" ? "new" : ""), it.status);
      li.append(cb, fn, sz, tag);
      ul.append(li);
    });
    const btn = card.mbox.querySelector(".btn.primary");
    if (btn) btn.textContent = "Download selected (" + st.selected.size + ")";
  }

  function mPageTextSet(card, data) {
    const spans = card.mbox.querySelectorAll(".manual-bar .muted");
    if (spans.length > 1) {
      spans[spans.length - 1].textContent = "Page " + (Math.floor(data.offset / data.limit) + 1) +
        " (" + (data.total ? (data.offset + 1) + "–" + Math.min(data.offset + data.limit, data.total) : "0") + ")";
    }
  }

  function updateSnapshot(snap) {
    lastSnapshot = snap;
    const cams = snap.cameras || [];
    let activeDl = 0, attention = 0, idle = 0;
    cams.forEach((c) => {
      if (c.state === "downloading") activeDl++;
      if (["pairing_required", "mode_unsupported", "storage_missing"].includes(c.state)) attention++;
      if (c.state === "idle") idle++;
    });
    const overall = document.getElementById("overall-pill");
    if (attention > 0) { overall.textContent = attention + " camera(s) need attention"; overall.className = "pill amber"; }
    else if (activeDl > 0) { overall.textContent = "Downloading…"; overall.className = "pill blue"; }
    else if (cams.length && idle === cams.length) { overall.textContent = "Up to date"; overall.className = "pill green"; }
    else { overall.textContent = "Waiting for cameras"; overall.className = "pill neutral"; }

    document.getElementById("storage-free").textContent = snap.storage_free_bytes ? ("storage free: " + fmtBytes(snap.storage_free_bytes)) : "";

    cams.forEach((c) => {
      if (!cardEls.has(c.name)) makeCard(c);
      const r = cardEls.get(c.name);
      r.model.textContent = c.model || c.ip;
      r.badge.textContent = c.state_label || c.state;
      r.badge.className = badgeClassForState(c.state);
      r.sub.textContent = c.ip + " · last seen " + (c.last_seen || "never");
      r.modeLine.textContent = "Mode: " + (c.mode_description || c.mode);
      r.stLine1.textContent = "this session: " + c.session_files + " files (" + fmtBytes(c.session_bytes) + ")";
      r.stLine2.textContent = "uploaded by ptpdrop: " + c.lifetime_files + " files (" + fmtBytes(c.lifetime_bytes) + ") · last file " + (c.last_seen ? c.last_seen.split(" ")[1] : "—");
      r.stPartials.textContent = c.resumable_partials > 0 ? c.resumable_partials + " resumable partial(s)" : "";

      if (c.last_error) {
        r.banner.hidden = false;
        r.bannerMsg.textContent = c.last_error;
        if (c.last_error_detail) {
          r.bannerDetails.style.display = "block";
          r.bannerPre.textContent = c.last_error_detail;
        } else {
          r.bannerDetails.style.display = "none";
        }
      } else {
        r.banner.hidden = true;
      }

      if (c.active_file) {
        r.progWrap.hidden = false;
        r.pFile.textContent = c.active_file.name;
        const pct = c.active_file.total_bytes > 0 ? Math.min(100, (100 * c.active_file.done_bytes) / c.active_file.total_bytes) : 0;
        r.pFill.style.width = pct.toFixed(1) + "%";
        r.pLeft.textContent = fmtBytes(c.active_file.done_bytes) + " / " + fmtBytes(c.active_file.total_bytes) + " (" + pct.toFixed(0) + "%)";
        r.pRight.textContent = c.active_file.bytes_per_sec > 0 ? fmtBytes(c.active_file.bytes_per_sec) + "/s" : "";
      } else {
        r.progWrap.hidden = true;
      }
      r.lastBatch.textContent = c.last_batch ? "Last batch: " + c.last_batch : "";
      r.bPause.textContent = c.state === "paused" ? "Resume" : "Pause";
      r.bPause.dataset.paused = c.state === "paused" ? "1" : "0";

      const rec = c.recent || [];
      const sig = rec.map((x) => x.filename + ":" + x.uploaded_at).join("|");
      if (sig !== r.recentSig) {
        r.recentSig = sig;
        r.recentSummary.textContent = "Recent uploads (" + rec.length + ")";
        r.recentList.textContent = "";
        rec.forEach((it) => {
          const li = el("li");
          li.append(el("span", "", it.filename), el("span", "muted", fmtBytes(it.size) + " · " + (it.uploaded_at || "").split(" ")[1]));
          r.recentList.append(li);
        });
      }
      r.mbox.hidden = c.mode !== "manual";
    });

    // Keep preview camera dropdown in sync without clobbering user selection.
    const sel = document.getElementById("preview-camera");
    const names = cams.map((c) => c.name).join(",");
    if (sel.dataset.names !== names) {
      sel.dataset.names = names;
      const prev = sel.value;
      sel.textContent = "";
      cams.forEach((c) => sel.append(new Option(c.name, c.name)));
      if (prev && cams.some((c) => c.name === prev)) sel.value = prev;
      if (!sel.value && cams.length) {
        sel.value = cams[0].name;
        prefillPreviewFromCamera();
      }
    }
  }

  function currentPreviewCam() {
    const sel = document.getElementById("preview-camera");
    if (!lastSnapshot) return null;
    return (lastSnapshot.cameras || []).find((c) => c.name === sel.value) || null;
  }

  function prefillPreviewFromCamera() {
    const cam = currentPreviewCam();
    if (!cam) return;
    const preset = PRESETS[cam.layout] !== undefined ? cam.layout : "custom";
    document.getElementById("preview-preset").value = preset;
    document.getElementById("preview-dir").value = cam.dir_template || "";
    document.getElementById("preview-name").value = cam.filename_template || "{{ .Filename }}";
    runPreview();
  }

  async function runPreview() {
    const cam = currentPreviewCam();
    if (!cam) return;
    const body = {
      camera: cam.name,
      layout: document.getElementById("preview-preset").value,
      dir_template: document.getElementById("preview-dir").value,
      filename_template: document.getElementById("preview-name").value,
    };
    try {
      const res = await api("preview", "POST", body);
      const errBox = document.getElementById("preview-error");
      if (!res.ok) {
        errBox.hidden = false;
        errBox.textContent = res.error || "Invalid template";
        document.getElementById("preview-tbody").textContent = "";
        document.getElementById("preview-chips").textContent = "";
        return;
      }
      errBox.hidden = true;
      document.getElementById("preview-source").textContent = res.source === "card"
        ? "Using cached files from this camera's card."
        : "Using built-in sample files (camera not enumerated yet).";
      const c = res.counts || {};
      const chips = document.getElementById("preview-chips");
      chips.textContent = "";
      [
        ["download " + (c.download || 0), "blue"],
        ["already in folder " + (c.already_in_folder || 0), "neutral"],
        ["uploaded before " + (c.uploaded_before || 0), "neutral"],
        ["filtered out " + (c.filtered_out || 0), "neutral"],
        ["renamed on collision " + (c.renamed_on_collision || 0), "amber"],
      ].forEach(([txt, cls]) => chips.append(el("span", "pill " + cls, txt)));

      const tb = document.getElementById("preview-tbody");
      tb.textContent = "";
      (res.items || []).forEach((it) => {
        const tr = el("tr");
        const actCls = it.action === "download" ? "badge blue" : (it.action === "error" ? "badge red" : "badge neutral");
        const actionBadge = el("span", actCls, it.action === "download" ? (it.renamed ? "renamed" : "download") : "skip");
        const tdAct = el("td", "mono-none");
        tdAct.append(actionBadge);
        tr.append(
          el("td", "", it.source_filename),
          el("td", "mono-none muted", it.capture_time),
          el("td", "", it.target_rel || "—"),
          tdAct,
          el("td", "mono-none", it.reason),
        );
        tb.append(tr);
      });
    } catch (e) {
      const errBox = document.getElementById("preview-error");
      errBox.hidden = false;
      errBox.textContent = "Preview request failed: " + e.message;
    }
  }

  // Tabs.
  document.getElementById("tab-btn-status").addEventListener("click", () => switchTab("status"));
  document.getElementById("tab-btn-preview").addEventListener("click", () => switchTab("preview"));
  function switchTab(which) {
    const isStatus = which === "status";
    document.getElementById("tab-status").hidden = !isStatus;
    document.getElementById("tab-preview").hidden = isStatus;
    document.getElementById("tab-btn-status").classList.toggle("active", isStatus);
    document.getElementById("tab-btn-preview").classList.toggle("active", !isStatus);
    if (!isStatus) runPreview();
  }

  document.getElementById("preview-camera").addEventListener("change", prefillPreviewFromCamera);
  document.getElementById("preview-preset").addEventListener("change", () => {
    const p = document.getElementById("preview-preset").value;
    if (PRESETS[p] !== undefined) {
      document.getElementById("preview-dir").value = PRESETS[p];
      document.getElementById("preview-name").value = "{{ .Filename }}";
    }
    runPreview();
  });
  document.getElementById("preview-run").addEventListener("click", runPreview);
  document.getElementById("preview-refresh").addEventListener("click", async () => {
    const cam = currentPreviewCam();
    if (!cam) return;
    await api("cameras/" + encodeURIComponent(cam.name) + "/scan", "POST");
    setTimeout(runPreview, 2500);
  });
  document.querySelectorAll("#example-chips .chip").forEach((b) => {
    b.addEventListener("click", () => {
      const ex = EXAMPLES[b.dataset.ex];
      if (!ex) return;
      document.getElementById("preview-preset").value = ex.preset;
      document.getElementById("preview-dir").value = ex.dir;
      document.getElementById("preview-name").value = ex.name;
      runPreview();
    });
  });
  let debounceT = null;
  ["preview-dir", "preview-name"].forEach((id) => {
    document.getElementById(id).addEventListener("input", () => {
      document.getElementById("preview-preset").value = "custom";
      clearTimeout(debounceT);
      debounceT = setTimeout(runPreview, 300);
    });
  });

  // Live updates via SSE with EventSource auto-reconnect; initial fetch for instant load.
  const liveDot = document.getElementById("live-dot");
  fetch("./api/status").then((r) => r.json()).then(updateSnapshot).catch(() => {});
  const es = new EventSource("./api/events");
  es.onopen = () => { liveDot.className = "live-dot"; };
  es.onerror = () => { liveDot.className = "live-dot off"; };
  es.addEventListener("status", (ev) => {
    try { updateSnapshot(JSON.parse(ev.data)); } catch (e) { /* ignore malformed frame */ }
  });
  es.onmessage = (ev) => {
    try { updateSnapshot(JSON.parse(ev.data)); } catch (e) { /* ignore */ }
  };
})();
