const PACK_SCHEMA = "laughing-ghost-segments/v1";
const MAX_BODY_BYTES = 64 * 1024;
const MAX_SEGMENTS_PER_REQUEST = 10;
const MAX_SEGMENTS_PER_VIDEO = 50;

const VALID_CATEGORIES = new Set([
  "sponsor",
  "selfpromo",
  "intro",
  "outro",
  "interaction",
  "poi_highlight",
  "padding",
  "exclusive_access",
  "filler",
  "preview",
  "music_offtopic",
  "jumpscare"
]);

const CATEGORY_ALIASES = { highlight: "poi_highlight" };
const VALID_ACTIONS = new Set(["skip", "full", "poi", "mute"]);

const CORS_HEADERS = {
  "Access-Control-Allow-Origin": "*",
  "Access-Control-Allow-Methods": "GET, POST, OPTIONS",
  "Access-Control-Allow-Headers": "Content-Type, X-Client-Name, X-Client-Version"
};

async function readJsonLimited(request) {
  const raw = await request.text();
  if (new TextEncoder().encode(raw).length > MAX_BODY_BYTES) {
    throw Object.assign(new Error("Payload too large"), { status: 413 });
  }
  if (!raw.trim()) return {};
  try {
    return JSON.parse(raw);
  } catch (_) {
    throw Object.assign(new Error("Malformed JSON body"), { status: 400 });
  }
}

function jsonResponse(data, status = 200, cacheControl = "no-store") {
  return new Response(JSON.stringify(data), {
    status,
    headers: {
      "Content-Type": "application/json; charset=utf-8",
      "Cache-Control": cacheControl,
      ...CORS_HEADERS
    }
  });
}

function stripBiliPart(videoId) {
  return String(videoId || "").replace(/^(bili:BV[0-9A-Za-z]+):p\d+$/, "$1");
}

function toCanonicalVideoId(input) {
  const trimmed = String(input || "").trim();
  if (!trimmed) return "";
  if (/^(bili|yt|web):/.test(trimmed)) return stripBiliPart(trimmed);
  if (/^BV[0-9A-Za-z]+$/i.test(trimmed)) return `bili:BV${trimmed.slice(2)}`;
  return trimmed;
}

function toRawVideoId(canonical) {
  const base = stripBiliPart(String(canonical || "").trim());
  if (base.startsWith("bili:")) return base.slice(5);
  if (base.startsWith("yt:")) return base.slice(3);
  return base;
}

async function sha256Hex(str) {
  const bytes = new TextEncoder().encode(str);
  const digest = await crypto.subtle.digest("SHA-256", bytes);
  return Array.from(new Uint8Array(digest))
    .map((b) => b.toString(16).padStart(2, "0"))
    .join("");
}

function isValidHex64(value) {
  return typeof value === "string" && /^[a-f0-9]{64}$/i.test(value.trim());
}

function sanitizeUsername(raw) {
  const cleaned = String(raw || "").replace(/[\u0000-\u001f\u007f]/g, "").trim();
  return Array.from(cleaned).slice(0, 64).join("");
}

async function lookupUsernameInfo(env, publicUserID, privateUserID) {
  const pub = String(publicUserID || "").trim();
  const priv = String(privateUserID || "").trim();
  if (env.DB) {
    if (isValidHex64(pub)) {
      const row = await env.DB.prepare(`SELECT username FROM usernames WHERE public_user_id = ?`)
        .bind(pub.toLowerCase())
        .first();
      if (row && row.username) return { userName: row.username, hasCustomUsername: true };
    }
    if (priv) {
      const ownerHash = await sha256Hex(priv);
      const row = await env.DB.prepare(
        `SELECT username FROM usernames WHERE owner_hash = ? OR public_user_id = ? ORDER BY updated_at DESC LIMIT 1`
      )
        .bind(ownerHash, ownerHash)
        .first();
      if (row && row.username) return { userName: row.username, hasCustomUsername: true };
    }
  }
  return { userName: "", hasCustomUsername: false };
}

