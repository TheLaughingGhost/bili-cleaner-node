/* global chrome, importScripts, LGCore */
importScripts("shared/core.js");

const STORAGE_KEYS = {
  SETTINGS: "lg_settings",
  LOCAL_SEGMENTS: "lg_local_segments"
};

const STATIC_CACHE_TTL_MS = 10 * 60 * 1000;
const staticMirrorCache = new Map(); // url -> { fetchedAt, videos }

async function getSettings() {
  const res = await chrome.storage.local.get(STORAGE_KEYS.SETTINGS);
  const saved = res[STORAGE_KEYS.SETTINGS] || {};
  return {
    ...LGCore.DEFAULT_SETTINGS,
    ...saved,
    categoryActions: {
      ...LGCore.DEFAULT_SETTINGS.categoryActions,
      ...(saved.categoryActions || {})
    },
    nodes: Array.isArray(saved.nodes) ? saved.nodes : LGCore.DEFAULT_SETTINGS.nodes
  };
}

async function saveSettings(next) {
  const merged = {
    ...LGCore.DEFAULT_SETTINGS,
    ...next,
    categoryActions: {
      ...LGCore.DEFAULT_SETTINGS.categoryActions,
      ...(next.categoryActions || {})
    },
    nodes: Array.isArray(next.nodes) ? next.nodes : []
  };
  await chrome.storage.local.set({ [STORAGE_KEYS.SETTINGS]: merged });
  return merged;
}

async function getLocalSegmentsMap() {
  const res = await chrome.storage.local.get(STORAGE_KEYS.LOCAL_SEGMENTS);
  const map = res[STORAGE_KEYS.LOCAL_SEGMENTS];
  return map && typeof map === "object" ? map : {};
}

async function saveLocalSegmentsMap(map) {
  await chrome.storage.local.set({ [STORAGE_KEYS.LOCAL_SEGMENTS]: map });
}

async function fetchFromNode(node, videoId) {
  const cleanUrl = (node.url || "").trim().replace(/\/+$/, "");
  if (!cleanUrl) return { ok: false, segments: [], error: "Empty URL" };

  try {
    if (node.mode === "static") {
      const cached = staticMirrorCache.get(cleanUrl);
      if (cached && Date.now() - cached.fetchedAt < STATIC_CACHE_TTL_MS) {
        return { ok: true, segments: cached.videos[videoId] || [] };
      }
      const resp = await fetch(cleanUrl, { cache: "no-cache" });
      if (!resp.ok) throw new Error(`HTTP ${resp.status}`);
      const pack = LGCore.validateExportPack(await resp.json());
      if (!pack.ok) throw new Error(pack.error);
      staticMirrorCache.set(cleanUrl, { fetchedAt: Date.now(), videos: pack.videos });
      return {
        ok: true,
        segments: (pack.videos[videoId] || []).map((s) => ({
          ...s,
          source: node.label || "static"
        }))
      };
    }

    // Federated live API mode
    const endpoint = `${cleanUrl}/api/segments?videoId=${encodeURIComponent(videoId)}`;
    const resp = await fetch(endpoint, { cache: "no-cache" });
    if (!resp.ok) throw new Error(`HTTP ${resp.status}`);
    const data = await resp.json();
    const list = Array.isArray(data.segments) ? data.segments : [];
    return {
      ok: true,
      segments: list.map((s) => ({ ...s, source: node.label || cleanUrl }))
    };
  } catch (err) {
    return { ok: false, segments: [], error: err.message || "Fetch failed" };
  }
}

async function pushSegmentToNodes(settings, videoId, segment) {
  const results = [];
  for (const node of settings.nodes) {
    if (!node.enabled || node.mode !== "api" || !node.url) continue;
    const cleanUrl = node.url.trim().replace(/\/+$/, "");
    try {
      const resp = await fetch(`${cleanUrl}/api/segments`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          videoId,
          start: segment.start,
          end: segment.end,
          category: segment.category,
          note: segment.note || ""
        })
      });
      results.push({ node: node.label || cleanUrl, ok: resp.ok });
    } catch (err) {
      results.push({ node: node.label || cleanUrl, ok: false, error: err.message });
    }
  }
  return results;
}

