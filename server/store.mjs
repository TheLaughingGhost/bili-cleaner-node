import fs from "node:fs";
import path from "node:path";
import crypto from "node:crypto";
import { DatabaseSync } from "node:sqlite";
import { createRequire } from "node:module";

const require = createRequire(import.meta.url);
const LGCore = require("../extension/shared/core.js");

export function toCanonicalVideoId(input) {
  if (!input || typeof input !== "string") return "";
  const trimmed = input.trim();
  if (/^(bili|yt|web):/.test(trimmed)) {
    return LGCore.stripBiliPart(trimmed);
  }
  if (/^BV[0-9A-Za-z]+$/i.test(trimmed)) {
    return `bili:BV${trimmed.slice(2)}`;
  }
  return trimmed;
}

export function toRawVideoId(canonical) {
  if (!canonical || typeof canonical !== "string") return "";
  const base = LGCore.stripBiliPart(canonical.trim());
  if (base.startsWith("bili:")) return base.slice(5);
  if (base.startsWith("yt:")) return base.slice(3);
  return base;
}

const MAX_TIMESTAMP_SECONDS = 86400;
const MAX_SEGMENT_DURATION_SECONDS = 21600;
const DURATION_TOLERANCE_SECONDS = 5;
const VALID_CANONICAL_VIDEO_ID_RE = /^(?:bili:(?:BV[0-9A-Za-z]{7,16}|(?:ep|ss|av)\d{1,12})|yt:[0-9A-Za-z_-]{11})$/;
const VALID_CID_RE = /^\d{1,20}$/;
const CONTROL_CHARS_GLOBAL_RE = /[\u0000-\u001f\u007f]/g;

export function isValidCanonicalVideoId(canonical) {
  return typeof canonical === "string" && VALID_CANONICAL_VIDEO_ID_RE.test(canonical);
}

export function computeHashPrefix(rawVideoId) {
  return crypto.createHash("sha256").update(rawVideoId).digest("hex").slice(0, 4);
}

export class SegmentStore {
  constructor(dbPath, salt = "laughing-ghost-salt") {
    this.dbPath = dbPath;
    this.salt = salt;
    if (dbPath !== ":memory:") {
      fs.mkdirSync(path.dirname(dbPath), { recursive: true });
    }
    this.db = new DatabaseSync(dbPath);
    this._initSchema();
  }