async function hasRegisteredUsername(env, privateUserID) {
  const priv = String(privateUserID || "").trim();
  if (!priv || !env.DB) return false;
  const ownerHash = await sha256Hex(priv);
  const row = await env.DB.prepare(
    `SELECT username FROM usernames WHERE owner_hash = ? OR public_user_id = ? ORDER BY updated_at DESC LIMIT 1`
  )
    .bind(ownerHash, ownerHash)
    .first();
  return Boolean(row && row.username);
}

/** Format a segment with BOTH native BilibiliSponsorBlock fields (UUID, segment: [s, e]) and clean LG fields. */
function formatSegment(seg) {
  return {
    UUID: seg.id,
    id: seg.id,
    videoId: seg.videoId,
    rawVideoId: seg.rawVideoId,
    segment: [seg.start, seg.end],
    start: seg.start,
    end: seg.end,
    category: seg.category,
    actionType: seg.actionType || "skip",
    cid: seg.cid || "",
    votes: Number(seg.votes || 0),
    locked: Number(seg.locked || 0),
    videoDuration: Number(seg.videoDuration || 0),
    description: seg.note || "",
    source: seg.source || "cf-node",
    note: seg.note || "",
    updatedAt: Number(seg.updatedAt || 0)
  };
}

function decodeShardRows(rawVid, canonicalVid, compactRows, sourceLabel) {
  if (!Array.isArray(compactRows)) return [];
  return compactRows.map((r) =>
    formatSegment({
      id: r[0],
      videoId: canonicalVid,
      rawVideoId: rawVid,
      start: r[1],
      end: r[2],
      category: r[3],
      actionType: r[4] || "skip",
      votes: Number(r[5] || 0),
      cid: r[6] || "",
      source: sourceLabel,
      note: "",
      updatedAt: Number(r[7] || 0)
    })
  );
}

async function fetchAssetJson(env, assetPath) {
  if (!env.ASSETS) return null;
  const resp = await env.ASSETS.fetch(new Request(`https://assets.local${assetPath}`));
  if (!resp.ok) return null;
  return resp.json();
}

async function getVoteDeltasForVideo(env, canonicalVid) {
  if (!env.DB) return new Map();
  const { results } = await env.DB.prepare(
    `SELECT segment_id, SUM(delta) AS delta_sum FROM votes WHERE video_id = ? GROUP BY segment_id`
  )
    .bind(canonicalVid)
    .all();
  const map = new Map();
  for (const row of results || []) {
    map.set(row.segment_id, Number(row.delta_sum || 0));
  }
  return map;
}

async function getD1SegmentsForVideo(env, canonicalVid, rawVid, cid) {
  if (!env.DB) return [];
  const sql = cid
    ? `SELECT id, video_id, raw_video_id, cid, start_time, end_time, category, action_type, votes, source, note, updated_at
       FROM segments WHERE (video_id = ? OR raw_video_id = ?) AND (cid = ? OR cid = '') AND hidden = 0`
    : `SELECT id, video_id, raw_video_id, cid, start_time, end_time, category, action_type, votes, source, note, updated_at
       FROM segments WHERE (video_id = ? OR raw_video_id = ?) AND hidden = 0`;
  const stmt = cid
    ? env.DB.prepare(sql).bind(canonicalVid, rawVid, cid)
    : env.DB.prepare(sql).bind(canonicalVid, rawVid);
  const { results } = await stmt.all();
  return (results || []).map((r) =>
    formatSegment({
      id: r.id,
      videoId: r.video_id,
      rawVideoId: r.raw_video_id,
      cid: r.cid || "",
      start: Number(r.start_time),
      end: Number(r.end_time),
      category: r.category,
      actionType: r.action_type || "skip",
      votes: Number(r.votes || 0),
      source: r.source || "cf-node",
      note: r.note || "",
      updatedAt: Number(r.updated_at || 0)
    })
  );
}

