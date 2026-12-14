const PACK_SCHEMA = "laughing-ghost-segments/v1";
const MAX_BODY_BYTES = 64 * 1024;
const MAX_SEGMENTS_PER_REQUEST = 10;
const MAX_SEGMENTS_PER_VIDEO = 50;
const MAX_TIMESTAMP_SECONDS = 86400; // 24 hours
const MAX_SEGMENT_DURATION_SECONDS = 21600; // 6 hours
const DURATION_TOLERANCE_SECONDS = 5;
const MAX_USER_ID_LENGTH = 128;

const FIFTEEN_MINUTES_MS = 15 * 60 * 1000;
const ONE_DAY_MS = 24 * 60 * 60 * 1000;

const DEFAULT_WRITE_RATE_LIMIT_15M = 20;
const DEFAULT_USERNAME_RATE_LIMIT_DAY = 5;
const DEFAULT_MAX_SUBMISSIONS_PER_IP_VIDEO_DAY = 10;
const DEFAULT_MAX_SUBMISSIONS_PER_IP_DAY = 40;
const DEFAULT_MAX_SUBMISSIONS_PER_OWNER_DAY = 40;

const VALID_CANONICAL_VIDEO_ID_RE = /^bili:(?:BV[0-9A-Za-z]{7,16}|(?:ep|ss|av)\d{1,12})$/;
const VALID_CID_RE = /^\d{1,20}$/;
const VALID_UUID_RE = /^[0-9a-f]{64,66}$/i;
const VALID_HEX_HASH_RE = /^[0-9a-f]{16,64}$/i;
const CONTROL_CHARS_GLOBAL_RE = /[\u0000-\u001f\u007f]/g;
const CONTROL_CHARS_TEST_RE = /[\u0000-\u001f\u007f]/;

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
  "Access-Control-Allow-Headers": "Content-Type, Authorization, X-Client-Name, X-Client-Version"
};

function resolveEnvLimit(raw, defaultVal) {
  if (raw === undefined || raw === null || raw === "") return defaultVal;
  const parsed = Number(raw);
  if (!Number.isFinite(parsed)) return defaultVal;
  if (parsed <= 0) return 0;
  return Math.floor(parsed);
}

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

function jsonResponse(data, status = 200, cacheControl = "no-store", extraHeaders = {}) {
  return new Response(JSON.stringify(data), {
    status,
    headers: {
      "Content-Type": "application/json; charset=utf-8",
      "Cache-Control": cacheControl,
      ...CORS_HEADERS,
      ...extraHeaders
    }
  });
}

