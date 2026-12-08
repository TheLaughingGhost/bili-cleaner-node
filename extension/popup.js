/* global chrome, LGCore */
(function () {
  "use strict";

  let activeTabId = null;
  let videoContext = { videoId: null, currentTime: 0, duration: 0 };
  let state = {
    settings: LGCore.DEFAULT_SETTINGS,
    segments: [],
    nodeStatuses: []
  };

  const els = {
    videoIdLabel: document.getElementById("video-id-label"),
    toggleEnabled: document.getElementById("toggle-enabled"),
    toggleHud: document.getElementById("toggle-hud"),
    segList: document.getElementById("seg-list"),
    rulesList: document.getElementById("rules-list"),
    nodeList: document.getElementById("node-list"),
    statusMsg: document.getElementById("status-msg"),
    addSegForm: document.getElementById("add-seg-form"),
    inpStart: document.getElementById("inp-start"),
    inpEnd: document.getElementById("inp-end"),
    inpCat: document.getElementById("inp-cat"),
    btnFillNow: document.getElementById("btn-fill-now"),
    addNodeForm: document.getElementById("add-node-form"),
    nodeUrl: document.getElementById("node-url"),
    nodeLabel: document.getElementById("node-label"),
    nodeMode: document.getElementById("node-mode"),
    btnExport: document.getElementById("btn-export"),
    inpImport: document.getElementById("inp-import")
  };

  function setStatus(msg) {
    els.statusMsg.textContent = msg;
    if (msg) {
      setTimeout(() => {
        if (els.statusMsg.textContent === msg) els.statusMsg.textContent = "";
      }, 3200);
    }
  }

  async function notifyTabRefresh() {
    if (!activeTabId) return;
    try {
      await chrome.tabs.sendMessage(activeTabId, { type: "REFRESH_SEGMENTS" });
    } catch (_) {
      // Content script may not be loaded on non-video tabs
    }
  }

  function renderSegments() {
    els.segList.innerHTML = "";
    if (!videoContext.videoId) {
      els.segList.innerHTML = `<div class="empty">No supported video page detected in this tab.</div>`;
      return;
    }
    if (!state.segments.length) {
      els.segList.innerHTML = `<div class="empty">No segments yet. Add one above or use Alt+[ / Alt+].</div>`;
      return;
    }

    for (const seg of state.segments) {
      const cat = LGCore.CATEGORIES[seg.category] || LGCore.CATEGORIES.sponsor;
      const isPoi = seg.actionType === "poi" || seg.category === "poi_highlight";
      const isFull = seg.actionType === "full";
      const timeLabel = isFull
        ? "Full video"
        : isPoi
          ? LGCore.formatTime(seg.start)
          : `${LGCore.formatTime(seg.start)}->${LGCore.formatTime(seg.end)}`;
      const row = document.createElement("div");
      row.className = "item";
      row.innerHTML = `
        <div class="row" style="min-width:0;">
          <span class="badge" style="background:${cat.color}">${cat.short}</span>
          <span class="mono">${timeLabel}</span>
          <span class="muted">${seg.source}</span>
        </div>
        <div class="row">
          ${!isFull ? `<button type="button" class="btn-secondary jump-btn" style="padding:3px 7px;font-size:11px;">Jump</button>` : ""}
          ${seg.source === "local" ? `<button type="button" class="btn-danger del-btn">Del</button>` : ""}
        </div>
      `;

      const jumpBtn = row.querySelector(".jump-btn");
      if (jumpBtn) {
        jumpBtn.addEventListener("click", async () => {
          if (activeTabId) {
            try {
              await chrome.tabs.sendMessage(activeTabId, {
                type: "SEEK_TO",
                time: isPoi ? seg.start : seg.end
              });
            } catch (_) {}
          }
        });
      }

      const delBtn = row.querySelector(".del-btn");
      if (delBtn) {
        delBtn.addEventListener("click", async () => {
          const res = await chrome.runtime.sendMessage({
            type: "DELETE_LOCAL_SEGMENT",
            videoId: videoContext.videoId,
            segmentId: seg.id
          });
          if (res && res.ok) {
            state = res;
            renderAll();
            await notifyTabRefresh();
            setStatus("Deleted local segment");
          }
        });
      }

      els.segList.appendChild(row);
    }
  }

  function renderRules() {
    els.toggleEnabled.checked = Boolean(state.settings.enabled);
    els.toggleHud.checked = Boolean(state.settings.showHud);
    els.rulesList.innerHTML = "";

    for (const cat of Object.values(LGCore.CATEGORIES)) {
      if (cat.id === "poi_highlight") continue;
      const current = state.settings.categoryActions[cat.id] || cat.defaultAction;
      const row = document.createElement("div");
      row.className = "item";
      row.innerHTML = `
        <div class="row">
          <span class="badge" style="background:${cat.color}">${cat.short}</span>
          <span>${cat.label}</span>
        </div>
        <select style="flex:0 0 110px;">
          <option value="auto" ${current === "auto" ? "selected" : ""}>Auto Skip</option>
          <option value="prompt" ${current === "prompt" ? "selected" : ""}>Prompt</option>
          <option value="off" ${current === "off" ? "selected" : ""}>Off</option>
        </select>
      `;
      row.querySelector("select").addEventListener("change", async (e) => {
        const nextSettings = {
          ...state.settings,
          categoryActions: {
            ...state.settings.categoryActions,
            [cat.id]: e.target.value
          }
        };
        await saveSettings(nextSettings);
      });
      els.rulesList.appendChild(row);
    }
  }

  function renderNodes() {
    els.nodeList.innerHTML = "";
    const nodes = state.settings.nodes || [];
    if (!nodes.length) {
      els.nodeList.innerHTML = `<div class="empty">Running in local-only mode. Add an API node or static JSON mirror URL.</div>`;
      return;
    }

    for (const node of nodes) {
      const status = (state.nodeStatuses || []).find((s) => s.id === node.id);
      const statusTag = !node.enabled
        ? "Paused"
        : status
          ? (status.ok ? "Online" : "Offline")
          : "Ready";

      const row = document.createElement("div");
      row.className = "item";
      row.innerHTML = `
        <div style="min-width:0;">
          <div class="row">
            <strong>${node.label || "Unnamed Node"}</strong>
            <span class="muted">[${node.mode === "static" ? "Mirror" : "API"} · ${statusTag}]</span>
          </div>
          <div class="muted" style="overflow:hidden;text-overflow:ellipsis;white-space:nowrap;max-width:225px;">${node.url}</div>
        </div>
        <button type="button" class="btn-danger">Remove</button>
      `;
      row.querySelector("button").addEventListener("click", async () => {
        const nextNodes = nodes.filter((n) => n.id !== node.id);
        await saveSettings({ ...state.settings, nodes: nextNodes });
        await loadState();
        setStatus("Removed node");
      });
      els.nodeList.appendChild(row);
    }
  }

  function renderAll() {
    els.videoIdLabel.textContent = videoContext.videoId || "Non-video tab / Local mode";
    renderSegments();
    renderRules();
    renderNodes();
  }

  async function saveSettings(nextSettings) {
    const res = await chrome.runtime.sendMessage({
      type: "UPDATE_SETTINGS",
      settings: nextSettings
    });
    if (res && res.ok) {
      state.settings = res.settings;
      renderAll();
      await notifyTabRefresh();
    }
  }

  async function loadState() {
    const res = await chrome.runtime.sendMessage({
      type: "GET_STATE",
      videoId: videoContext.videoId
    });
    if (res && res.ok) {
      state = res;
      renderAll();
    }
  }

  document.querySelectorAll(".tab").forEach((btn) => {
    btn.addEventListener("click", () => {
      document.querySelectorAll(".tab").forEach((b) => b.classList.remove("active"));
      document.querySelectorAll(".panel").forEach((p) => p.classList.remove("active"));
      btn.classList.add("active");
      document.getElementById(`panel-${btn.dataset.tab}`).classList.add("active");
    });
  });

  els.toggleEnabled.addEventListener("change", () => {
    saveSettings({ ...state.settings, enabled: els.toggleEnabled.checked });
  });

  els.toggleHud.addEventListener("change", () => {
    saveSettings({ ...state.settings, showHud: els.toggleHud.checked });
  });

  els.btnFillNow.addEventListener("click", async () => {
    if (activeTabId) {
      try {
        const ctx = await chrome.tabs.sendMessage(activeTabId, { type: "GET_VIDEO_CONTEXT" });
        if (ctx && ctx.ok) videoContext = ctx;
      } catch (_) {}
    }
    const nowStr = LGCore.formatTime(videoContext.currentTime || 0);
    if (!els.inpStart.value.trim()) {
      els.inpStart.value = nowStr;
    } else {
      els.inpEnd.value = nowStr;
    }
  });

  els.addSegForm.addEventListener("submit", async (e) => {
    e.preventDefault();
    if (!videoContext.videoId) {
      setStatus("Open a supported video page first");
      return;
    }
    const start = LGCore.parseTime(els.inpStart.value);
    const end = LGCore.parseTime(els.inpEnd.value);
    const category = els.inpCat.value;

    const res = await chrome.runtime.sendMessage({
      type: "SAVE_LOCAL_SEGMENT",
      videoId: videoContext.videoId,
      broadcast: true,
      segment: { start, end, category }
    });
    if (res && res.ok) {
      state = res;
      els.inpStart.value = "";
      els.inpEnd.value = "";
      renderAll();
      await notifyTabRefresh();
      setStatus("Segment saved");
    } else {
      setStatus((res && res.error) || "Invalid time format");
    }
  });

  els.addNodeForm.addEventListener("submit", async (e) => {
    e.preventDefault();
    const rawUrl = els.nodeUrl.value.trim();
    let parsed;
    try {
      parsed = new URL(rawUrl);
    } catch (_) {
      setStatus("Enter a valid URL");
      return;
    }

    if (parsed.protocol === "https:" && chrome.permissions && chrome.permissions.request) {
      try {
        await chrome.permissions.request({ origins: [`${parsed.origin}/*`] });
      } catch (_) {}
    }

    const nextNodes = [
      ...(state.settings.nodes || []),
      {
        id: `node_${Date.now()}`,
        label: els.nodeLabel.value.trim() || parsed.host,
        url: rawUrl,
        mode: els.nodeMode.value,
        enabled: true
      }
    ];
    await saveSettings({ ...state.settings, nodes: nextNodes });
    els.nodeUrl.value = "";
    els.nodeLabel.value = "";
    await loadState();
    setStatus("Added federated node");
  });

  els.btnExport.addEventListener("click", async () => {
    const res = await chrome.runtime.sendMessage({ type: "EXPORT_PACK" });
    if (!res || !res.ok) return;
    const blob = new Blob([JSON.stringify(res.pack, null, 2)], { type: "application/json" });
    const url = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = url;
    a.download = `youtube-skipper-segments-${Date.now()}.json`;
    a.click();
    URL.revokeObjectURL(url);
    setStatus("Exported offline segment pack");
  });

  els.inpImport.addEventListener("change", async (e) => {
    const file = e.target.files && e.target.files[0];
    if (!file) return;
    try {
      const pack = JSON.parse(await file.text());
      const res = await chrome.runtime.sendMessage({ type: "IMPORT_PACK", pack });
      if (res && res.ok) {
        await loadState();
        await notifyTabRefresh();
        setStatus(`Imported ${res.imported} segments`);
      } else {
        setStatus((res && res.error) || "Import failed");
      }
    } catch (_) {
      setStatus("Failed to parse JSON file");
    }
    e.target.value = "";
  });

  async function init() {
    const tabs = await chrome.tabs.query({ active: true, currentWindow: true });
    const tab = tabs && tabs[0];
    if (tab) {
      activeTabId = tab.id;
      videoContext.videoId = LGCore.extractVideoId(tab.url || "");
      try {
        const ctx = await chrome.tabs.sendMessage(activeTabId, { type: "GET_VIDEO_CONTEXT" });
        if (ctx && ctx.ok) videoContext = ctx;
      } catch (_) {}
    }
    await loadState();
  }

  init();
})();
