import test from "node:test";
import assert from "node:assert/strict";
import crypto from "node:crypto";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { createRequire } from "node:module";
import { fileURLToPath } from "node:url";
import { createAppServer } from "../server/server.mjs";

const require = createRequire(import.meta.url);
const LGCore = require("../extension/shared/core.js");
const __dirname = path.dirname(fileURLToPath(import.meta.url));
const rootDir = path.resolve(__dirname, "..");

test("extractVideoId parses Bilibili, YouTube, and generic HTML5 URLs", () => {
  assert.equal(
    LGCore.extractVideoId("https://www.bilibili.com/video/BV1xx411c7mD/?spm_id_from=333"),
    "bili:BV1xx411c7mD"
  );
  assert.equal(
    LGCore.extractVideoId("https://www.bilibili.com/video/BV1xx411c7mD/?p=3"),
    "bili:BV1xx411c7mD:p3"
  );
  assert.equal(
    LGCore.extractVideoId("https://www.bilibili.com/bangumi/play/ep123456"),
    "bili:ep123456"
  );
  assert.equal(
    LGCore.extractVideoId("https://www.youtube.com/watch?v=dQw4w9WgXcQ&t=42s"),
    "yt:dQw4w9WgXcQ"
  );
  assert.equal(
    LGCore.extractVideoId("https://youtu.be/dQw4w9WgXcQ"),
    "yt:dQw4w9WgXcQ"
  );
  assert.equal(
    LGCore.extractVideoId("https://example.org/watch/demo/"),
    "web:example.org/watch/demo"
  );
});

test("mergeSegments filters downvoted remote entries, preserves local marks, and merges overlaps", () => {
  const local = [
    { start: 10, end: 30, category: "sponsor", source: "local", votes: 0 }
  ];
  const remote = [
    { start: 12, end: 32, category: "sponsor", source: "node-a", votes: 5 },
    { start: 50, end: 75, category: "intro", source: "node-a", votes: 2 },
    { start: 90, end: 110, category: "sponsor", source: "node-b", votes: -3 }
  ];

  const merged = LGCore.mergeSegments([local, remote], "bili:BV1test");
  assert.equal(merged.length, 2);
  assert.equal(merged[0].source, "local");
  assert.equal(merged[0].start, 10);
  assert.equal(merged[0].end, 30);
  assert.equal(merged[1].category, "intro");
  assert.equal(merged[1].start, 50);
});

test("findActiveSkipSegment respects skip, mute, full, poi_highlight, and Undo cooldown set", () => {
  const segs = LGCore.mergeSegments([
    [
      { start: 0, end: 0, category: "sponsor", actionType: "full", source: "archive" },
      { start: 15, end: 45, category: "sponsor", actionType: "skip", source: "local" },
      { start: 60, end: 60, category: "poi_highlight", actionType: "poi", source: "local" },
      { start: 80, end: 100, category: "selfpromo", actionType: "skip", source: "local" },
      { start: 120, end: 135, category: "sponsor", actionType: "mute", source: "archive" }
    ]
  ], "bili:BV1test");

  const actions = { sponsor: "auto", selfpromo: "prompt", poi_highlight: "poi" };
  const skipped = new Set();

  // Full label never seeks at t=0
  assert.equal(LGCore.findActiveSkipSegment(segs, 0.1, actions, skipped), null);

  // Auto-skip fires once then respects skippedIds
  const hit1 = LGCore.findActiveSkipSegment(segs, 16.2, actions, skipped);
  assert.equal(hit1.action, "auto");
  assert.equal(hit1.segment.category, "sponsor");
  skipped.add(hit1.segment.id);
  assert.equal(LGCore.findActiveSkipSegment(segs, 16.5, actions, skipped), null);

  // POI highlight never auto-skips
  assert.equal(LGCore.findActiveSkipSegment(segs, 60, actions, skipped), null);

  // Prompt category triggers prompt
  const hit2 = LGCore.findActiveSkipSegment(segs, 82, actions, skipped);
  assert.equal(hit2.action, "prompt");

  // Mute actionType returns mute action
  const hit3 = LGCore.findActiveSkipSegment(segs, 125, actions, skipped);
  assert.equal(hit3.action, "mute");
});

test("time formatting and parsing round-trip cleanly", () => {
  assert.equal(LGCore.formatTime(75), "01:15");
  assert.equal(LGCore.formatTime(3661), "1:01:01");
  assert.equal(LGCore.parseTime("01:15"), 75);
  assert.equal(LGCore.parseTime("1:01:01"), 3661);
  assert.equal(LGCore.parseTime("42.5"), 42.5);
  assert.ok(Number.isNaN(LGCore.parseTime("bad")));
});