function rateLimitResponse(retryAfter, message = "Too many write requests, please try again later") {
  const secs = Math.max(1, Math.ceil(Number(retryAfter) || 1));
  return jsonResponse({ error: message }, 429, "no-store", { "Retry-After": String(secs) });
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

function isValidCanonicalVideoId(canonical) {
  return typeof canonical === "string" && VALID_CANONICAL_VIDEO_ID_RE.test(canonical);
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

async function timingSafeEqualStrings(a, b) {
  const [hashA, hashB] = await Promise.all([sha256Hex(String(a || "")), sha256Hex(String(b || ""))]);
  let diff = 0;
  for (let i = 0; i < hashA.length; i++) {
    diff |= hashA.charCodeAt(i) ^ hashB.charCodeAt(i);
  }
  return diff === 0;
}

async function computeVoterHash(salt, clientIp) {
  return (await sha256Hex(`${salt}:${clientIp}`)).slice(0, 16);
}

async function computeIpHash(salt, clientIp) {
  return (await sha256Hex(`${salt}:ip:${clientIp}`)).slice(0, 16);
}

function isValidHex64(value) {
  return typeof value === "string" && /^[a-f0-9]{64}$/i.test(value.trim());
}

function sanitizeText(raw, maxRunes) {
  const cleaned = String(raw || "").replace(CONTROL_CHARS_GLOBAL_RE, "").trim();
  return Array.from(cleaned).slice(0, maxRunes).join("");
}

function sanitizeUsername(raw) {
  return sanitizeText(raw, 64);
}

function validatePrivateUserID(raw) {
  const trimmed = String(raw || "").trim();
  if (!trimmed || trimmed.length > MAX_USER_ID_LENGTH || CONTROL_CHARS_TEST_RE.test(trimmed)) {
    return "";
  }
  return trimmed;
}

function parseOptionalVideoDuration(raw) {
  if (raw === undefined || raw === null || raw === "") {
    return { ok: true, value: 0 };
  }
  const num = Number(raw);
  if (!Number.isFinite(num) || num < 0 || num > MAX_TIMESTAMP_SECONDS) {
    return { ok: false, error: "Invalid videoDuration" };
  }
  return { ok: true, value: Math.round(num * 1000) / 1000 };
}

function validateSegmentInput({ videoId, cid, start, end, category, actionType, note, videoDuration }) {
  const canonical = toCanonicalVideoId(videoId);
  if (!isValidCanonicalVideoId(canonical)) {
    return { ok: false, status: 400, error: "Invalid videoId" };
  }

  const cleanCid = String(cid === undefined || cid === null ? "" : cid).trim();
  if (cleanCid && !VALID_CID_RE.test(cleanCid)) {
    return { ok: false, status: 400, error: "Invalid cid" };
  }

  const cat = CATEGORY_ALIASES[String(category || "").trim()] || String(category || "").trim();
  if (!VALID_CATEGORIES.has(cat)) {
    return { ok: false, status: 400, error: "Invalid category" };
  }

  const rawAct = String(actionType || "").trim();
  let act = rawAct;
  if (!act) {
    act = cat === "poi_highlight" ? "poi" : "skip";
  } else if (!VALID_ACTIONS.has(act)) {
    return { ok: false, status: 400, error: "Invalid actionType" };
  }

  if (start === undefined || start === null || start === "") {
    return { ok: false, status: 400, error: "Invalid start/end range" };
  }
  const startNum = Number(start);
  const endNum = end === undefined || end === null || end === "" ? startNum : Number(end);
  if (!Number.isFinite(startNum) || !Number.isFinite(endNum)) {
    return { ok: false, status: 400, error: "Invalid start/end range" };
  }

  const rStart = Math.round(startNum * 100) / 100;
  const rEnd = Math.round(endNum * 100) / 100;
  if (rStart < 0 || rEnd < rStart || rStart > MAX_TIMESTAMP_SECONDS || rEnd > MAX_TIMESTAMP_SECONDS) {
    return { ok: false, status: 400, error: "Invalid start/end range" };
  }
  if (act === "full" && (rStart !== 0 || rEnd !== 0)) {
    return { ok: false, status: 400, error: "Full-video segments must have start=0 and end=0" };
  }
  if (act === "skip" || act === "mute") {
    const span = rEnd - rStart;
    if (span < 0.5) {
      return { ok: false, status: 400, error: "Segment must be at least 0.5s long" };
    }
    if (span > MAX_SEGMENT_DURATION_SECONDS) {
      return { ok: false, status: 400, error: "Segment duration exceeds maximum allowed length" };
    }
  }

  const durCheck = parseOptionalVideoDuration(videoDuration);
  if (!durCheck.ok) {
    return { ok: false, status: 400, error: durCheck.error };
  }
  if (durCheck.value > 0 && rEnd > durCheck.value + DURATION_TOLERANCE_SECONDS) {
    return { ok: false, status: 400, error: "Segment exceeds videoDuration" };
  }

  return {
    ok: true,
    value: {
      canonical,
      rawVid: toRawVideoId(canonical),
      cid: cleanCid,
      start: rStart,
      end: rEnd,
      category: cat,
      actionType: act,
      note: sanitizeText(note, 160),
      videoDuration: durCheck.value
    }
  };
}

async function consumeRateLimit(env, bucketKey, limit, windowMs, increment = 1) {
  if (!env.DB || limit <= 0) {
    return { allowed: true, retryAfter: 0 };
  }
  const now = Date.now();
  const resetAt = now + windowMs;
  const row = await env.DB.prepare(
    `INSERT INTO rate_limits (bucket_key, count, reset_at)
     VALUES (?, ?, ?)
     ON CONFLICT(bucket_key) DO UPDATE SET
       count = CASE WHEN rate_limits.reset_at <= ? THEN excluded.count ELSE rate_limits.count + excluded.count END,
       reset_at = CASE WHEN rate_limits.reset_at <= ? THEN excluded.reset_at ELSE rate_limits.reset_at END
     RETURNING count, reset_at`
  )
    .bind(bucketKey, increment, resetAt, now, now)
    .first();

  const count = Number(row?.count || 0);
  const expiresAt = Number(row?.reset_at || resetAt);
  if (count === increment) {
    await env.DB.prepare(`DELETE FROM rate_limits WHERE reset_at <= ?`).bind(now).run();
  }
  if (count > limit) {
    return { allowed: false, retryAfter: Math.max(1, Math.ceil((expiresAt - now) / 1000)) };
  }
  return { allowed: true, retryAfter: 0 };
}

async function guardWrite(env, ipHash) {
  const writeLimit = resolveEnvLimit(env.WRITE_RATE_LIMIT_15M, DEFAULT_WRITE_RATE_LIMIT_15M);
  const res = await consumeRateLimit(env, `write:${ipHash}`, writeLimit, FIFTEEN_MINUTES_MS);
  if (!res.allowed) {
    return rateLimitResponse(res.retryAfter, "Too many write requests, please try again later");
  }
  return null;
}

async function isShadowBanned(env, ownerHash, ipHash) {
  if (!env.DB) return false;
  let userBanned = false;
  let ipBanned = false;

  if (ownerHash) {
    const row = await env.DB.prepare(`SELECT 1 AS hit FROM shadow_banned_users WHERE user_hash = ? LIMIT 1`)
      .bind(ownerHash)
      .first();
    userBanned = Boolean(row);
  }
  if (ipHash) {
    const row = await env.DB.prepare(`SELECT 1 AS hit FROM shadow_banned_ips WHERE ip_hash = ? LIMIT 1`)
      .bind(ipHash)
      .first();
    ipBanned = Boolean(row);
  }

  if (ipBanned && !userBanned && ownerHash) {
    await env.DB.prepare(
      `INSERT INTO shadow_banned_users (user_hash, reason, banned_at)
       VALUES (?, 'propagated-from-banned-ip', ?)
       ON CONFLICT(user_hash) DO NOTHING`
    )
      .bind(ownerHash, Date.now())
      .run();
  }

  return userBanned || ipBanned;
}

async function requireAdmin(request, env) {
  const configured = String(env.ADMIN_TOKEN || "").trim();
  if (!configured) {
    return jsonResponse({ error: "Not found" }, 404);
  }
  const auth = String(request.headers.get("Authorization") || "").trim();
  const prefix = "Bearer ";
  if (!auth.startsWith(prefix)) {
    return jsonResponse({ error: "Missing bearer token" }, 401);
  }
  const provided = auth.slice(prefix.length).trim();
  if (!provided || !(await timingSafeEqualStrings(provided, configured))) {
    return jsonResponse({ error: "Invalid admin token" }, 403);
  }
  return null;
}

async function resolveAdminBanTargets(body, salt) {
  const rawIp = String(body.ip || "").trim();
  const rawIpHash = String(body.ipHash || "").trim().toLowerCase();
  const rawUserID = validatePrivateUserID(body.userID);
  const rawSubmitterHash = String(body.submitterHash || "").trim().toLowerCase();

  const targetIpHash = rawIp
    ? await computeIpHash(salt, rawIp)
    : VALID_HEX_HASH_RE.test(rawIpHash)
      ? rawIpHash
      : "";
  const targetUserHash = rawUserID
    ? await sha256Hex(rawUserID)
    : VALID_HEX_HASH_RE.test(rawSubmitterHash)
      ? rawSubmitterHash
      : "";

  return { rawIp, targetIpHash, targetUserHash };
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

async function hasRegisteredUsername(env, ownerHash) {
  if (!ownerHash || !env.DB) return false;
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

async function findArchiveSegment(env, canonicalVid, uuid) {
  const rawVid = toRawVideoId(canonicalVid);
  const hex2 = (await sha256Hex(rawVid)).slice(0, 2);
  const shard = await fetchAssetJson(env, `/shards/${hex2}.json`);
  const rows = shard?.v?.[rawVid];
  if (!Array.isArray(rows)) return null;
  const hit = rows.find((r) => r[0] === uuid);
  if (!hit) return null;
  return {
    id: hit[0],
    videoId: canonicalVid,
    rawVideoId: rawVid,
    votes: Number(hit[5] || 0),
    actionType: hit[4] || "skip"
  };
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
    ? `SELECT id, video_id, raw_video_id, cid, start_time, end_time, category, action_type, votes, locked, source, note, updated_at
       FROM segments WHERE (video_id = ? OR raw_video_id = ?) AND (cid = ? OR cid = '') AND hidden = 0`
    : `SELECT id, video_id, raw_video_id, cid, start_time, end_time, category, action_type, votes, locked, source, note, updated_at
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
      locked: Number(r.locked || 0),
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
      `SELECT id, video_id, raw_video_id, cid, start_time, end_time, category, action_type, votes, locked, source, note, updated_at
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
          locked: Number(r.locked || 0),
          source: r.source || "cf-node",
          note: r.note || "",
          updatedAt: Number(r.updated_at || 0)
        })
      );
    }
  }

  return Array.from(grouped.values());
}

