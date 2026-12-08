(function (root) {
  "use strict";

  const PACK_SCHEMA = "laughing-ghost-segments/v1";

  const CATEGORIES = {
    sponsor: {
      id: "sponsor",
      label: "Sponsor",
      short: "Sponsor",
      color: "#22c55e",
      defaultAction: "auto"
    },
    selfpromo: {
      id: "selfpromo",
      label: "Unpaid / Self Promo",
      short: "Promo",
      color: "#eab308",
      defaultAction: "prompt"
    },
    intro: {
      id: "intro",
      label: "Intermission / Intro",
      short: "Intro",
      color: "#06b6d4",
      defaultAction: "auto"
    },
    outro: {
      id: "outro",
      label: "Endcards / Outro",
      short: "Outro",
      color: "#6366f1",
      defaultAction: "auto"
    },
    interaction: {
      id: "interaction",
      label: "Interaction Reminder",
      short: "Interact",
      color: "#d946ef",
      defaultAction: "prompt"
    },
    poi_highlight: {
      id: "poi_highlight",
      label: "Highlight",
      short: "Highlight",
      color: "#f43f5e",
      defaultAction: "poi"
    },
    padding: {
      id: "padding",
      label: "Padding",
      short: "Padding",
      color: "#64748b",
      defaultAction: "auto"
    },
    exclusive_access: {
      id: "exclusive_access",
      label: "Exclusive Access",
      short: "Full Ad",
      color: "#10b981",
      defaultAction: "prompt"
    },
    filler: {
      id: "filler",
      label: "Filler / Tangent",
      short: "Filler",
      color: "#a855f7",
      defaultAction: "off"
    },
    preview: {
      id: "preview",
      label: "Preview / Recap",
      short: "Preview",
      color: "#0ea5e9",
      defaultAction: "prompt"
    },
    music_offtopic: {
      id: "music_offtopic",
      label: "Non-Music Section",
      short: "Offtopic",
      color: "#f97316",
      defaultAction: "off"
    },
    jumpscare: {
      id: "jumpscare",
      label: "Jumpscare",
      short: "Alert",
      color: "#ef4444",
      defaultAction: "auto"
    }
  };

  const CATEGORY_ALIASES = {
    highlight: "poi_highlight"
  };

  const VALID_ACTION_TYPES = new Set(["skip", "full", "poi", "mute"]);

  const DEFAULT_SETTINGS = {
    enabled: true,
    showHud: true,
    categoryActions: {
      sponsor: "auto",
      selfpromo: "prompt",
      intro: "auto",
      outro: "auto",
      interaction: "prompt",
      poi_highlight: "poi",
      padding: "auto",
      exclusive_access: "prompt",
      filler: "off",
      preview: "prompt",
      music_offtopic: "off",
      jumpscare: "auto"
    },
    // Pre-configured Cloudflare edge node (312K+ videos) + optional local node
    nodes: [
      {
        id: "node_cf_edge_default",
        label: "Cloudflare Edge Node",
        url: "https://bili-cleaner.thelaughingghost.workers.dev",
        mode: "api",
        enabled: true
      },
      {
        id: "node_local_default",
        label: "Local Federated Node",
        url: "http://127.0.0.1:8787",
        mode: "api",
        enabled: false
      }
    ]
  };

  function resolveCategory(cat) {
    if (typeof cat !== "string") return null;
    const mapped = CATEGORY_ALIASES[cat] || cat;
    return CATEGORIES[mapped] ? mapped : null;
  }

  function extractVideoId(urlStr) {
    if (!urlStr || typeof urlStr !== "string") return null;
    let url;
    try {
      url = new URL(urlStr);
    } catch (_) {
      return null;
    }

    const host = url.hostname.toLowerCase();
    const path = url.pathname;

    // Bilibili video / bangumi
    if (host === "www.bilibili.com" || host === "bilibili.com" || host === "m.bilibili.com") {
      const bvMatch = path.match(/\/video\/(BV[0-9A-Za-z]+)/i);
      if (bvMatch) {
        const bv = "BV" + bvMatch[1].slice(2);
        const p = url.searchParams.get("p");
        return p && p !== "1" && /^\d+$/.test(p) ? `bili:${bv}:p${p}` : `bili:${bv}`;
      }
      const avMatch = path.match(/\/video\/(av\d+)/i);
      if (avMatch) {
        const av = avMatch[1].toLowerCase();
        const p = url.searchParams.get("p");
        return p && p !== "1" && /^\d+$/.test(p) ? `bili:${av}:p${p}` : `bili:${av}`;
      }
      const epMatch = path.match(/\/bangumi\/play\/(ep\d+|ss\d+)/i);
      if (epMatch) {
        return `bili:${epMatch[1].toLowerCase()}`;
      }
    }

    // YouTube
    if (host === "www.youtube.com" || host === "youtube.com" || host === "m.youtube.com") {
      const v = url.searchParams.get("v");
      if (v && /^[0-9A-Za-z_-]{6,}$/.test(v)) {
        return `yt:${v}`;
      }
      const shortsMatch = path.match(/\/shorts\/([0-9A-Za-z_-]{6,})/);
      if (shortsMatch) {
        return `yt:${shortsMatch[1]}`;
      }
    }
    if (host === "youtu.be") {
      const id = path.replace(/^\/+/, "").split("/")[0];
      if (id && /^[0-9A-Za-z_-]{6,}$/.test(id)) {
        return `yt:${id}`;
      }
    }

    const cleanPath = path.replace(/\/+$/, "") || "/";
    return `web:${host}${cleanPath}`;
  }

  function stripBiliPart(videoId) {
    if (typeof videoId !== "string") return videoId;
    return videoId.replace(/^(bili:BV[0-9A-Za-z]+):p\d+$/, "$1");
  }

  function makeSegmentId(videoId, start, end, category, actionType) {
    const s = Math.round(Number(start) * 10);
    const e = Math.round(Number(end) * 10);
    const a = actionType || "skip";
    return `${videoId}|${category}|${a}|${s}-${e}`;
  }

  function normalizeSegment(raw, videoId) {
    if (!raw || typeof raw !== "object") return null;
    const category = resolveCategory(raw.category);
    if (!category) return null;

    const actionType = VALID_ACTION_TYPES.has(raw.actionType)
      ? raw.actionType
      : category === "poi_highlight"
        ? "poi"
        : "skip";

    const start = Number(raw.start);
    const end = raw.end === undefined || raw.end === null ? start : Number(raw.end);
    if (!Number.isFinite(start) || !Number.isFinite(end) || start < 0 || end < start) {
      return null;
    }

    if ((actionType === "skip" || actionType === "mute") && end - start < 0.5) {
      return null;
    }

    const rStart = Math.round(start * 100) / 100;
    const rEnd = Math.round(end * 100) / 100;
    const vid = raw.videoId || videoId || "unknown";
    const id = typeof raw.id === "string" && raw.id.trim()
      ? raw.id.trim()
      : makeSegmentId(vid, rStart, rEnd, category, actionType);

    return {
      id,
      videoId: vid,
      start: rStart,
      end: rEnd,
      category,
      actionType,
      cid: typeof raw.cid === "string" ? raw.cid : "",
      votes: Number.isFinite(Number(raw.votes)) ? Number(raw.votes) : 0,
      source: typeof raw.source === "string" && raw.source ? raw.source : "local",
      note: typeof raw.note === "string" ? raw.note.slice(0, 160) : "",
      updatedAt: Number.isFinite(Number(raw.updatedAt)) ? Number(raw.updatedAt) : Date.now()
    };
  }

  function mergeSegments(segmentLists, videoId) {
    const byId = new Map();
    const lists = Array.isArray(segmentLists) ? segmentLists : [];

    for (const list of lists) {
      if (!Array.isArray(list)) continue;
      for (const raw of list) {
        const seg = normalizeSegment(raw, videoId);
        if (!seg) continue;
        if (seg.source !== "local" && seg.votes <= -2) continue;

        const existing = byId.get(seg.id);
        if (!existing) {
          byId.set(seg.id, seg);
        } else if (seg.source === "local" || seg.votes > existing.votes) {
          byId.set(seg.id, seg);
        }
      }
    }

    const sorted = Array.from(byId.values()).sort((a, b) => {
      if (a.start !== b.start) return a.start - b.start;
      return b.votes - a.votes;
    });

    const merged = [];
    for (const seg of sorted) {
      const prev = merged[merged.length - 1];
      if (
        prev &&
        prev.category === seg.category &&
        prev.actionType === seg.actionType &&
        (seg.actionType === "skip" || seg.actionType === "mute") &&
        seg.start <= prev.end - 0.25
      ) {
        if (prev.source === "local" && seg.source !== "local") continue;
        if (seg.source === "local" && prev.source !== "local") {
          merged[merged.length - 1] = seg;
        } else if (seg.votes > prev.votes) {
          merged[merged.length - 1] = seg;
        } else {
          prev.end = Math.max(prev.end, seg.end);
        }
      } else {
        merged.push({ ...seg });
      }
    }

    return merged;
  }

  function findActiveSkipSegment(segments, currentTime, categoryActions, skippedIds) {
    if (!Array.isArray(segments) || !Number.isFinite(currentTime)) return null;
    const actions = categoryActions || DEFAULT_SETTINGS.categoryActions;
    const skipped = skippedIds instanceof Set ? skippedIds : new Set(skippedIds || []);

    for (const seg of segments) {
      if (!seg) continue;
      if (seg.actionType === "poi" || seg.actionType === "full" || seg.category === "poi_highlight") {
        continue;
      }
      if (skipped.has(seg.id)) continue;

      const rule = actions[seg.category] || "off";
      if (rule !== "auto" && rule !== "prompt") continue;

      if (currentTime >= seg.start && currentTime < seg.end - 0.35) {
        return {
          segment: seg,
          action: seg.actionType === "mute" ? "mute" : rule
        };
      }
    }
    return null;
  }

  function formatTime(seconds) {
    if (!Number.isFinite(seconds) || seconds < 0) return "00:00";
    const total = Math.floor(seconds);
    const hrs = Math.floor(total / 3600);
    const mins = Math.floor((total % 3600) / 60);
    const secs = total % 60;
    const pad = (n) => String(n).padStart(2, "0");
    return hrs > 0 ? `${hrs}:${pad(mins)}:${pad(secs)}` : `${pad(mins)}:${pad(secs)}`;
  }

  function parseTime(input) {
    if (typeof input === "number") return Number.isFinite(input) && input >= 0 ? input : NaN;
    if (typeof input !== "string") return NaN;
    const trimmed = input.trim();
    if (!trimmed) return NaN;
    if (/^\d+(\.\d+)?$/.test(trimmed)) return Number(trimmed);

    const parts = trimmed.split(":").map((p) => Number(p));
    if (parts.some((n) => !Number.isFinite(n) || n < 0)) return NaN;
    if (parts.length === 2) return parts[0] * 60 + parts[1];
    if (parts.length === 3) return parts[0] * 3600 + parts[1] * 60 + parts[2];
    return NaN;
  }

  function validateExportPack(obj) {
    if (!obj || typeof obj !== "object") {
      return { ok: false, error: "Invalid JSON object" };
    }
    if (obj.schema !== PACK_SCHEMA) {
      return { ok: false, error: `Unsupported schema (expected ${PACK_SCHEMA})` };
    }
    if (!obj.videos || typeof obj.videos !== "object" || Array.isArray(obj.videos)) {
      return { ok: false, error: "Missing videos map" };
    }

    const cleaned = {};
    let totalCount = 0;

    for (const [videoId, list] of Object.entries(obj.videos)) {
      if (!videoId || typeof videoId !== "string" || !Array.isArray(list)) continue;
      const valid = [];
      for (const raw of list) {
        const seg = normalizeSegment(raw, videoId);
        if (seg) {
          valid.push(seg);
          totalCount++;
        }
      }
      if (valid.length > 0) {
        cleaned[videoId] = valid;
      }
    }

    return {
      ok: true,
      schema: PACK_SCHEMA,
      exportedAt: obj.exportedAt || new Date().toISOString(),
      videos: cleaned,
      totalCount
    };
  }

  const api = {
    PACK_SCHEMA,
    CATEGORIES,
    DEFAULT_SETTINGS,
    resolveCategory,
    extractVideoId,
    stripBiliPart,
    makeSegmentId,
    normalizeSegment,
    mergeSegments,
    findActiveSkipSegment,
    formatTime,
    parseTime,
    validateExportPack
  };

  if (typeof module === "object" && module.exports) {
    module.exports = api;
  }
  root.LGCore = api;
})(typeof globalThis !== "undefined" ? globalThis : self);