  _initSchema() {
    this.db.exec(`
      PRAGMA journal_mode = WAL;
      PRAGMA synchronous = NORMAL;

      CREATE TABLE IF NOT EXISTS segments (
        id TEXT PRIMARY KEY,
        video_id TEXT NOT NULL,
        raw_video_id TEXT NOT NULL,
        cid TEXT NOT NULL DEFAULT '',
        hash_prefix TEXT NOT NULL,
        start_time REAL NOT NULL,
        end_time REAL NOT NULL,
        category TEXT NOT NULL,
        action_type TEXT NOT NULL DEFAULT 'skip',
        votes INTEGER NOT NULL DEFAULT 0,
        locked INTEGER NOT NULL DEFAULT 0,
        hidden INTEGER NOT NULL DEFAULT 0,
        views INTEGER NOT NULL DEFAULT 0,
        duration REAL NOT NULL DEFAULT 0,
        source TEXT NOT NULL DEFAULT 'node',
        note TEXT NOT NULL DEFAULT '',
        submitter_hash TEXT NOT NULL DEFAULT '',
        ip_hash TEXT NOT NULL DEFAULT '',
        updated_at INTEGER NOT NULL
      );

      CREATE INDEX IF NOT EXISTS idx_segments_video_id ON segments(video_id);
      CREATE INDEX IF NOT EXISTS idx_segments_raw_vid ON segments(raw_video_id);
      CREATE INDEX IF NOT EXISTS idx_segments_hash_prefix ON segments(hash_prefix);

      CREATE TABLE IF NOT EXISTS votes (
        segment_id TEXT NOT NULL,
        voter_hash TEXT NOT NULL,
        delta INTEGER NOT NULL,
        PRIMARY KEY (segment_id, voter_hash)
      );

      CREATE TABLE IF NOT EXISTS meta (
        key TEXT PRIMARY KEY,
        value TEXT NOT NULL
      );
    `);
    try { this.db.exec(`ALTER TABLE segments ADD COLUMN submitter_hash TEXT NOT NULL DEFAULT ''`); } catch (_) {}
    try { this.db.exec(`ALTER TABLE segments ADD COLUMN ip_hash TEXT NOT NULL DEFAULT ''`); } catch (_) {}
    this.db.exec(`CREATE INDEX IF NOT EXISTS idx_segments_submitter_hash ON segments(submitter_hash)`);
    this.db.exec(`CREATE INDEX IF NOT EXISTS idx_segments_ip_hash ON segments(ip_hash)`);

    this._stmts = {
      byVideo: this.db.prepare(`
        SELECT id, video_id, raw_video_id, cid, start_time, end_time, category,
               action_type, votes, locked, source, note, updated_at
        FROM segments
        WHERE (video_id = ? OR raw_video_id = ?) AND hidden = 0 AND votes > -2
        ORDER BY start_time ASC, votes DESC
      `),
      byVideoAndCid: this.db.prepare(`
        SELECT id, video_id, raw_video_id, cid, start_time, end_time, category,
               action_type, votes, locked, source, note, updated_at
        FROM segments
        WHERE (video_id = ? OR raw_video_id = ?) AND (cid = ? OR cid = '') AND hidden = 0 AND votes > -2
        ORDER BY start_time ASC, votes DESC
      `),
      byHashPrefix: this.db.prepare(`
        SELECT id, video_id, raw_video_id, cid, start_time, end_time, category,
               action_type, votes, locked, source, note, updated_at
        FROM segments
        WHERE hash_prefix = ? AND hidden = 0 AND votes > -2
        ORDER BY raw_video_id ASC, start_time ASC
      `),
      findById: this.db.prepare(`
        SELECT id, video_id, raw_video_id, cid, start_time, end_time, category,
               action_type, votes, locked, source, note, updated_at
        FROM segments
        WHERE id = ?
      `),
      insertSeg: this.db.prepare(`
        INSERT INTO segments (
          id, video_id, raw_video_id, cid, hash_prefix,
          start_time, end_time, category, action_type,
          votes, locked, hidden, views, duration, source, note, submitter_hash, ip_hash, updated_at
        ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
      `),
      upsertVote: this.db.prepare(`
        INSERT INTO votes (segment_id, voter_hash, delta)
        VALUES (?, ?, ?)
        ON CONFLICT(segment_id, voter_hash) DO UPDATE SET delta = excluded.delta
      `),
      getVoteDelta: this.db.prepare(`
        SELECT delta FROM votes WHERE segment_id = ? AND voter_hash = ?
      `),
      updateVotes: this.db.prepare(`
        UPDATE segments SET votes = ?, updated_at = ? WHERE id = ?
      `),
      setMeta: this.db.prepare(`
        INSERT INTO meta (key, value) VALUES (?, ?)
        ON CONFLICT(key) DO UPDATE SET value = excluded.value
      `),
      getAllMeta: this.db.prepare(`SELECT key, value FROM meta`)
    };
  }

  _rowToSegment(row) {
    return {
      id: row.id,
      videoId: row.video_id,
      rawVideoId: row.raw_video_id,
      cid: row.cid || "",
      start: row.start_time,
      end: row.end_time,
      category: row.category,
      actionType: row.action_type || "skip",
      votes: row.votes,
      locked: Boolean(row.locked),
      source: row.source || "node",
      note: row.note || "",
      updatedAt: row.updated_at
    };
  }

  hashVoter(ip) {
    return crypto.createHash("sha256").update(`${this.salt}:${ip || "anon"}`).digest("hex").slice(0, 16);
  }

  hashIp(ip) {
    return crypto.createHash("sha256").update(`${this.salt}:ip:${ip || "anon"}`).digest("hex").slice(0, 16);
  }

  hashUser(userId) {
    const trimmed = String(userId || "").trim();
    if (!trimmed) return "";
    return crypto.createHash("sha256").update(trimmed).digest("hex");
  }