async function queryMergedSegments(env, videoId, cid = "") {
  const canonical = toCanonicalVideoId(videoId);
  const rawVid = toRawVideoId(canonical);
  const hash = await sha256Hex(rawVid);
  const hex2 = hash.slice(0, 2);

  const [shard, d1Segs, voteDeltas] = await Promise.all([
    fetchAssetJson(env, `/shards/${hex2}.json`),
    getD1SegmentsForVideo(env, canonical, rawVid, cid),
    getVoteDeltasForVideo(env, canonical)
  ]);

  const byId = new Map();

  if (shard && shard.v && Array.isArray(shard.v[rawVid])) {
    const archiveSegs = decodeShardRows(rawVid, canonical, shard.v[rawVid], "archive:2026-11-22");
    for (const seg of archiveSegs) {
      if (cid && seg.cid && seg.cid !== cid) continue;
      const delta = voteDeltas.get(seg.id) || 0;
      const adjusted = { ...seg, votes: seg.votes + delta };
      if (adjusted.votes > -2) {
        byId.set(adjusted.id, adjusted);
      }
    }
  }

  for (const seg of d1Segs) {
    if (seg.votes > -2) {
      byId.set(seg.id, seg);
    }
  }

  return Array.from(byId.values()).sort((a, b) => {
    if (a.start !== b.start) return a.start - b.start;
    return b.votes - a.votes;
  });
}

async function queryByHashPrefix(env, prefix, onlyFullLabels = false) {
  const clean = prefix.toLowerCase();
  const hex2 = clean.slice(0, 2);
  const sub2 = clean.slice(2, 4);
  const shard = await fetchAssetJson(env, `/shards/${hex2}.json`);
  const grouped = new Map();

  if (shard && shard.v && shard.p && Array.isArray(shard.p[sub2])) {
    for (const rawVid of shard.p[sub2]) {
      const fullHash = await sha256Hex(rawVid);
      if (!fullHash.startsWith(clean)) continue;
      const rows = shard.v[rawVid];
      if (!Array.isArray(rows)) continue;
      const canonical = toCanonicalVideoId(rawVid);
      const decoded = decodeShardRows(rawVid, canonical, rows, "archive:2026-11-22").filter(
        (s) => !onlyFullLabels || s.actionType === "full"
      );
      if (decoded.length === 0) continue;
      grouped.set(rawVid, {
        videoID: rawVid,
        videoId: canonical,
        hash: fullHash,
        segments: decoded
      });
    }
  }

  if (env.DB) {
    const { results } = await env.DB.prepare(
      `SELECT id, video_id, raw_video_id, cid, start_time, end_time, category, action_type, votes, source, note, updated_at
       FROM segments WHERE hash_prefix LIKE ? AND hidden = 0 AND votes > -2`
    )
      .bind(`${clean.slice(0, 4)}%`)
      .all();

    for (const r of results || []) {
      const actionType = r.action_type || "skip";
      if (onlyFullLabels && actionType !== "full") continue;
      const fullHash = await sha256Hex(r.raw_video_id);
      if (!fullHash.startsWith(clean)) continue;
      if (!grouped.has(r.raw_video_id)) {
        grouped.set(r.raw_video_id, {
          videoID: r.raw_video_id,
          videoId: r.video_id,
          hash: fullHash,
          segments: []
        });
      }
      grouped.get(r.raw_video_id).segments.push(
        formatSegment({
          id: r.id,
          videoId: r.video_id,
          rawVideoId: r.raw_video_id,
          cid: r.cid || "",
          start: Number(r.start_time),
          end: Number(r.end_time),
          category: r.category,
          actionType,
          votes: Number(r.votes || 0),
          source: r.source || "cf-node",
          note: r.note || "",
          updatedAt: Number(r.updated_at || 0)
        })
      );
    }
  }

  return Array.from(grouped.values());
}