async function handleGetState(videoId) {
  const [settings, localMap] = await Promise.all([getSettings(), getLocalSegmentsMap()]);
  const localSegments = Array.isArray(localMap[videoId]) ? localMap[videoId] : [];
  const enabledNodes = settings.nodes.filter((n) => n && n.enabled && n.url);

  const remoteResults = videoId
    ? await Promise.all(enabledNodes.map((node) => fetchFromNode(node, videoId)))
    : [];

  const allLists = [localSegments, ...remoteResults.map((r) => r.segments)];
  const merged = videoId ? LGCore.mergeSegments(allLists, videoId) : [];

  return {
    ok: true,
    videoId,
    settings,
    localSegments,
    segments: merged,
    nodeStatuses: enabledNodes.map((n, idx) => ({
      id: n.id,
      label: n.label || n.url,
      mode: n.mode,
      ok: remoteResults[idx] ? remoteResults[idx].ok : false,
      error: remoteResults[idx] ? remoteResults[idx].error : null
    }))
  };
}

chrome.runtime.onMessage.addListener((message, _sender, sendResponse) => {
  (async () => {
    try {
      switch (message && message.type) {
        case "GET_STATE": {
          sendResponse(await handleGetState(message.videoId));
          return;
        }

        case "SAVE_LOCAL_SEGMENT": {
          const { videoId, segment, broadcast } = message;
          const norm = LGCore.normalizeSegment(
            { ...segment, videoId, source: "local", updatedAt: Date.now() },
            videoId
          );
          if (!norm) {
            sendResponse({ ok: false, error: "Invalid segment range or category" });
            return;
          }
          const map = await getLocalSegmentsMap();
          const list = Array.isArray(map[videoId]) ? map[videoId] : [];
          const idx = list.findIndex((s) => s.id === norm.id);
          if (idx >= 0) list[idx] = norm;
          else list.push(norm);
          map[videoId] = list;
          await saveLocalSegmentsMap(map);

          let pushResults = [];
          if (broadcast) {
            const settings = await getSettings();
            pushResults = await pushSegmentToNodes(settings, videoId, norm);
          }
          const state = await handleGetState(videoId);
          sendResponse({ ...state, saved: norm, pushResults });
          return;
        }

        case "DELETE_LOCAL_SEGMENT": {
          const { videoId, segmentId } = message;
          const map = await getLocalSegmentsMap();
          const list = Array.isArray(map[videoId]) ? map[videoId] : [];
          map[videoId] = list.filter((s) => s.id !== segmentId);
          if (map[videoId].length === 0) delete map[videoId];
          await saveLocalSegmentsMap(map);
          sendResponse(await handleGetState(videoId));
          return;
        }

        case "UPDATE_SETTINGS": {
          const settings = await saveSettings(message.settings || {});
          staticMirrorCache.clear();
          sendResponse({ ok: true, settings });
          return;
        }

        case "EXPORT_PACK": {
          const map = await getLocalSegmentsMap();
          sendResponse({
            ok: true,
            pack: {
              schema: LGCore.PACK_SCHEMA,
              exportedAt: new Date().toISOString(),
              videos: map
            }
          });
          return;
        }

        case "IMPORT_PACK": {
          const validated = LGCore.validateExportPack(message.pack);
          if (!validated.ok) {
            sendResponse({ ok: false, error: validated.error });
            return;
          }
          const map = await getLocalSegmentsMap();
          let imported = 0;
          for (const [vid, list] of Object.entries(validated.videos)) {
            const existing = Array.isArray(map[vid]) ? map[vid] : [];
            const byId = new Map(existing.map((s) => [s.id, s]));
            for (const seg of list) {
              if (!byId.has(seg.id)) {
                byId.set(seg.id, { ...seg, source: "local" });
                imported++;
              }
            }
            map[vid] = Array.from(byId.values());
          }
          await saveLocalSegmentsMap(map);
          sendResponse({ ok: true, imported, totalVideos: Object.keys(map).length });
          return;
        }

        default:
          sendResponse({ ok: false, error: "Unknown message type" });
      }
    } catch (err) {
      sendResponse({ ok: false, error: err.message || "Unexpected error" });
    }
  })();

  return true;
});