test("SQLite federated server handles submit, canonical/raw/prefix query, vote suppression, and export", async () => {
  const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), "lg-node-test-"));
  const dbPath = path.join(tmpDir, "test.sqlite");
  const { server } = createAppServer({ dbPath, salt: "test-salt" });

  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  const { port } = server.address();
  const base = `http://127.0.0.1:${port}`;

  try {
    const health = await fetch(`${base}/health`).then((r) => r.json());
    assert.equal(health.ok, true);
    assert.equal(health.segments, 0);

    // Submit segment
    const submitResp = await fetch(`${base}/api/segments`, {
      method: "POST",
      headers: { "Content-Type": "application/json", "X-Forwarded-For": "10.0.0.1" },
      body: JSON.stringify({
        videoId: "bili:BV1ghost999",
        start: 120,
        end: 175,
        category: "sponsor",
        note: "mid-roll ad"
      })
    });
    assert.equal(submitResp.status, 201);
    const { segment } = await submitResp.json();
    assert.equal(segment.votes, 1);

    // Query by canonical ID and bare BV ID
    const queryCanonical = await fetch(`${base}/api/segments?videoId=bili%3ABV1ghost999`).then((r) => r.json());
    assert.equal(queryCanonical.segments.length, 1);
    const queryRaw = await fetch(`${base}/api/segments?videoId=BV1ghost999`).then((r) => r.json());
    assert.equal(queryRaw.segments.length, 1);

    // Privacy-preserving k-anonymity prefix query
    const prefix = crypto.createHash("sha256").update("BV1ghost999").digest("hex").slice(0, 4);
    const prefixRes = await fetch(`${base}/api/skipSegments/${prefix}`).then((r) => r.json());
    assert.equal(prefixRes.length, 1);
    assert.equal(prefixRes[0].videoID, "BV1ghost999");

    // Export static mirror pack and validate via LGCore
    const exported = await fetch(`${base}/api/export`).then((r) => r.json());
    const validated = LGCore.validateExportPack(exported);
    assert.equal(validated.ok, true);
    assert.equal(validated.totalCount, 1);

    // Downvote from 3 distinct voters -> drops to -3 (<= -2) and hides from query
    for (const ip of ["10.0.0.1", "10.0.0.2", "10.0.0.3"]) {
      const voteResp = await fetch(`${base}/api/vote`, {
        method: "POST",
        headers: { "Content-Type": "application/json", "X-Forwarded-For": ip },
        body: JSON.stringify({ videoId: "bili:BV1ghost999", segmentId: segment.id, delta: -1 })
      });
      assert.equal(voteResp.status, 200);
    }

    const afterDownvote = await fetch(`${base}/api/segments?videoId=bili%3ABV1ghost999`).then((r) => r.json());
    assert.equal(afterDownvote.segments.length, 0);

    // Resurrection of heavily downvoted non-full segment is rejected with 403
    const reviveResp = await fetch(`${base}/api/vote`, {
      method: "POST",
      headers: { "Content-Type": "application/json", "X-Forwarded-For": "10.0.0.9" },
      body: JSON.stringify({ videoId: "bili:BV1ghost999", segmentId: segment.id, delta: 1 })
    });
    assert.equal(reviveResp.status, 403);

    // Anti-slop rejections: invalid videoId, non-numeric cid, timestamp > 24h, span > 6h, exceeds videoDuration
    for (const badPayload of [
      { videoId: "not-a-valid-video", start: 10, end: 20, category: "sponsor" },
      { videoId: "BV1ghost999", cid: "bad-cid", start: 10, end: 20, category: "sponsor" },
      { videoId: "BV1ghost999", start: 90000, end: 90020, category: "sponsor" },
      { videoId: "BV1ghost999", start: 10, end: 30000, category: "sponsor" },
      { videoId: "BV1ghost999", start: 50, end: 120, videoDuration: 100, category: "sponsor" }
    ]) {
      const badResp = await fetch(`${base}/api/segments`, {
        method: "POST",
        headers: { "Content-Type": "application/json", "X-Forwarded-For": "10.0.0.5" },
        body: JSON.stringify(badPayload)
      });
      assert.equal(badResp.status, 400);
    }
  } finally {
    await new Promise((resolve) => server.close(resolve));
    fs.rmSync(tmpDir, { recursive: true, force: true });
  }
});

test("Manifest V3 and all extension assets exist and are valid", () => {
  const extDir = path.join(rootDir, "extension");
  const manifest = JSON.parse(fs.readFileSync(path.join(extDir, "manifest.json"), "utf8"));
  assert.equal(manifest.manifest_version, 3);
  assert.ok(manifest.background.service_worker);
  assert.ok(fs.existsSync(path.join(extDir, manifest.background.service_worker)));
  assert.ok(fs.existsSync(path.join(extDir, manifest.action.default_popup)));
  for (const iconPath of Object.values(manifest.icons)) {
    assert.ok(fs.existsSync(path.join(extDir, iconPath)), `missing icon ${iconPath}`);
  }
});