async function insertSegmentIntoD1(env, { videoId, cid, start, end, category, actionType, note, voterHash }) {
  const canonical = toCanonicalVideoId(videoId);
  if (!canonical || canonical.length > 128) {
    return { ok: false, status: 400, error: "Invalid videoId" };
  }
  const cat = CATEGORY_ALIASES[category] || category;
  if (!VALID_CATEGORIES.has(cat)) {
    return { ok: false, status: 400, error: "Invalid category" };
  }
  const act = VALID_ACTIONS.has(actionType) ? actionType : cat === "poi_highlight" ? "poi" : "skip";
  const rStart = Math.round(Number(start) * 100) / 100;
  const rEnd = end === undefined || end === null ? rStart : Math.round(Number(end) * 100) / 100;
  if (!Number.isFinite(rStart) || !Number.isFinite(rEnd) || rStart < 0 || rEnd < rStart) {
    return { ok: false, status: 400, error: "Invalid start/end range" };
  }
  if ((act === "skip" || act === "mute") && rEnd - rStart < 0.5) {
    return { ok: false, status: 400, error: "Segment must be at least 0.5s long" };
  }

  const rawVid = toRawVideoId(canonical);
  const hashPrefix = (await sha256Hex(rawVid)).slice(0, 4);
  const id = await sha256Hex(`${canonical}|${cat}|${act}|${Math.round(rStart * 10)}-${Math.round(rEnd * 10)}|${cid || ""}`);
  const cleanCid = String(cid || "").slice(0, 64);
  const cleanNote = String(note || "").slice(0, 160);
  const now = Date.now();

  const existing = await env.DB.prepare(`SELECT id FROM segments WHERE id = ?`).bind(id).first();
  if (!existing) {
    const countRow = await env.DB.prepare(
      `SELECT COUNT(*) AS c FROM segments WHERE video_id = ? AND hidden = 0 AND votes > -2`
    )
      .bind(canonical)
      .first();
    if (Number(countRow?.c || 0) >= MAX_SEGMENTS_PER_VIDEO) {
      return { ok: false, status: 429, error: "Too many active segments for this video" };
    }
  }

  await env.DB.batch([
    env.DB.prepare(
      `INSERT INTO segments (id, video_id, raw_video_id, cid, hash_prefix, start_time, end_time, category, action_type, votes, hidden, source, note, updated_at)
       VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 1, 0, 'cf-node', ?, ?)
       ON CONFLICT(id) DO UPDATE SET updated_at = excluded.updated_at`
    ).bind(id, canonical, rawVid, cleanCid, hashPrefix, rStart, rEnd, cat, act, cleanNote, now),
    env.DB.prepare(
      `INSERT INTO votes (segment_id, video_id, voter_hash, delta, updated_at)
       VALUES (?, ?, ?, 1, ?)
       ON CONFLICT(segment_id, voter_hash) DO UPDATE SET delta = 1, updated_at = excluded.updated_at`
    ).bind(id, canonical, voterHash, now)
  ]);

  return {
    ok: true,
    segment: formatSegment({
      id,
      videoId: canonical,
      rawVideoId: rawVid,
      cid: cleanCid,
      start: rStart,
      end: rEnd,
      category: cat,
      actionType: act,
      votes: 1,
      source: "cf-node",
      note: cleanNote,
      updatedAt: now
    })
  };
}

