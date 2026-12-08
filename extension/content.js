/* global chrome, LGCore */
(function () {
  "use strict";

  let currentUrl = location.href;
  let currentVideoId = LGCore.extractVideoId(currentUrl);
  let activeVideo = null;
  let settings = LGCore.DEFAULT_SETTINGS;
  let segments = [];
  let skippedIds = new Set();
  let announcedFullIds = new Set();
  let activeMuteSegment = null;
  let preMuteState = false;
  let markStartSec = null;
  let lastToastTimer = null;

  let hudEl = null;
  let barTrackEl = null;
  let toastEl = null;

  function findPrimaryVideo() {
    const videos = Array.from(document.querySelectorAll("video"));
    if (videos.length === 0) return null;
    return videos.sort((a, b) => (b.clientWidth * b.clientHeight) - (a.clientWidth * a.clientHeight))[0];
  }

  function ensureOverlayUI() {
    if (!toastEl) {
      toastEl = document.createElement("div");
      toastEl.id = "lg-skip-toast";
      toastEl.className = "lg-hidden";
      document.documentElement.appendChild(toastEl);
    }

    if (!hudEl) {
      hudEl = document.createElement("div");
      hudEl.id = "lg-skip-hud";
      hudEl.innerHTML = `
        <div class="lg-hud-top">
          <span class="lg-brand" title="YouTube Skipper">Skipper</span>
          <span class="lg-count" id="lg-seg-count">0 segments</span>
          <button type="button" class="lg-btn" id="lg-mark-start" title="Mark start (Alt+[)">[ Start</button>
          <button type="button" class="lg-btn" id="lg-mark-end" title="Mark end & save (Alt+])">End ]</button>
          <select id="lg-cat-select" class="lg-select" aria-label="Segment category">
            <option value="sponsor">Sponsor</option>
            <option value="intro">Intro</option>
            <option value="outro">Outro</option>
            <option value="selfpromo">Promo</option>
            <option value="interaction">Interact</option>
            <option value="poi_highlight">Highlight</option>
            <option value="padding">Padding</option>
            <option value="filler">Filler</option>
            <option value="preview">Preview</option>
          </select>
        </div>
        <div class="lg-bar-track" id="lg-bar-track" title="Click a marker to jump"></div>
      `;
      document.documentElement.appendChild(hudEl);
      barTrackEl = hudEl.querySelector("#lg-bar-track");

      hudEl.querySelector("#lg-mark-start").addEventListener("click", handleMarkStart);
      hudEl.querySelector("#lg-mark-end").addEventListener("click", handleMarkEnd);
    }

    hudEl.classList.toggle("lg-hidden", !settings.showHud || !settings.enabled);
  }

  function showToast(html, durationMs = 4500) {
    ensureOverlayUI();
    toastEl.innerHTML = html;
    toastEl.classList.remove("lg-hidden");
    clearTimeout(lastToastTimer);
    if (durationMs > 0) {
      lastToastTimer = setTimeout(() => {
        toastEl.classList.add("lg-hidden");
      }, durationMs);
    }
  }

  function announceFullLabels() {
    if (!settings.enabled) return;
    for (const seg of segments) {
      if (seg.actionType !== "full" || announcedFullIds.has(seg.id)) continue;
      const rule = settings.categoryActions[seg.category] || "off";
      if (rule === "off") continue;
      announcedFullIds.add(seg.id);
      const cat = LGCore.CATEGORIES[seg.category] || LGCore.CATEGORIES.sponsor;
      showToast(
        `<span class="lg-toast-tag" style="background:${cat.color}">${cat.short}</span>
         <span>Full-video label: marked as ${cat.label}</span>`,
        5500
      );
      break;
    }
  }

  function renderMarkers() {
    ensureOverlayUI();
    const countEl = hudEl.querySelector("#lg-seg-count");
    if (countEl) {
      countEl.textContent = `${segments.length} segments`;
    }
    if (!barTrackEl) return;
    barTrackEl.innerHTML = "";

    const duration = activeVideo && Number.isFinite(activeVideo.duration) ? activeVideo.duration : 0;
    if (duration <= 0) return;

    for (const seg of segments) {
      if (seg.actionType === "full") continue;
      const cat = LGCore.CATEGORIES[seg.category] || LGCore.CATEGORIES.sponsor;
      const isPoi = seg.actionType === "poi" || seg.category === "poi_highlight";
      const leftPct = Math.max(0, Math.min(100, (seg.start / duration) * 100));
      const widthPct = isPoi
        ? 1.5
        : Math.max(0.8, Math.min(100 - leftPct, ((seg.end - seg.start) / duration) * 100));

      const marker = document.createElement("div");
      marker.className = "lg-bar-marker";
      marker.style.left = `${leftPct}%`;
      marker.style.width = `${widthPct}%`;
      marker.style.backgroundColor = cat.color;
      marker.title = isPoi
        ? `${cat.label}: ${LGCore.formatTime(seg.start)}`
        : `${cat.label}: ${LGCore.formatTime(seg.start)} -> ${LGCore.formatTime(seg.end)}`;
      marker.addEventListener("click", () => {
        if (activeVideo) {
          activeVideo.currentTime = isPoi ? seg.start : seg.end;
        }
      });
      barTrackEl.appendChild(marker);
    }
  }

  function handleMarkStart() {
    if (!activeVideo) return;
    markStartSec = Math.round(activeVideo.currentTime * 100) / 100;
    showToast(
      `<span class="lg-toast-tag">Start</span> Marked start at <strong>${LGCore.formatTime(markStartSec)}</strong>. Press Alt+] at the end point.`,
      3500
    );
  }

  async function handleMarkEnd() {
    if (!activeVideo || !currentVideoId) return;
    const catSelect = hudEl ? hudEl.querySelector("#lg-cat-select") : null;
    const category = catSelect ? catSelect.value : "sponsor";
    const nowSec = Math.round(activeVideo.currentTime * 100) / 100;

    let start = markStartSec;
    let end = nowSec;
    const actionType = category === "poi_highlight" ? "poi" : "skip";
    if (actionType === "poi") {
      start = nowSec;
      end = nowSec;
    } else if (start === null || end <= start) {
      showToast(`<span class="lg-toast-tag">Hint</span> Mark an earlier start point first (Alt+[)`, 2800);
      return;
    }

    const res = await chrome.runtime.sendMessage({
      type: "SAVE_LOCAL_SEGMENT",
      videoId: currentVideoId,
      broadcast: true,
      segment: { start, end, category, actionType }
    });

    if (res && res.ok) {
      markStartSec = null;
      segments = res.segments || [];
      renderMarkers();
      const cat = LGCore.CATEGORIES[category];
      showToast(
        `<span class="lg-toast-tag">Saved</span> [${cat.short}] ${LGCore.formatTime(start)} -> ${LGCore.formatTime(end)}`,
        3200
      );
    } else {
      showToast(`<span class="lg-toast-tag">Error</span> ${(res && res.error) || "Save failed"}`, 3200);
    }
  }

  function releaseActiveMuteIfNeeded() {
    if (!activeVideo || !activeMuteSegment) return;
    const t = activeVideo.currentTime;
    if (t < activeMuteSegment.start || t >= activeMuteSegment.end) {
      activeVideo.muted = preMuteState;
      activeMuteSegment = null;
    }
  }

  function onTimeUpdate() {
    if (!activeVideo || !settings.enabled || segments.length === 0) return;

    releaseActiveMuteIfNeeded();

    const match = LGCore.findActiveSkipSegment(
      segments,
      activeVideo.currentTime,
      settings.categoryActions,
      skippedIds
    );
    if (!match) return;

    const { segment, action } = match;
    const cat = LGCore.CATEGORIES[segment.category] || LGCore.CATEGORIES.sponsor;

    if (action === "mute") {
      skippedIds.add(segment.id);
      preMuteState = activeVideo.muted;
      activeVideo.muted = true;
      activeMuteSegment = segment;
      showToast(
        `<span class="lg-toast-tag" style="background:${cat.color}">${cat.short}</span>
         <span>Muted until ${LGCore.formatTime(segment.end)}</span>
         <button type="button" class="lg-toast-action" id="lg-unmute-btn">Unmute</button>`,
        4500
      );
      const unmuteBtn = document.getElementById("lg-unmute-btn");
      if (unmuteBtn) {
        unmuteBtn.addEventListener("click", () => {
          if (activeVideo) activeVideo.muted = preMuteState;
          activeMuteSegment = null;
          toastEl.classList.add("lg-hidden");
        });
      }
      return;
    }

    if (action === "auto") {
      skippedIds.add(segment.id);
      const jumpTarget = Math.min(
        segment.end,
        Number.isFinite(activeVideo.duration) ? Math.max(0, activeVideo.duration - 0.1) : segment.end
      );
      activeVideo.currentTime = jumpTarget;

      showToast(
        `<span class="lg-toast-tag" style="background:${cat.color}">${cat.short}</span>
         <span>Skipped ${LGCore.formatTime(segment.start)} -> ${LGCore.formatTime(segment.end)}</span>
         <button type="button" class="lg-toast-action" id="lg-undo-btn">Undo</button>`,
        5000
      );
      const undoBtn = document.getElementById("lg-undo-btn");
      if (undoBtn) {
        undoBtn.addEventListener("click", () => {
          if (activeVideo) activeVideo.currentTime = segment.start;
          toastEl.classList.add("lg-hidden");
        });
      }
    } else if (action === "prompt") {
      skippedIds.add(segment.id);
      showToast(
        `<span class="lg-toast-tag" style="background:${cat.color}">${cat.short}</span>
         <span>Detected ${cat.label} (${LGCore.formatTime(segment.start)}-${LGCore.formatTime(segment.end)})</span>
         <button type="button" class="lg-toast-action" id="lg-jump-btn">Skip</button>`,
        6000
      );
      const jumpBtn = document.getElementById("lg-jump-btn");
      if (jumpBtn) {
        jumpBtn.addEventListener("click", () => {
          if (activeVideo) activeVideo.currentTime = segment.end;
          toastEl.classList.add("lg-hidden");
        });
      }
    }
  }

  function bindVideo(video) {
    if (activeVideo === video) return;
    if (activeVideo) {
      activeVideo.removeEventListener("timeupdate", onTimeUpdate);
      activeVideo.removeEventListener("loadedmetadata", renderMarkers);
      activeVideo.removeEventListener("durationchange", renderMarkers);
    }
    activeVideo = video;
    if (activeVideo) {
      activeVideo.addEventListener("timeupdate", onTimeUpdate);
      activeVideo.addEventListener("loadedmetadata", renderMarkers);
      activeVideo.addEventListener("durationchange", renderMarkers);
      renderMarkers();
    }
  }

  async function syncState() {
    currentVideoId = LGCore.extractVideoId(location.href);
    if (!currentVideoId) return;
    try {
      const res = await chrome.runtime.sendMessage({
        type: "GET_STATE",
        videoId: currentVideoId
      });
      if (res && res.ok) {
        settings = res.settings || LGCore.DEFAULT_SETTINGS;
        segments = res.segments || [];
        ensureOverlayUI();
        renderMarkers();
        announceFullLabels();
      }
    } catch (_) {
      // Extension context may be reloading
    }
  }

  function handleUrlChange() {
    if (location.href === currentUrl) return;
    currentUrl = location.href;
    skippedIds = new Set();
    announcedFullIds = new Set();
    if (activeMuteSegment && activeVideo) {
      activeVideo.muted = preMuteState;
      activeMuteSegment = null;
    }
    markStartSec = null;
    syncState();
  }

  window.addEventListener("keydown", (e) => {
    if (!e.altKey || e.ctrlKey || e.metaKey) return;
    if (e.code === "BracketLeft") {
      e.preventDefault();
      handleMarkStart();
    } else if (e.code === "BracketRight") {
      e.preventDefault();
      handleMarkEnd();
    }
  });

  chrome.runtime.onMessage.addListener((msg, _sender, sendResponse) => {
    if (!msg) return;
    if (msg.type === "GET_VIDEO_CONTEXT") {
      const video = findPrimaryVideo();
      bindVideo(video);
      sendResponse({
        ok: true,
        videoId: LGCore.extractVideoId(location.href),
        url: location.href,
        currentTime: video ? video.currentTime : 0,
        duration: video && Number.isFinite(video.duration) ? video.duration : 0
      });
      return;
    }
    if (msg.type === "SEEK_TO") {
      const video = findPrimaryVideo();
      if (video && Number.isFinite(Number(msg.time))) {
        video.currentTime = Number(msg.time);
      }
      sendResponse({ ok: true });
      return;
    }
    if (msg.type === "REFRESH_SEGMENTS") {
      skippedIds = new Set();
      announcedFullIds = new Set();
      syncState().then(() => sendResponse({ ok: true }));
      return true;
    }
  });

  const observer = new MutationObserver(() => {
    const video = findPrimaryVideo();
    if (video) bindVideo(video);
  });
  observer.observe(document.documentElement, { childList: true, subtree: true });

  window.addEventListener("popstate", handleUrlChange);
  setInterval(handleUrlChange, 1000);

  bindVideo(findPrimaryVideo());
  syncState();
})();