async function insertValidatedSegmentIntoD1(env, validated, { voterHash, ipHash, submitterHash, banned }) {
  const { canonical, rawVid, cid, start, end, category, actionType, note, videoDuration } = validated;
  const hashPrefix = (await sha256Hex(rawVid)).slice(0, 4);
  const id = await sha256Hex(`${canonical}|${category}|${actionType}|${Math.round(start * 10)}-${Math.round(end * 10)}|${cid}`);
  const now = Date.now();

  const existing = await env.DB.prepare(
    `SELECT id, video_id, raw_video_id, cid, start_time, end_time, category, action_type, votes, locked, hidden, source, note, updated_at
     FROM segments WHERE id = ?`
  )
    .bind(id)
    .first();

  if (existing) {
    if (banned) {
      return {
        ok: true,
        created: false,
        segment: formatSegment({
          id: existing.id,
          videoId: existing.video_id,
          rawVideoId: existing.raw_video_id,
          cid: existing.cid || "",
          start: Number(existing.start_time),
          end: Number(existing.end_time),
          category: existing.category,
          actionType: existing.action_type || "skip",
          votes: Number(existing.votes || 0),
          locked: Number(existing.locked || 0),
          source: existing.source || "cf-node",
          note: existing.note || "",
          updatedAt: Number(existing.updated_at || 0)
        })
      };
    }

    if (Number(existing.votes) <= -2 && existing.action_type !== "full") {
      return { ok: false, status: 403, error: "Not allowed to upvote heavily downvoted segment" };
    }

    await env.DB.prepare(
      `INSERT INTO votes (segment_id, video_id, voter_hash, delta, updated_at)
       VALUES (?, ?, ?, 1, ?)
       ON CONFLICT(segment_id, voter_hash) DO UPDATE SET delta = 1, updated_at = excluded.updated_at`
    )
      .bind(id, canonical, voterHash, now)
      .run();

    const sumRow = await env.DB.prepare(`SELECT COALESCE(SUM(delta), 0) AS total FROM votes WHERE segment_id = ?`)
      .bind(id)
      .first();
    const totalVotes = Number(sumRow?.total || 1);
    await env.DB.prepare(`UPDATE segments SET votes = ?, updated_at = ? WHERE id = ?`).bind(totalVotes, now, id).run();

    return {
      ok: true,
      created: false,
      segment: formatSegment({
        id: existing.id,
        videoId: existing.video_id,
        rawVideoId: existing.raw_video_id,
        cid: existing.cid || "",
        start: Number(existing.start_time),
        end: Number(existing.end_time),
        category: existing.category,
        actionType: existing.action_type || "skip",
        votes: totalVotes,
        locked: Number(existing.locked || 0),
        videoDuration,
        source: existing.source || "cf-node",
        note: existing.note || "",
        updatedAt: now
      })
    };
  }

  if (!banned) {
    const countRow = await env.DB.prepare(
      `SELECT COUNT(*) AS c FROM segments WHERE video_id = ? AND hidden = 0 AND votes > -2`
    )
      .bind(canonical)
      .first();
    if (Number(countRow?.c || 0) >= MAX_SEGMENTS_PER_VIDEO) {
      return { ok: false, status: 429, error: "Too many active segments for this video" };
    }

    const perVideoCap = resolveEnvLimit(env.MAX_SUBMISSIONS_PER_IP_VIDEO_DAY, DEFAULT_MAX_SUBMISSIONS_PER_IP_VIDEO_DAY);
    const vidLimit = await consumeRateLimit(env, `sub-vid:${ipHash}:${canonical}`, perVideoCap, ONE_DAY_MS);
    if (!vidLimit.allowed) {
      return {
        ok: false,
        status: 429,
        retryAfter: vidLimit.retryAfter,
        error: "Too many submissions for this video from your IP today"
      };
    }

    const ipDayCap = resolveEnvLimit(env.MAX_SUBMISSIONS_PER_IP_DAY, DEFAULT_MAX_SUBMISSIONS_PER_IP_DAY);
    const ipLimit = await consumeRateLimit(env, `sub-ip:${ipHash}`, ipDayCap, ONE_DAY_MS);
    if (!ipLimit.allowed) {
      return {
        ok: false,
        status: 429,
        retryAfter: ipLimit.retryAfter,
        error: "Daily submission limit reached for your IP"
      };
    }

    if (submitterHash) {
      const ownerDayCap = resolveEnvLimit(env.MAX_SUBMISSIONS_PER_OWNER_DAY, DEFAULT_MAX_SUBMISSIONS_PER_OWNER_DAY);
      const ownerLimit = await consumeRateLimit(env, `sub-owner:${submitterHash}`, ownerDayCap, ONE_DAY_MS);
      if (!ownerLimit.allowed) {
        return {
          ok: false,
          status: 429,
          retryAfter: ownerLimit.retryAfter,
          error: "Daily submission limit reached for this user"
        };
      }
    }
  }

  const hiddenFlag = banned ? 1 : 0;
  const initialVotes = banned ? 0 : 1;

  const statements = [
    env.DB.prepare(
      `INSERT INTO segments (
         id, video_id, raw_video_id, cid, hash_prefix, start_time, end_time,
         category, action_type, votes, locked, hidden, source, note, submitter_hash, ip_hash, updated_at
       ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?, 'cf-node', ?, ?, ?, ?)`
    ).bind(
      id,
      canonical,
      rawVid,
      cid,
      hashPrefix,
      start,
      end,
      category,
      actionType,
      initialVotes,
      hiddenFlag,
      note,
      submitterHash,
      ipHash,
      now
    )
  ];

  if (!banned) {
    statements.push(
      env.DB.prepare(
        `INSERT INTO votes (segment_id, video_id, voter_hash, delta, updated_at)
         VALUES (?, ?, ?, 1, ?)
         ON CONFLICT(segment_id, voter_hash) DO UPDATE SET delta = 1, updated_at = excluded.updated_at`
      ).bind(id, canonical, voterHash, now)
    );
  }

  await env.DB.batch(statements);

  return {
    ok: true,
    created: true,
    segment: formatSegment({
      id,
      videoId: canonical,
      rawVideoId: rawVid,
      cid,
      start,
      end,
      category,
      actionType,
      votes: 1,
      locked: 0,
      videoDuration,
      source: "cf-node",
      note,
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
        const ipHash = await computeIpHash(salt, clientIp);
        const blocked = await guardWrite(env, ipHash);
        if (blocked) return blocked;

        const body = await readJsonLimited(request);
        const videoID = body.videoID || body.videoId;
        const cid = body.cid || "";
        const list = Array.isArray(body.segments)
          ? body.segments
          : [{ segment: [body.startTime, body.endTime], category: body.category, actionType: body.actionType }];
        if (list.length === 0) {
          return jsonResponse({ error: "At least one segment is required" }, 400);
        }
        if (list.length > MAX_SEGMENTS_PER_REQUEST) {
          return jsonResponse({ error: `Too many segments in a single request (max ${MAX_SEGMENTS_PER_REQUEST})` }, 400);
        }

        const submitterUserID = validatePrivateUserID(body.userID);
        const ownerHash = submitterUserID ? await sha256Hex(submitterUserID) : "";
        if (!ownerHash || !(await hasRegisteredUsername(env, ownerHash))) {
          return jsonResponse(
            { error: "Please set a username before submitting segments.", code: "USERNAME_REQUIRED" },
            403
          );
        }

        const validatedItems = [];
        for (const item of list) {
          const segTuple = Array.isArray(item.segment) ? item.segment : [item.start, item.end];
          const check = validateSegmentInput({
            videoId: videoID,
            cid: item.cid !== undefined && item.cid !== "" ? item.cid : cid,
            start: segTuple[0],
            end: segTuple[1] !== undefined ? segTuple[1] : segTuple[0],
            category: item.category,
            actionType: item.actionType,
            note: item.description || item.note || "",
            videoDuration: body.videoDuration
          });
          if (!check.ok) return jsonResponse({ error: check.error }, check.status);
          validatedItems.push(check.value);
        }

        const voterHash = await computeVoterHash(salt, clientIp);
        const banned = await isShadowBanned(env, ownerHash, ipHash);

        const saved = [];
        for (const validated of validatedItems) {
          const res = await insertValidatedSegmentIntoD1(env, validated, {
            voterHash,
            ipHash,
            submitterHash: ownerHash,
            banned
          });
          if (!res.ok) {
            if (res.status === 429 && res.retryAfter) {
              return rateLimitResponse(res.retryAfter, res.error);
            }
            return jsonResponse({ error: res.error }, res.status);
          }
          saved.push(res.segment);
        }
        return jsonResponse(saved, 200);
      }

      // LaughingGhost direct submission: POST /api/segments
      if (request.method === "POST" && url.pathname === "/api/segments") {
        if (isReadOnly) {
          return jsonResponse({ error: "Node is running in read-only mode" }, 503);
        }
        const ipHash = await computeIpHash(salt, clientIp);
        const blocked = await guardWrite(env, ipHash);
        if (blocked) return blocked;

        const body = await readJsonLimited(request);
        const submitterUserID = validatePrivateUserID(body.userID);
        const ownerHash = submitterUserID ? await sha256Hex(submitterUserID) : "";
        if (!ownerHash || !(await hasRegisteredUsername(env, ownerHash))) {
          return jsonResponse(
            { error: "Please set a username before submitting segments.", code: "USERNAME_REQUIRED" },
            403
          );
        }

        const check = validateSegmentInput({
          videoId: body.videoId || body.videoID,
          cid: body.cid,
          start: body.start,
          end: body.end,
          category: body.category,
          actionType: body.actionType,
          note: body.note || body.description || "",
          videoDuration: body.videoDuration
        });
        if (!check.ok) return jsonResponse({ error: check.error }, check.status);

        const voterHash = await computeVoterHash(salt, clientIp);
        const banned = await isShadowBanned(env, ownerHash, ipHash);
        const res = await insertValidatedSegmentIntoD1(env, check.value, {
          voterHash,
          ipHash,
          submitterHash: ownerHash,
          banned
        });
        if (!res.ok) {
          if (res.status === 429 && res.retryAfter) {
            return rateLimitResponse(res.retryAfter, res.error);
          }
          return jsonResponse({ error: res.error }, res.status);
        }
        return jsonResponse({ segment: res.segment }, res.created ? 201 : 200);
      }

      // Native BilibiliSponsorBlock vote endpoint: POST /api/voteOnSponsorTime?UUID=...&userID=...&type=0|1|20
      if (request.method === "POST" && url.pathname === "/api/voteOnSponsorTime") {
        if (isReadOnly) {
          return jsonResponse({ error: "Node is running in read-only mode" }, 503);
        }
        const ipHash = await computeIpHash(salt, clientIp);
        const blocked = await guardWrite(env, ipHash);
        if (blocked) return blocked;

        const uuid = (url.searchParams.get("UUID") || "").trim();
        const typeParam = url.searchParams.get("type");
        if (!uuid || uuid.length > 128 || CONTROL_CHARS_TEST_RE.test(uuid) || /\s/.test(uuid)) {
          return jsonResponse({ error: "Invalid UUID" }, 400);
        }
        if (typeParam !== null && typeParam !== "" && typeParam !== "0" && typeParam !== "1" && typeParam !== "20") {
          return jsonResponse({ error: "Invalid type parameter" }, 400);
        }

        const rawUserID = validatePrivateUserID(url.searchParams.get("userID"));
        const ownerHash = rawUserID ? await sha256Hex(rawUserID) : "";
        const banned = await isShadowBanned(env, ownerHash, ipHash);

        // Bind voter hash strictly to edge-verified client IP so one attacker cannot rotate userID to wipe segments.
        const voterHash = await computeVoterHash(salt, clientIp);
        const now = Date.now();

        const existingSeg = await env.DB.prepare(
          `SELECT id, video_id, votes, locked, action_type FROM segments WHERE id = ?`
        )
          .bind(uuid)
          .first();

        let canonicalVid = existingSeg?.video_id || "";
        if (!existingSeg) {
          const videoParam = (url.searchParams.get("videoID") || url.searchParams.get("videoId") || "").trim();
          if (videoParam) {
            const candidateCanonical = toCanonicalVideoId(videoParam);
            if (!isValidCanonicalVideoId(candidateCanonical)) {
              return jsonResponse({ error: "Invalid videoId" }, 400);
            }
            const archiveHit = await findArchiveSegment(env, candidateCanonical, uuid);
            if (!archiveHit) {
              return jsonResponse({ error: "Segment not found" }, 404);
            }
            canonicalVid = candidateCanonical;
          } else if (!VALID_UUID_RE.test(uuid)) {
            return jsonResponse({ error: "Invalid UUID" }, 400);
          }
        }

        if (banned) {
          return jsonResponse({ ok: true, UUID: uuid, votes: Number(existingSeg?.votes || 0) }, 200);
        }

        if (existingSeg && Number(existingSeg.locked) !== 0 && typeParam === "0") {
          return jsonResponse({ error: "Vote rejected: segment is locked" }, 403);
        }
        if (existingSeg && Number(existingSeg.votes) <= -2 && existingSeg.action_type !== "full" && (typeParam === "1" || !typeParam)) {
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
        if (existingSeg) {
          await env.DB.prepare(`UPDATE segments SET votes = ?, updated_at = ? WHERE id = ?`)
            .bind(total, now, uuid)
            .run();
        }

        return jsonResponse({ ok: true, UUID: uuid, votes: total }, 200);
      }

      // LaughingGhost vote endpoint: POST /api/vote
      if (request.method === "POST" && url.pathname === "/api/vote") {
        if (isReadOnly) {
          return jsonResponse({ error: "Node is running in read-only mode" }, 503);
        }
        const ipHash = await computeIpHash(salt, clientIp);
        const blocked = await guardWrite(env, ipHash);
        if (blocked) return blocked;

        const body = await readJsonLimited(request);
        const canonical = toCanonicalVideoId(body.videoId || body.videoID);
        const segmentId = String(body.segmentId || body.UUID || "").trim();
        if (!isValidCanonicalVideoId(canonical)) {
          return jsonResponse({ error: "Invalid videoId" }, 400);
        }
        if (!segmentId || segmentId.length > 128 || CONTROL_CHARS_TEST_RE.test(segmentId) || /\s/.test(segmentId)) {
          return jsonResponse({ error: "Invalid segmentId" }, 400);
        }
        const delta = Number(body.delta) >= 0 ? 1 : -1;
        const rawUserID = validatePrivateUserID(body.userID);
        const ownerHash = rawUserID ? await sha256Hex(rawUserID) : "";
        const banned = await isShadowBanned(env, ownerHash, ipHash);
        const voterHash = await computeVoterHash(salt, clientIp);
        const now = Date.now();

        const existingSeg = await env.DB.prepare(
          `SELECT id, video_id, raw_video_id, votes, locked, action_type FROM segments WHERE id = ?`
        )
          .bind(segmentId)
          .first();

        if (existingSeg) {
          const rawVid = toRawVideoId(canonical);
          if (existingSeg.video_id !== canonical && existingSeg.raw_video_id !== rawVid) {
            return jsonResponse({ error: "Segment does not belong to videoId" }, 404);
          }
          if (banned) {
            return jsonResponse({ ok: true, segmentId, votesDelta: Number(existingSeg.votes || 0) });
          }
          if (Number(existingSeg.locked) !== 0 && delta < 0) {
            return jsonResponse({ error: "Vote rejected: segment is locked" }, 403);
          }
          if (Number(existingSeg.votes) <= -2 && existingSeg.action_type !== "full" && delta > 0) {
            return jsonResponse({ error: "Not allowed to upvote heavily downvoted segment" }, 403);
          }
        } else {
          const archiveHit = await findArchiveSegment(env, canonical, segmentId);
          if (!archiveHit) {
            return jsonResponse({ error: "Segment not found" }, 404);
          }
          if (banned) {
            return jsonResponse({ ok: true, segmentId, votesDelta: 0 });
          }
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
        if (existingSeg) {
          await env.DB.prepare(`UPDATE segments SET votes = ?, updated_at = ? WHERE id = ?`)
            .bind(total, now, segmentId)
            .run();
        }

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
        const ipHash = await computeIpHash(salt, clientIp);
        const blocked = await guardWrite(env, ipHash);
        if (blocked) return blocked;

        let body = {};
        try {
          body = await readJsonLimited(request);
        } catch (err) {
          return jsonResponse({ error: err.message }, err.status || 400);
        }
        const userID = validatePrivateUserID(url.searchParams.get("userID") || body.userID);
        const publicUserID = String(url.searchParams.get("publicUserID") || body.publicUserID || "").trim();
        const rawUsername = url.searchParams.get("username") ?? body.username ?? "";
        const cleanUsername = sanitizeUsername(rawUsername);
        if (!userID) {
          return jsonResponse({ error: "Missing or invalid userID" }, 400);
        }
        if (!cleanUsername) {
          return jsonResponse({ error: "Username cannot be empty" }, 400);
        }

        const usernameCap = resolveEnvLimit(env.USERNAME_RATE_LIMIT_DAY, DEFAULT_USERNAME_RATE_LIMIT_DAY);
        const userRate = await consumeRateLimit(env, `user-day:${ipHash}`, usernameCap, ONE_DAY_MS);
        if (!userRate.allowed) {
          return rateLimitResponse(userRate.retryAfter, "Too many username updates from your IP today");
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

      // Operator moderation endpoints (disabled unless ADMIN_TOKEN secret is configured)
      if (request.method === "POST" && url.pathname === "/api/admin/shadowBan") {
        const authErr = await requireAdmin(request, env);
        if (authErr) return authErr;
        if (!env.DB) return jsonResponse({ error: "Database unavailable" }, 503);

        const body = await readJsonLimited(request);
        const { rawIp, targetIpHash, targetUserHash } = await resolveAdminBanTargets(body, salt);
        const reason = sanitizeText(body.reason || "", 160);
        const hideExisting = Boolean(body.hideExisting);

        if (!targetIpHash && !targetUserHash) {
          return jsonResponse({ error: "ip, ipHash, userID, or submitterHash is required" }, 400);
        }

        const now = Date.now();
        const stmts = [];
        if (targetIpHash) {
          stmts.push(
            env.DB.prepare(
              `INSERT INTO shadow_banned_ips (ip_hash, reason, banned_at)
               VALUES (?, ?, ?)
               ON CONFLICT(ip_hash) DO UPDATE SET reason = excluded.reason, banned_at = excluded.banned_at`
            ).bind(targetIpHash, reason, now)
          );
          if (hideExisting) {
            stmts.push(
              env.DB.prepare(
                `UPDATE segments SET hidden = 1, updated_at = ?
                 WHERE source IN ('cf-node', 'go-node', 'node') AND locked = 0 AND ip_hash = ?`
              ).bind(now, targetIpHash)
            );
            if (rawIp) {
              const targetVoterHash = await computeVoterHash(salt, rawIp);
              stmts.push(
                env.DB.prepare(
                  `UPDATE segments SET hidden = 1, updated_at = ?
                   WHERE source IN ('cf-node', 'go-node', 'node') AND locked = 0
                     AND id IN (SELECT segment_id FROM votes WHERE voter_hash = ? AND delta > 0)`
                ).bind(now, targetVoterHash)
              );
            }
          }
        }
        if (targetUserHash) {
          stmts.push(
            env.DB.prepare(
              `INSERT INTO shadow_banned_users (user_hash, reason, banned_at)
               VALUES (?, ?, ?)
               ON CONFLICT(user_hash) DO UPDATE SET reason = excluded.reason, banned_at = excluded.banned_at`
            ).bind(targetUserHash, reason, now)
          );
          if (hideExisting) {
            stmts.push(
              env.DB.prepare(
                `UPDATE segments SET hidden = 1, updated_at = ?
                 WHERE source IN ('cf-node', 'go-node', 'node') AND locked = 0 AND submitter_hash = ?`
              ).bind(now, targetUserHash)
            );
          }
        }

        await env.DB.batch(stmts);
        return jsonResponse({ ok: true, ipHash: targetIpHash || null, submitterHash: targetUserHash || null });
      }

      if (request.method === "POST" && url.pathname === "/api/admin/unban") {
        const authErr = await requireAdmin(request, env);
        if (authErr) return authErr;
        if (!env.DB) return jsonResponse({ error: "Database unavailable" }, 503);

        const body = await readJsonLimited(request);
        const { targetIpHash, targetUserHash } = await resolveAdminBanTargets(body, salt);

        if (!targetIpHash && !targetUserHash) {
          return jsonResponse({ error: "ip, ipHash, userID, or submitterHash is required" }, 400);
        }

        const stmts = [];
        if (targetIpHash) {
          stmts.push(env.DB.prepare(`DELETE FROM shadow_banned_ips WHERE ip_hash = ?`).bind(targetIpHash));
        }
        if (targetUserHash) {
          stmts.push(env.DB.prepare(`DELETE FROM shadow_banned_users WHERE user_hash = ?`).bind(targetUserHash));
        }
        await env.DB.batch(stmts);
        return jsonResponse({ ok: true });
      }

      if (request.method === "POST" && url.pathname === "/api/admin/lockSegment") {
        const authErr = await requireAdmin(request, env);
        if (authErr) return authErr;
        if (!env.DB) return jsonResponse({ error: "Database unavailable" }, 503);

        const body = await readJsonLimited(request);
        const segId = String(body.segmentId || body.UUID || "").trim();
        if (!segId) return jsonResponse({ error: "Missing segmentId" }, 400);
        const lockedVal = body.locked ? 1 : 0;

        const res = await env.DB.prepare(`UPDATE segments SET locked = ?, updated_at = ? WHERE id = ?`)
          .bind(lockedVal, Date.now(), segId)
          .run();
        if (Number(res?.meta?.changes || 0) === 0) {
          return jsonResponse({ error: "Segment not found" }, 404);
        }
        return jsonResponse({ ok: true, segmentId: segId, locked: Boolean(lockedVal) });
      }

      if (request.method === "GET" && url.pathname === "/api/admin/audit") {
        const authErr = await requireAdmin(request, env);
        if (authErr) return authErr;
        if (!env.DB) return jsonResponse({ error: "Database unavailable" }, 503);

        const limit = Math.max(1, Math.min(100, Number(url.searchParams.get("limit") || 25) || 25));
        const now = Date.now();
        const [countsRow, usersRes, votersRes, recentRes] = await Promise.all([
          env.DB.prepare(
            `SELECT
               (SELECT COUNT(*) FROM segments) AS totalSegments,
               (SELECT COUNT(*) FROM segments WHERE hidden = 0 AND votes > -2) AS activeSegments,
               (SELECT COUNT(*) FROM segments WHERE hidden != 0) AS hiddenSegments,
               (SELECT COUNT(*) FROM segments WHERE votes <= -2) AS downvotedSegments,
               (SELECT COUNT(*) FROM segments WHERE locked != 0) AS lockedSegments,
               (SELECT COUNT(*) FROM votes) AS totalVotes,
               (SELECT COUNT(DISTINCT voter_hash) FROM votes) AS uniqueVoters,
               (SELECT COUNT(*) FROM usernames) AS totalUsernames,
               (SELECT COUNT(*) FROM shadow_banned_ips) AS shadowBannedIps,
               (SELECT COUNT(*) FROM shadow_banned_users) AS shadowBannedUsers,
               (SELECT COUNT(*) FROM rate_limits WHERE reset_at > ?) AS activeRateLimitBuckets`
          )
            .bind(now)
            .first(),
          env.DB.prepare(
            `SELECT
               u.public_user_id,
               u.owner_hash,
               u.username,
               u.updated_at,
               (SELECT COUNT(*) FROM segments s WHERE s.submitter_hash = u.owner_hash) AS submittedSegments,
               (SELECT COUNT(*) FROM segments s WHERE s.submitter_hash = u.owner_hash AND s.hidden = 0 AND s.votes > -2) AS activeSubmittedSegments
             FROM usernames u
             ORDER BY u.updated_at DESC
             LIMIT ?`
          )
            .bind(limit)
            .all(),
          env.DB.prepare(
            `SELECT voter_hash, COUNT(*) AS voteCount, SUM(delta) AS netDelta, MAX(updated_at) AS lastSeenAt
             FROM votes
             GROUP BY voter_hash
             ORDER BY lastSeenAt DESC
             LIMIT ?`
          )
            .bind(limit)
            .all(),
          env.DB.prepare(
            `SELECT id, video_id, cid, start_time, end_time, category, action_type, votes, locked, hidden, note, submitter_hash, ip_hash, updated_at
             FROM segments
             ORDER BY updated_at DESC
             LIMIT ?`
          )
            .bind(limit)
            .all()
        ]);

        return jsonResponse({
          ok: true,
          auditedAt: new Date(now).toISOString(),
          counts: countsRow || {},
          activeUsers: (usersRes?.results || []).map((u) => ({
            publicUserId: u.public_user_id || "",
            ownerHash: u.owner_hash || "",
            username: u.username,
            submittedSegments: Number(u.submittedSegments || 0),
            activeSubmittedSegments: Number(u.activeSubmittedSegments || 0),
            updatedAt: Number(u.updated_at || 0)
          })),
          activeVoters: (votersRes?.results || []).map((v) => ({
            voterHash: v.voter_hash,
            voteCount: Number(v.voteCount || 0),
            netDelta: Number(v.netDelta || 0),
            lastSeenAt: Number(v.lastSeenAt || 0)
          })),
          recentSegments: (recentRes?.results || []).map((s) => ({
            id: s.id,
            videoId: s.video_id,
            cid: s.cid || "",
            start: Number(s.start_time),
            end: Number(s.end_time),
            category: s.category,
            actionType: s.action_type || "skip",
            votes: Number(s.votes || 0),
            locked: Number(s.locked || 0),
            hidden: Number(s.hidden || 0),
            note: s.note || "",
            submitterHash: s.submitter_hash || "",
            ipHash: s.ip_hash || "",
            updatedAt: Number(s.updated_at || 0)
          }))
        });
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
            `SELECT id, video_id, raw_video_id, cid, start_time, end_time, category, action_type, votes, locked, source, note, updated_at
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
                locked: Number(r.locked || 0),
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