export default {
  async fetch(request, env) {
    if (request.method === "OPTIONS") {
      return new Response(null, { status: 204, headers: CORS_HEADERS });
    }

    const url = new URL(request.url);
    const clientIp = (request.headers.get("CF-Connecting-IP") || "anon").trim();
    const salt = env.VOTER_SALT || "laughing-ghost-cf-salt-v1";
    const isReadOnly = !env.DB || String(env.READ_ONLY || "").toLowerCase() === "true";

    try {
      // Native BilibiliSponsorBlock readiness endpoint
      if (request.method === "GET" && url.pathname === "/api/ready") {
        return jsonResponse({ ok: true, status: "ready" }, 200);
      }

      if (request.method === "GET" && url.pathname === "/health") {
        const manifest = (await fetchAssetJson(env, "/shards/manifest.json")) || {
          videos: 0,
          activeSegments: 0,
          shards: 0
        };
        let liveSegments = 0;
        if (env.DB) {
          const row = await env.DB.prepare(`SELECT COUNT(*) AS c FROM segments WHERE hidden = 0 AND votes > -2`).first();
          liveSegments = Number(row?.c || 0);
        }
        return jsonResponse({
          ok: true,
          node: env.NODE_NAME || "bili-cleaner-cf-node",
          version: "1.0.0",
          protocol: ["laughing-ghost-v1", "bilibili-sponsorblock-v0.18"],
          storage: env.DB ? "edge-shards+d1" : "edge-shards-readonly",
          readOnly: isReadOnly,
          archiveVideos: manifest.videos,
          archiveSegments: manifest.activeSegments,
          liveSegments,
          archive: manifest.archive || {}
        });
      }

      if (request.method === "GET" && url.pathname === "/api/segments") {
        const videoId = url.searchParams.get("videoId") || url.searchParams.get("videoID");
        const cid = url.searchParams.get("cid") || "";
        if (!videoId) {
          return jsonResponse({ error: "Missing videoId query parameter" }, 400);
        }
        const segments = await queryMergedSegments(env, videoId, cid);
        return jsonResponse({ videoId, segments }, 200, "public, max-age=30");
      }

      // Native BilibiliSponsorBlock k-anonymity prefix endpoint: GET /api/skipSegments/<4-8 hex chars>
      const prefixMatch = request.method === "GET" && url.pathname.match(/^\/api\/skipSegments\/([0-9a-fA-F]{4,8})$/);
      if (prefixMatch) {
        const items = await queryByHashPrefix(env, prefixMatch[1], false);
        if (items.length === 0) {
          return jsonResponse([], 404, "public, max-age=30");
        }
        return jsonResponse(items, 200, "public, max-age=60");
      }

      // Native BilibiliSponsorBlock full-video labels endpoint: GET /api/videoLabels/<4-8 hex chars>
      const labelMatch = request.method === "GET" && url.pathname.match(/^\/api\/videoLabels\/([0-9a-fA-F]{4,8})$/);
      if (labelMatch) {
        const items = await queryByHashPrefix(env, labelMatch[1], true);
        if (items.length === 0) {
          return jsonResponse([], 404, "public, max-age=30");
        }
        return jsonResponse(items, 200, "public, max-age=60");
      }

      // Native BilibiliSponsorBlock segment submission: POST /api/skipSegments
      if (request.method === "POST" && url.pathname === "/api/skipSegments") {
        if (isReadOnly) {
          return jsonResponse({ error: "Node is running in read-only mode" }, 503);
        }
        const body = await readJsonLimited(request);
        const videoID = body.videoID || body.videoId;
        const cid = body.cid || "";
        // Bind voter hash strictly to edge-verified client IP so caller-supplied userID cannot sybil-rotate.
        const voterHash = (await sha256Hex(`${salt}:${clientIp}`)).slice(0, 16);
        const list = Array.isArray(body.segments)
          ? body.segments
          : [{ segment: [body.startTime, body.endTime], category: body.category, actionType: body.actionType }];
        if (list.length > MAX_SEGMENTS_PER_REQUEST) {
          return jsonResponse({ error: `Too many segments in a single request (max ${MAX_SEGMENTS_PER_REQUEST})` }, 400);
        }

        const submitterUserID = String(body.userID || "").trim();
        if (!submitterUserID || !(await hasRegisteredUsername(env, submitterUserID))) {
          return jsonResponse(
            { error: "Please set a username before submitting segments.", code: "USERNAME_REQUIRED" },
            403
          );
        }

        const saved = [];
        for (const item of list) {
          const segTuple = Array.isArray(item.segment) ? item.segment : [item.start, item.end];
          const res = await insertSegmentIntoD1(env, {
            videoId: videoID,
            cid: item.cid || cid,
            start: segTuple[0],
            end: segTuple[1] !== undefined ? segTuple[1] : segTuple[0],
            category: item.category,
            actionType: item.actionType,
            note: item.description || item.note || "",
            voterHash
          });
          if (!res.ok) return jsonResponse({ error: res.error }, res.status);
          saved.push(res.segment);
        }
        return jsonResponse(saved, 200);
      }

      // LaughingGhost direct submission: POST /api/segments
      if (request.method === "POST" && url.pathname === "/api/segments") {
        if (isReadOnly) {
          return jsonResponse({ error: "Node is running in read-only mode" }, 503);
        }
        const body = await readJsonLimited(request);
        const submitterUserID = String(body.userID || "").trim();
        if (!submitterUserID || !(await hasRegisteredUsername(env, submitterUserID))) {
          return jsonResponse(
            { error: "Please set a username before submitting segments.", code: "USERNAME_REQUIRED" },
            403
          );
        }
        const voterHash = (await sha256Hex(`${salt}:${clientIp}`)).slice(0, 16);
        const res = await insertSegmentIntoD1(env, {
          videoId: body.videoId || body.videoID,
          cid: body.cid,
          start: body.start,
          end: body.end,
          category: body.category,
          actionType: body.actionType,
          note: body.note,
          voterHash
        });
        if (!res.ok) return jsonResponse({ error: res.error }, res.status);
        return jsonResponse({ segment: res.segment }, 201);
      }

      // Native BilibiliSponsorBlock vote endpoint: POST /api/voteOnSponsorTime?UUID=...&userID=...&type=0|1|20
      if (request.method === "POST" && url.pathname === "/api/voteOnSponsorTime") {
        if (isReadOnly) {
          return jsonResponse({ error: "Node is running in read-only mode" }, 503);
        }
        const uuid = (url.searchParams.get("UUID") || "").trim();
        const typeParam = url.searchParams.get("type");
        if (!uuid) return jsonResponse({ error: "Missing UUID" }, 400);

        // Bind voter hash strictly to edge-verified client IP so one attacker cannot rotate userID to wipe segments.
        const voterHash = (await sha256Hex(`${salt}:${clientIp}`)).slice(0, 16);
        const now = Date.now();

        // Locate video_id if segment exists in D1; otherwise store under "" so UUID lookup still works
        const existingSeg = await env.DB.prepare(`SELECT video_id, votes, action_type FROM segments WHERE id = ?`).bind(uuid).first();
        const canonicalVid = existingSeg?.video_id || url.searchParams.get("videoID") || "";

        if (existingSeg && Number(existingSeg.votes) <= -2 && existingSeg.action_type !== "full" && typeParam === "1") {
          return jsonResponse({ error: "Not allowed to upvote heavily downvoted segment" }, 403);
        }

        if (typeParam === "20") {
          await env.DB.prepare(`DELETE FROM votes WHERE segment_id = ? AND voter_hash = ?`)
            .bind(uuid, voterHash)
            .run();
        } else {
          const delta = typeParam === "0" ? -1 : 1;
          await env.DB.prepare(
            `INSERT INTO votes (segment_id, video_id, voter_hash, delta, updated_at)
             VALUES (?, ?, ?, ?, ?)
             ON CONFLICT(segment_id, voter_hash) DO UPDATE SET delta = excluded.delta, updated_at = excluded.updated_at`
          )
            .bind(uuid, canonicalVid, voterHash, delta, now)
            .run();
        }

        const sumRow = await env.DB.prepare(`SELECT COALESCE(SUM(delta), 0) AS total FROM votes WHERE segment_id = ?`)
          .bind(uuid)
          .first();
        const total = Number(sumRow?.total || 0);
        await env.DB.prepare(`UPDATE segments SET votes = ?, updated_at = ? WHERE id = ?`)
          .bind(total, now, uuid)
          .run();

        return jsonResponse({ ok: true, UUID: uuid, votes: total }, 200);
      }

      // LaughingGhost vote endpoint: POST /api/vote
      if (request.method === "POST" && url.pathname === "/api/vote") {
        if (isReadOnly) {
          return jsonResponse({ error: "Node is running in read-only mode" }, 503);
        }
        const body = await readJsonLimited(request);
        const canonical = toCanonicalVideoId(body.videoId || body.videoID);
        const segmentId = String(body.segmentId || body.UUID || "").trim();
        if (!canonical || !segmentId) {
          return jsonResponse({ error: "Missing videoId or segmentId" }, 400);
        }
        const delta = Number(body.delta) >= 0 ? 1 : -1;
        const voterHash = (await sha256Hex(`${salt}:${clientIp}`)).slice(0, 16);
        const now = Date.now();

        const existingSeg = await env.DB.prepare(`SELECT votes, action_type FROM segments WHERE id = ?`).bind(segmentId).first();
        if (existingSeg && Number(existingSeg.votes) <= -2 && existingSeg.action_type !== "full" && delta > 0) {
          return jsonResponse({ error: "Not allowed to upvote heavily downvoted segment" }, 403);
        }

        await env.DB.prepare(
          `INSERT INTO votes (segment_id, video_id, voter_hash, delta, updated_at)
           VALUES (?, ?, ?, ?, ?)
           ON CONFLICT(segment_id, voter_hash) DO UPDATE SET delta = excluded.delta, updated_at = excluded.updated_at`
        )
          .bind(segmentId, canonical, voterHash, delta, now)
          .run();

        const sumRow = await env.DB.prepare(`SELECT COALESCE(SUM(delta), 0) AS total FROM votes WHERE segment_id = ?`)
          .bind(segmentId)
          .first();
        const total = Number(sumRow?.total || 0);
        await env.DB.prepare(`UPDATE segments SET votes = ?, updated_at = ? WHERE id = ?`)
          .bind(total, now, segmentId)
          .run();

        return jsonResponse({ ok: true, segmentId, votesDelta: total });
      }

      // Native lightweight compatibility stubs so BilibiliSponsorBlock UI panels never error
      if (request.method === "POST" && url.pathname === "/api/viewedVideoSponsorTime") {
        return jsonResponse({ ok: true }, 200);
      }

      if (request.method === "GET" && url.pathname === "/api/userInfo") {
        const publicUserID = String(url.searchParams.get("publicUserID") || "").trim();
        const privateUserID = String(url.searchParams.get("userID") || "").trim();
        const { userName, hasCustomUsername } = await lookupUsernameInfo(env, publicUserID, privateUserID);
        return jsonResponse({
          userID: publicUserID,
          userName,
          hasCustomUsername,
          minutesSaved: 0,
          segmentCount: 0,
          ignoredSegmentCount: 0,
          viewCount: 0,
          ignoredViewCount: 0,
          warnings: 0,
          reputation: 0,
          vip: false,
          lastSegmentID: null
        });
      }

      if (request.method === "GET" && url.pathname === "/api/getUsername") {
        const publicUserID = String(url.searchParams.get("publicUserID") || "").trim();
        const privateUserID = String(url.searchParams.get("userID") || "").trim();
        const { userName, hasCustomUsername } = await lookupUsernameInfo(env, publicUserID, privateUserID);
        return jsonResponse({ userName, hasCustomUsername });
      }

      if (request.method === "POST" && url.pathname === "/api/setUsername") {
        if (isReadOnly) {
          return jsonResponse({ error: "Node is temporarily in read-only mode" }, 503);
        }
        let body = {};
        try {
          body = await readJsonLimited(request);
        } catch (err) {
          return jsonResponse({ error: err.message }, err.status || 400);
        }
        const userID = String(url.searchParams.get("userID") || body.userID || "").trim();
        const publicUserID = String(url.searchParams.get("publicUserID") || body.publicUserID || "").trim();
        const rawUsername = url.searchParams.get("username") ?? body.username ?? "";
        const cleanUsername = sanitizeUsername(rawUsername);
        if (!userID) {
          return jsonResponse({ error: "Missing userID" }, 400);
        }
        if (!cleanUsername) {
          return jsonResponse({ error: "Username cannot be empty" }, 400);
        }
        const ownerHash = await sha256Hex(userID);
        const key = isValidHex64(publicUserID) ? publicUserID.toLowerCase() : ownerHash;
        if (env.DB) {
          const existing = await env.DB.prepare(`SELECT owner_hash FROM usernames WHERE public_user_id = ?`)
            .bind(key)
            .first();
          if (existing && existing.owner_hash && existing.owner_hash !== ownerHash) {
            return jsonResponse({ error: "Forbidden" }, 403);
          }
          await env.DB.prepare(
            `INSERT INTO usernames (public_user_id, owner_hash, username, updated_at)
             VALUES (?, ?, ?, ?)
             ON CONFLICT(public_user_id) DO UPDATE SET username = excluded.username, updated_at = excluded.updated_at`
          )
            .bind(key, ownerHash, cleanUsername, Date.now())
            .run();
        }
        return jsonResponse({ ok: true, userName: cleanUsername });
      }

      if (request.method === "GET" && url.pathname === "/api/communityStats") {
        const manifest = (await fetchAssetJson(env, "/shards/manifest.json")) || { videos: 0, activeSegments: 0 };
        return jsonResponse({
          totalVideos: manifest.videos,
          totalSegments: manifest.activeSegments,
          activeUsers: 0
        });
      }

      if (request.method === "GET" && url.pathname === "/api/ota") {
        return jsonResponse({
          schemaVersion: 1,
          data: {
            version: 1,
            nodes: [
              {
                id: "laughing-ghost-primary",
                address: `${url.protocol}//${url.host}`,
                kind: "primary"
              }
            ]
          }
        });
      }

      if (request.method === "GET" && url.pathname === "/api/export") {
        const videoId = url.searchParams.get("videoId") || "";
        const videos = {};
        if (videoId) {
          const canonical = toCanonicalVideoId(videoId);
          const segs = await queryMergedSegments(env, canonical);
          if (segs.length > 0) videos[canonical] = segs;
        } else if (env.DB) {
          const limit = Math.max(1, Math.min(10000, Number(url.searchParams.get("limit") || 2000)));
          const { results } = await env.DB.prepare(
            `SELECT id, video_id, raw_video_id, cid, start_time, end_time, category, action_type, votes, source, note, updated_at
             FROM segments WHERE hidden = 0 AND votes > -2 ORDER BY updated_at DESC LIMIT ?`
          )
            .bind(limit)
            .all();
          for (const r of results || []) {
            if (!videos[r.video_id]) videos[r.video_id] = [];
            videos[r.video_id].push(
              formatSegment({
                id: r.id,
                videoId: r.video_id,
                rawVideoId: r.raw_video_id,
                cid: r.cid || "",
                start: Number(r.start_time),
                end: Number(r.end_time),
                category: r.category,
                actionType: r.action_type || "skip",
                votes: Number(r.votes || 0),
                source: "mirror",
                note: r.note || "",
                updatedAt: Number(r.updated_at || 0)
              })
            );
          }
        }
        return jsonResponse({
          schema: PACK_SCHEMA,
          exportedAt: new Date().toISOString(),
          videos
        });
      }

      // Fall through to static assets (index.html, privacy.html, /shards/*.json)
      if (env.ASSETS) {
        return env.ASSETS.fetch(request);
      }
      return jsonResponse({ error: "Not found" }, 404);
    } catch (err) {
      return jsonResponse({ error: err.message || "Internal server error" }, err.status || 500);
    }
  }
};