  getSegments(videoId, cid = "") {
    const canonical = toCanonicalVideoId(videoId);
    const raw = toRawVideoId(canonical);
    const rows = cid
      ? this._stmts.byVideoAndCid.all(canonical, raw, String(cid))
      : this._stmts.byVideo.all(canonical, raw);
    const list = rows.map((r) => this._rowToSegment(r));
    return LGCore.mergeSegments([list], canonical);
  }

  getSegmentsByHashPrefix(prefix) {
    const clean = String(prefix || "").toLowerCase().trim();
    if (!/^[0-9a-f]{4,8}$/.test(clean)) return [];
    const rows = this._stmts.byHashPrefix.all(clean.slice(0, 4));
    const grouped = new Map();

    for (const r of rows) {
      const fullHash = crypto.createHash("sha256").update(r.raw_video_id).digest("hex");
      if (!fullHash.startsWith(clean)) continue;
      if (!grouped.has(r.raw_video_id)) {
        grouped.set(r.raw_video_id, {
          videoID: r.raw_video_id,
          videoId: r.video_id,
          hash: fullHash,
          segments: []
        });
      }
      grouped.get(r.raw_video_id).segments.push(this._rowToSegment(r));
    }

    return Array.from(grouped.values());
  }

  addSegment(videoId, rawInput, voterIp) {
    if (!videoId || typeof videoId !== "string" || videoId.length > 128) {
      return { ok: false, status: 400, error: "Invalid videoId" };
    }
    const canonical = toCanonicalVideoId(videoId);
    if (!isValidCanonicalVideoId(canonical)) {
      return { ok: false, status: 400, error: "Invalid videoId" };
    }
    const cleanCid = String(rawInput?.cid ?? "").trim();
    if (cleanCid && !VALID_CID_RE.test(cleanCid)) {
      return { ok: false, status: 400, error: "Invalid cid" };
    }
    const rawVid = toRawVideoId(canonical);
    const normalized = LGCore.normalizeSegment(
      {
        ...rawInput,
        cid: cleanCid,
        note: String(rawInput?.note ?? rawInput?.description ?? "").replace(CONTROL_CHARS_GLOBAL_RE, "").trim(),
        videoId: canonical,
        source: "node",
        votes: 1,
        updatedAt: Date.now()
      },
      canonical
    );
    if (!normalized) {
      return { ok: false, status: 400, error: "Invalid segment fields (check start, end, category)" };
    }
    if (normalized.start > MAX_TIMESTAMP_SECONDS || normalized.end > MAX_TIMESTAMP_SECONDS) {
      return { ok: false, status: 400, error: "Invalid start/end range" };
    }
    if (normalized.actionType === "full" && (normalized.start !== 0 || normalized.end !== 0)) {
      return { ok: false, status: 400, error: "Full-video segments must have start=0 and end=0" };
    }
    if ((normalized.actionType === "skip" || normalized.actionType === "mute") &&
      normalized.end - normalized.start > MAX_SEGMENT_DURATION_SECONDS) {
      return { ok: false, status: 400, error: "Segment duration exceeds maximum allowed length" };
    }
    const rawDur = rawInput?.videoDuration;
    if (rawDur !== undefined && rawDur !== null && rawDur !== "") {
      const dur = Number(rawDur);
      if (!Number.isFinite(dur) || dur < 0 || dur > MAX_TIMESTAMP_SECONDS) {
        return { ok: false, status: 400, error: "Invalid videoDuration" };
      }
      if (dur > 0 && normalized.end > dur + DURATION_TOLERANCE_SECONDS) {
        return { ok: false, status: 400, error: "Segment exceeds videoDuration" };
      }
    }

    const existing = this._stmts.findById.get(normalized.id);
    if (existing) {
      return this.vote(canonical, normalized.id, 1, voterIp);
    }

    const voter = this.hashVoter(voterIp);
    const ipHash = this.hashIp(voterIp);
    const submitterHash = this.hashUser(rawInput?.userID || "");
    const hashPrefix = computeHashPrefix(rawVid);

    this.db.exec("BEGIN");
    try {
      this._stmts.insertSeg.run(
        normalized.id,
        canonical,
        rawVid,
        cleanCid,
        hashPrefix,
        normalized.start,
        normalized.end,
        normalized.category,
        normalized.actionType,
        1,
        0,
        0,
        0,
        0,
        "node",
        normalized.note || "",
        submitterHash,
        ipHash,
        normalized.updatedAt
      );
      this._stmts.upsertVote.run(normalized.id, voter, 1);
      this.db.exec("COMMIT");
    } catch (err) {
      this.db.exec("ROLLBACK");
      throw err;
    }

    return { ok: true, status: 201, segment: normalized };
  }

  vote(videoId, segmentId, delta, voterIp) {
    const value = delta >= 0 ? 1 : -1;
    const row = this._stmts.findById.get(segmentId);
    if (!row) {
      return { ok: false, status: 404, error: "Segment not found" };
    }
    if (videoId) {
      const canonical = toCanonicalVideoId(videoId);
      const raw = toRawVideoId(canonical);
      if (row.video_id !== canonical && row.raw_video_id !== raw) {
        return { ok: false, status: 404, error: "Segment does not belong to videoId" };
      }
    }
    if (row.locked && value < 0) {
      return { ok: false, status: 403, error: "Vote rejected: segment is locked" };
    }
    if (row.votes <= -2 && row.action_type !== "full" && value > 0) {
      return { ok: false, status: 403, error: "Not allowed to upvote heavily downvoted segment" };
    }

    const voter = this.hashVoter(voterIp);
    const prev = this._stmts.getVoteDelta.get(segmentId, voter);
    const prevDelta = prev ? prev.delta : 0;
    const nextVotes = row.votes - prevDelta + value;
    const now = Date.now();

    this.db.exec("BEGIN");
    try {
      this._stmts.upsertVote.run(segmentId, voter, value);
      this._stmts.updateVotes.run(nextVotes, now, segmentId);
      this.db.exec("COMMIT");
    } catch (err) {
      this.db.exec("ROLLBACK");
      throw err;
    }

    const updated = this._rowToSegment({ ...row, votes: nextVotes, updated_at: now });
    return { ok: true, status: 200, segment: updated };
  }

  exportPack({ videoId = "", limit = 2000 } = {}) {
    const videos = {};
    if (videoId) {
      const canonical = toCanonicalVideoId(videoId);
      const segs = this.getSegments(canonical).map((s) => ({ ...s, source: "mirror" }));
      if (segs.length > 0) videos[canonical] = segs;
    } else {
      const capped = Math.max(1, Math.min(50000, Number(limit) || 2000));
      const rows = this.db.prepare(`
        SELECT id, video_id, raw_video_id, cid, start_time, end_time, category,
               action_type, votes, locked, source, note, updated_at
        FROM segments
        WHERE hidden = 0 AND votes > -2
        ORDER BY updated_at DESC
        LIMIT ?
      `).all(capped);

      for (const r of rows) {
        const seg = { ...this._rowToSegment(r), source: "mirror" };
        if (!videos[seg.videoId]) videos[seg.videoId] = [];
        videos[seg.videoId].push(seg);
      }
    }

    return {
      schema: LGCore.PACK_SCHEMA,
      exportedAt: new Date().toISOString(),
      videos
    };
  }

  setMeta(key, value) {
    this._stmts.setMeta.run(key, String(value));
  }

  stats() {
    const totals = this.db.prepare(`
      SELECT
        COUNT(*) AS totalSegments,
        SUM(CASE WHEN hidden = 0 AND votes > -2 THEN 1 ELSE 0 END) AS activeSegments,
        COUNT(DISTINCT video_id) AS videos
      FROM segments
    `).get();

    const metaRows = this._stmts.getAllMeta.all();
    const meta = {};
    for (const row of metaRows) {
      meta[row.key] = row.value;
    }

    return {
      videos: Number(totals.videos || 0),
      segments: Number(totals.totalSegments || 0),
      activeSegments: Number(totals.activeSegments || 0),
      meta
    };
  }

  close() {
    this.db.close();
  }
}
