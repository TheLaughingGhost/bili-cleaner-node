import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { DatabaseSync } from "node:sqlite";
import { fileURLToPath } from "node:url";
import worker from "../cloudflare/src/worker.js";

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const cfDir = path.resolve(__dirname, "..", "cloudflare");
const publicDir = path.join(cfDir, "public");
const schemaSql = fs.readFileSync(path.join(cfDir, "schema.sql"), "utf8");

function createD1Mock() {
  const db = new DatabaseSync(":memory:");
  db.exec(schemaSql);

  function wrapStatement(sql, boundArgs = []) {
    return {
      bind(...args) {
        return wrapStatement(sql, args);
      },
      async all() {
        const stmt = db.prepare(sql);
        return { results: stmt.all(...boundArgs) };
      },
      async first() {
        const stmt = db.prepare(sql);
        return stmt.get(...boundArgs) || null;
      },
      async run() {
        const stmt = db.prepare(sql);
        const info = stmt.run(...boundArgs);
        return { success: true, meta: { changes: info.changes } };
      },
      _execSync() {
        const stmt = db.prepare(sql);
        return stmt.run(...boundArgs);
      }
    };
  }

  return {
    prepare(sql) {
      return wrapStatement(sql);
    },
    async batch(statements) {
      db.exec("BEGIN");
      try {
        const out = statements.map((s) => s._execSync());
        db.exec("COMMIT");
        return out;
      } catch (err) {
        db.exec("ROLLBACK");
        throw err;
      }
    },
    close() {
      db.close();
    }
  };
}

function createAssetsMock(rootDir) {
  return {
    async fetch(request) {
      const url = new URL(request.url);
      const rel = url.pathname === "/" ? "index.html" : url.pathname.replace(/^\/+/, "");
      const abs = path.join(rootDir, rel);
      if (!abs.startsWith(rootDir) || !fs.existsSync(abs)) {
        return new Response("Not found", { status: 404 });
      }
      const body = fs.readFileSync(abs);
      const contentType = abs.endsWith(".json") ? "application/json" : "text/html";
      return new Response(body, { status: 200, headers: { "Content-Type": contentType } });
    }
  };
}

test("Cloudflare Worker serves archive shards merged with live D1 submissions and vote overrides", async () => {
  const db = createD1Mock();
  const env = {
    DB: db,
    ASSETS: createAssetsMock(publicDir),
    NODE_NAME: "test-cf-node",
    VOTER_SALT: "test-salt"
  };

  try {
    // 1. /health reports full archive counts
    const healthResp = await worker.fetch(new Request("https://ghost.workers.dev/health"), env);
    assert.equal(healthResp.status, 200);
    const health = await healthResp.json();
    assert.equal(health.ok, true);
    assert.equal(health.storage, "edge-shards+d1");
    assert.equal(health.archiveVideos, 312836);
    assert.equal(health.archiveSegments, 464747);

    // 2. Query real archived BV video directly from edge shard
    const archResp = await worker.fetch(
      new Request("https://ghost.workers.dev/api/segments?videoId=bili:BV19PBwYaEoB"),
      env
    );
    assert.equal(archResp.status, 200);
    const archData = await archResp.json();
    assert.ok(archData.segments.length >= 2);
    assert.ok(archData.segments.some((s) => s.category === "sponsor" && s.actionType === "skip"));

    // 3. Privacy-preserving k-anonymity prefix query (native SponsorBlock format with UUID & segment tuple)
    const prefixResp = await worker.fetch(
      new Request("https://ghost.workers.dev/api/skipSegments/492e"),
      env
    );
    assert.equal(prefixResp.status, 200);
    const prefixItems = await prefixResp.json();
    const matchedVid = prefixItems.find((item) => item.videoID === "BV19PBwYaEoB");
    assert.ok(matchedVid);
    assert.ok(matchedVid.segments[0].UUID);
    assert.equal(Array.isArray(matchedVid.segments[0].segment), true);

    // 3b. Native readiness & videoLabels endpoints
    const readyResp = await worker.fetch(new Request("https://ghost.workers.dev/api/ready"), env);
    assert.equal(readyResp.status, 200);
    const labelResp = await worker.fetch(new Request("https://ghost.workers.dev/api/videoLabels/492e"), env);
    assert.equal(labelResp.status, 200);
    const labelItems = await labelResp.json();
    assert.ok(labelItems.some((item) => item.videoID === "BV19PBwYaEoB" && item.segments[0].actionType === "full"));

    // 3c. Native POST /api/skipSegments requires a custom username first (403 USERNAME_REQUIRED)
    const unauthSubResp = await worker.fetch(
      new Request("https://ghost.workers.dev/api/skipSegments", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          videoID: "BV19PBwYaEoB",
          cid: "27369212570",
          userID: "ghost-tester",
          segments: [{ segment: [2, 8], category: "intro", actionType: "skip" }]
        })
      }),
      env
    );
    assert.equal(unauthSubResp.status, 403);
    const unauthErr = await unauthSubResp.json();
    assert.equal(unauthErr.code, "USERNAME_REQUIRED");

    // Register username for ghost-tester, then POST /api/skipSegments succeeds
    const regResp = await worker.fetch(
      new Request("https://ghost.workers.dev/api/setUsername?userID=ghost-tester&username=GhostTester", {
        method: "POST"
      }),
      env
    );
    assert.equal(regResp.status, 200);

    const nativeSubResp = await worker.fetch(
      new Request("https://ghost.workers.dev/api/skipSegments", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          videoID: "BV19PBwYaEoB",
          cid: "27369212570",
          userID: "ghost-tester",
          segments: [{ segment: [2, 8], category: "intro", actionType: "skip" }]
        })
      }),
      env
    );
    assert.equal(nativeSubResp.status, 200);
    const nativeCreated = await nativeSubResp.json();
    assert.equal(nativeCreated.length, 1);
    assert.ok(nativeCreated[0].UUID);

    const nativeVoteResp = await worker.fetch(
      new Request(`https://ghost.workers.dev/api/voteOnSponsorTime?UUID=${nativeCreated[0].UUID}&userID=voter2&type=1`, {
        method: "POST"
      }),
      env
    );
    assert.equal(nativeVoteResp.status, 200);

    // 4. Submit a new live community segment to D1 overlay (rejects without username, succeeds with registered userID)
    const noUserPost = await worker.fetch(
      new Request("https://ghost.workers.dev/api/segments", {
        method: "POST",
        headers: { "Content-Type": "application/json", "CF-Connecting-IP": "1.2.3.4" },
        body: JSON.stringify({
          videoId: "bili:BV19PBwYaEoB",
          start: 10,
          end: 25,
          category: "intro"
        })
      }),
      env
    );
    assert.equal(noUserPost.status, 403);

    const postResp = await worker.fetch(
      new Request("https://ghost.workers.dev/api/segments", {
        method: "POST",
        headers: { "Content-Type": "application/json", "CF-Connecting-IP": "1.2.3.4" },
        body: JSON.stringify({
          videoId: "bili:BV19PBwYaEoB",
          userID: "ghost-tester",
          start: 10,
          end: 25,
          category: "intro"
        })
      }),
      env
    );
    assert.equal(postResp.status, 201);
    const { segment: created } = await postResp.json();

    // 5. Merged query now returns archive segments + new live D1 intro segment
    const mergedResp = await worker.fetch(
      new Request("https://ghost.workers.dev/api/segments?videoId=bili:BV19PBwYaEoB"),
      env
    );
    const merged = await mergedResp.json();
    assert.ok(merged.segments.some((s) => s.id === created.id && s.source === "cf-node"));

    // 6. Downvote an archived segment from 3 IPs so D1 vote overlay suppresses it
    const archiveSkip = archData.segments.find((s) => s.actionType === "skip");
    for (const ip of ["2.2.2.1", "2.2.2.2", "2.2.2.3"]) {
      const vResp = await worker.fetch(
        new Request("https://ghost.workers.dev/api/vote", {
          method: "POST",
          headers: { "Content-Type": "application/json", "CF-Connecting-IP": ip },
          body: JSON.stringify({
            videoId: "bili:BV19PBwYaEoB",
            segmentId: archiveSkip.id,
            delta: -1
          })
        }),
        env
      );
      assert.equal(vResp.status, 200);
    }

    const afterVote = await (
      await worker.fetch(new Request("https://ghost.workers.dev/api/segments?videoId=bili:BV19PBwYaEoB"), env)
    ).json();
    assert.equal(afterVote.segments.some((s) => s.id === archiveSkip.id), false);
  } finally {
    db.close();
  }
});

test("Cloudflare Worker enforces READ_ONLY mode, batch/body caps, and IP-bound anti-sybil voting", async () => {
  const db = createD1Mock();
  const env = {
    DB: db,
    ASSETS: createAssetsMock(publicDir),
    NODE_NAME: "test-cf-node",
    VOTER_SALT: "test-salt"
  };

  try {
    await worker.fetch(
      new Request("https://ghost.workers.dev/api/setUsername?userID=guard-user&username=GuardUser", { method: "POST" }),
      env
    );

    // 1. Batch cap (>10 segments in one POST /api/skipSegments -> 400)
    const bigBatch = Array.from({ length: 11 }, (_, i) => ({
      segment: [i * 10, i * 10 + 5],
      category: "sponsor",
      actionType: "skip"
    }));
    const batchResp = await worker.fetch(
      new Request("https://ghost.workers.dev/api/skipSegments", {
        method: "POST",
        headers: { "Content-Type": "application/json", "CF-Connecting-IP": "198.51.100.1" },
        body: JSON.stringify({ videoID: "BV1cfGuard01", userID: "guard-user", segments: bigBatch })
      }),
      env
    );
    assert.equal(batchResp.status, 400);

    // 2. Oversized body (> 64 KiB -> 413)
    const hugeResp = await worker.fetch(
      new Request("https://ghost.workers.dev/api/segments", {
        method: "POST",
        headers: { "Content-Type": "application/json", "CF-Connecting-IP": "198.51.100.1" },
        body: JSON.stringify({ videoId: "BV1cfGuard01", userID: "guard-user", start: 1, end: 5, category: "sponsor", note: "x".repeat(70000) })
      }),
      env
    );
    assert.equal(hugeResp.status, 413);

    // 3. Single-IP sybil userID rotation on POST /api/voteOnSponsorTime stays deduplicated
    const createResp = await worker.fetch(
      new Request("https://ghost.workers.dev/api/segments", {
        method: "POST",
        headers: { "Content-Type": "application/json", "CF-Connecting-IP": "198.51.100.10" },
        body: JSON.stringify({ videoId: "BV1cfGuard01", userID: "guard-user", start: 10, end: 30, category: "sponsor" })
      }),
      env
    );
    assert.equal(createResp.status, 201);
    const { segment } = await createResp.json();

    for (const fakeUser of ["sybil-a", "sybil-b", "sybil-c"]) {
      const v = await worker.fetch(
        new Request(`https://ghost.workers.dev/api/voteOnSponsorTime?UUID=${segment.UUID}&userID=${fakeUser}&type=0`, {
          method: "POST",
          headers: { "CF-Connecting-IP": "198.51.100.99" }
        }),
        env
      );
      assert.equal(v.status, 200);
      const data = await v.json();
      assert.equal(data.votes, 0);
    }

    // 4. READ_ONLY env toggle blocks writes with 503 while keeping reads 200
    const roEnv = { ...env, READ_ONLY: "true" };
    const roHealth = await worker.fetch(new Request("https://ghost.workers.dev/health"), roEnv).then((r) => r.json());
    assert.equal(roHealth.readOnly, true);
    const roWrite = await worker.fetch(
      new Request("https://ghost.workers.dev/api/segments", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ videoId: "BV1cfGuard01", start: 40, end: 50, category: "intro" })
      }),
      roEnv
    );
    assert.equal(roWrite.status, 503);
  } finally {
    db.close();
  }
});

test("Cloudflare Worker returns empty default username until user sets a custom username in D1", async () => {
  const db = createD1Mock();
  const env = {
    DB: db,
    ASSETS: createAssetsMock(publicDir),
    NODE_NAME: "test-cf-node",
    VOTER_SALT: "test-salt"
  };

  try {
    const pubA = "1111111111111111111111111111111111111111111111111111111111111111";
    const pubB = "2222222222222222222222222222222222222222222222222222222222222222";

    const infoA = await (await worker.fetch(new Request(`https://ghost.workers.dev/api/userInfo?publicUserID=${pubA}`), env)).json();
    const infoB = await (await worker.fetch(new Request(`https://ghost.workers.dev/api/userInfo?publicUserID=${pubB}`), env)).json();
    assert.equal(infoA.userName, "");
    assert.equal(infoA.hasCustomUsername, false);
    assert.equal(infoB.userName, "");
    assert.equal(infoB.hasCustomUsername, false);

    const setResp = await worker.fetch(
      new Request(`https://ghost.workers.dev/api/setUsername?userID=secret-user-a&publicUserID=${pubA}&username=Alice_TW`, {
        method: "POST"
      }),
      env
    );
    assert.equal(setResp.status, 200);
    const setJson = await setResp.json();
    assert.equal(setJson.userName, "Alice_TW");

    const afterA = await (await worker.fetch(new Request(`https://ghost.workers.dev/api/userInfo?publicUserID=${pubA}`), env)).json();
    assert.equal(afterA.userName, "Alice_TW");
    assert.equal(afterA.hasCustomUsername, true);

    const getByPriv = await (await worker.fetch(new Request(`https://ghost.workers.dev/api/getUsername?userID=secret-user-a`), env)).json();
    assert.equal(getByPriv.userName, "Alice_TW");
    assert.equal(getByPriv.hasCustomUsername, true);

    // Different user cannot overwrite Alice's publicUserID username
    const hijack = await worker.fetch(
      new Request(`https://ghost.workers.dev/api/setUsername?userID=other-user-b&publicUserID=${pubA}&username=Hijack`, {
        method: "POST"
      }),
      env
    );
    assert.equal(hijack.status, 403);

    // Unregistered user cannot bypass submission username gate by passing Alice's publicUserID
    const spoofSubmit = await worker.fetch(
      new Request("https://ghost.workers.dev/api/skipSegments", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          videoID: "BV19PBwYaEoB",
          userID: "other-user-b",
          publicUserID: pubA,
          segments: [{ segment: [2, 8], category: "intro", actionType: "skip" }]
        })
      }),
      env
    );
    assert.equal(spoofSubmit.status, 403);
    assert.equal((await spoofSubmit.json()).code, "USERNAME_REQUIRED");
  } finally {
    db.close();
  }
});

test("Cloudflare Worker rejects slop videoIds, invalid cid/timestamps/duration, and fake vote targets", async () => {
  const db = createD1Mock();
  const env = {
    DB: db,
    ASSETS: createAssetsMock(publicDir),
    NODE_NAME: "test-cf-node",
    VOTER_SALT: "test-salt",
    WRITE_RATE_LIMIT_15M: "200"
  };

  try {
    const reg = await worker.fetch(
      new Request("https://ghost.workers.dev/api/setUsername?userID=val-user&username=ValUser", {
        method: "POST",
        headers: { "CF-Connecting-IP": "198.51.100.5" }
      }),
      env
    );
    assert.equal(reg.status, 200);

    const postSeg = (payload) =>
      worker.fetch(
        new Request("https://ghost.workers.dev/api/segments", {
          method: "POST",
          headers: { "Content-Type": "application/json", "CF-Connecting-IP": "198.51.100.5" },
          body: JSON.stringify({ userID: "val-user", ...payload })
        }),
        env
      );

    // Invalid videoIds
    for (const badId of ["slop", "BV1x", "http://spam.invalid/1", "web:spam.example/x", "bili:BV1 bad id", "yt:dQw4w9WgXcQ"]) {
      const r = await postSeg({ videoId: badId, start: 10, end: 20, category: "sponsor" });
      assert.equal(r.status, 400, `expected 400 for videoId=${badId}`);
    }

    // Invalid cid (non-numeric)
    assert.equal((await postSeg({ videoId: "BV1valid0001", cid: "abc<script>", start: 10, end: 20, category: "sponsor" })).status, 400);

    // Invalid explicit actionType
    assert.equal((await postSeg({ videoId: "BV1valid0001", start: 10, end: 20, category: "sponsor", actionType: "slop" })).status, 400);

    // Timestamp > 24h upper bound
    assert.equal((await postSeg({ videoId: "BV1valid0001", start: 90000, end: 90010, category: "sponsor" })).status, 400);

    // Segment duration > 6h
    assert.equal((await postSeg({ videoId: "BV1valid0001", start: 10, end: 30000, category: "sponsor" })).status, 400);

    // Full-video segment with non-zero timestamps
    assert.equal((await postSeg({ videoId: "BV1valid0001", start: 0, end: 120, category: "sponsor", actionType: "full" })).status, 400);

    // Segment exceeding declared videoDuration (+5s tolerance)
    assert.equal((await postSeg({ videoId: "BV1valid0001", start: 50, end: 120, videoDuration: 100, category: "sponsor" })).status, 400);

    // Valid segment with control chars in note gets sanitized cleanly
    const good = await postSeg({
      videoId: "BV1valid0001",
      cid: "12345678",
      start: 10,
      end: 30,
      videoDuration: 120,
      category: "sponsor",
      note: "ad\u0000\u0007\n break "
    });
    assert.equal(good.status, 201);
    const { segment: created } = await good.json();
    assert.equal(created.note, "ad break");
    assert.equal("submitterHash" in created, false);
    assert.equal("ipHash" in created, false);

    // Fake segmentId on POST /api/vote returns 404 instead of polluting votes table
    const fakeVote = await worker.fetch(
      new Request("https://ghost.workers.dev/api/vote", {
        method: "POST",
        headers: { "Content-Type": "application/json", "CF-Connecting-IP": "198.51.100.5" },
        body: JSON.stringify({ videoId: "BV1valid0001", segmentId: "nonexistent-slop-id", delta: -1 })
      }),
      env
    );
    assert.equal(fakeVote.status, 404);

    // Garbage non-hex UUID or bad type on POST /api/voteOnSponsorTime returns 400
    const badUuidVote = await worker.fetch(
      new Request("https://ghost.workers.dev/api/voteOnSponsorTime?UUID=not-a-real-uuid&type=1", {
        method: "POST",
        headers: { "CF-Connecting-IP": "198.51.100.5" }
      }),
      env
    );
    assert.equal(badUuidVote.status, 400);

    const badTypeVote = await worker.fetch(
      new Request(`https://ghost.workers.dev/api/voteOnSponsorTime?UUID=${created.UUID}&type=99`, {
        method: "POST",
        headers: { "CF-Connecting-IP": "198.51.100.5" }
      }),
      env
    );
    assert.equal(badTypeVote.status, 400);
  } finally {
    db.close();
  }
});

test("Cloudflare Worker enforces persistent D1 write, username, per-video, per-IP, and per-owner rate limits", async () => {
  const db = createD1Mock();
  const env = {
    DB: db,
    ASSETS: createAssetsMock(publicDir),
    NODE_NAME: "test-cf-node",
    VOTER_SALT: "test-salt",
    WRITE_RATE_LIMIT_15M: "50",
    USERNAME_RATE_LIMIT_DAY: "2",
    MAX_SUBMISSIONS_PER_IP_VIDEO_DAY: "2",
    MAX_SUBMISSIONS_PER_IP_DAY: "3",
    MAX_SUBMISSIONS_PER_OWNER_DAY: "4"
  };

  try {
    // 1. Daily per-IP username cap (2/day)
    for (let i = 1; i <= 2; i++) {
      const r = await worker.fetch(
        new Request(`https://ghost.workers.dev/api/setUsername?userID=rate-user&username=User${i}`, {
          method: "POST",
          headers: { "CF-Connecting-IP": "203.0.113.10" }
        }),
        env
      );
      assert.equal(r.status, 200);
    }
    const userLimitHit = await worker.fetch(
      new Request("https://ghost.workers.dev/api/setUsername?userID=rate-user&username=User3", {
        method: "POST",
        headers: { "CF-Connecting-IP": "203.0.113.10" }
      }),
      env
    );
    assert.equal(userLimitHit.status, 429);
    assert.ok(Number(userLimitHit.headers.get("Retry-After")) >= 1);

    // 2. Per-IP per-video daily cap (2/video/day)
    const submitFrom = (ip, videoId, start) =>
      worker.fetch(
        new Request("https://ghost.workers.dev/api/segments", {
          method: "POST",
          headers: { "Content-Type": "application/json", "CF-Connecting-IP": ip },
          body: JSON.stringify({ userID: "rate-user", videoId, start, end: start + 10, category: "sponsor" })
        }),
        env
      );

    assert.equal((await submitFrom("203.0.113.10", "BV1rateVid01", 10)).status, 201);
    assert.equal((await submitFrom("203.0.113.10", "BV1rateVid01", 30)).status, 201);
    assert.equal((await submitFrom("203.0.113.10", "BV1rateVid01", 50)).status, 429);

    // 3. Per-IP global daily cap across distinct videos (3/day total)
    assert.equal((await submitFrom("203.0.113.10", "BV1rateVid02", 10)).status, 201);
    assert.equal((await submitFrom("203.0.113.10", "BV1rateVid03", 10)).status, 429);

    // 4. Per-owner daily cap across rotating IPs (4/day total for rate-user)
    assert.equal((await submitFrom("203.0.113.11", "BV1rateVid03", 10)).status, 201);
    assert.equal((await submitFrom("203.0.113.12", "BV1rateVid04", 10)).status, 429);

    // 5. 15-minute write burst cap
    const burstEnv = { ...env, WRITE_RATE_LIMIT_15M: "2" };
    assert.equal((await worker.fetch(new Request("https://ghost.workers.dev/api/setUsername?userID=burst-a&username=BurstA", {
      method: "POST",
      headers: { "CF-Connecting-IP": "203.0.113.88" }
    }), burstEnv)).status, 200);
    assert.equal((await worker.fetch(new Request("https://ghost.workers.dev/api/setUsername?userID=burst-a&username=BurstB", {
      method: "POST",
      headers: { "CF-Connecting-IP": "203.0.113.88" }
    }), burstEnv)).status, 200);
    const burstHit = await worker.fetch(new Request("https://ghost.workers.dev/api/setUsername?userID=burst-a&username=BurstC", {
      method: "POST",
      headers: { "CF-Connecting-IP": "203.0.113.88" }
    }), burstEnv);
    assert.equal(burstHit.status, 429);
    assert.ok(Number(burstHit.headers.get("Retry-After")) >= 1);
  } finally {
    db.close();
  }
});

test("Cloudflare Worker tracks submitter/IP hashes, supports shadow-banning, locking, and authenticated admin audit", async () => {
  const db = createD1Mock();
  const baseEnv = {
    DB: db,
    ASSETS: createAssetsMock(publicDir),
    NODE_NAME: "test-cf-node",
    VOTER_SALT: "test-salt"
  };
  const adminEnv = { ...baseEnv, ADMIN_TOKEN: "super-secret-admin-token" };

  try {
    // 1. Admin routes return 404 when ADMIN_TOKEN is unset, 401 without header, 403 on wrong token
    assert.equal((await worker.fetch(new Request("https://ghost.workers.dev/api/admin/audit"), baseEnv)).status, 404);
    assert.equal((await worker.fetch(new Request("https://ghost.workers.dev/api/admin/audit"), adminEnv)).status, 401);
    assert.equal(
      (await worker.fetch(
        new Request("https://ghost.workers.dev/api/admin/audit", {
          headers: { Authorization: "Bearer wrong-token" }
        }),
        adminEnv
      )).status,
      403
    );

    // 2. Register spammer and submit from two different IPs
    assert.equal(
      (await worker.fetch(
        new Request("https://ghost.workers.dev/api/setUsername?userID=spammer-uid&username=SlopBot", {
          method: "POST",
          headers: { "CF-Connecting-IP": "198.51.100.70" }
        }),
        adminEnv
      )).status,
      200
    );
    const s1 = await (
      await worker.fetch(
        new Request("https://ghost.workers.dev/api/segments", {
          method: "POST",
          headers: { "Content-Type": "application/json", "CF-Connecting-IP": "198.51.100.70" },
          body: JSON.stringify({ userID: "spammer-uid", videoId: "BV1modTest01", start: 10, end: 20, category: "sponsor" })
        }),
        adminEnv
      )
    ).json();
    const s2 = await (
      await worker.fetch(
        new Request("https://ghost.workers.dev/api/segments", {
          method: "POST",
          headers: { "Content-Type": "application/json", "CF-Connecting-IP": "198.51.100.71" },
          body: JSON.stringify({ userID: "spammer-uid", videoId: "BV1modTest02", start: 15, end: 25, category: "intro" })
        }),
        adminEnv
      )
    ).json();

    // 3. Audit endpoint reports active users, counts, and one-way submitterHash/ipHash
    const auditResp = await worker.fetch(
      new Request("https://ghost.workers.dev/api/admin/audit?limit=10", {
        headers: { Authorization: "Bearer super-secret-admin-token" }
      }),
      adminEnv
    );
    assert.equal(auditResp.status, 200);
    const audit = await auditResp.json();
    assert.equal(audit.ok, true);
    assert.equal(audit.counts.totalSegments, 2);
    assert.equal(audit.counts.activeSegments, 2);
    assert.equal(audit.activeUsers.length, 1);
    assert.equal(audit.activeUsers[0].username, "SlopBot");
    assert.equal(audit.activeUsers[0].submittedSegments, 2);
    const submitterHash = audit.activeUsers[0].ownerHash;
    assert.equal(submitterHash.length, 64);

    // Public export must NOT leak submitterHash or ipHash
    const pubExport = await (await worker.fetch(new Request("https://ghost.workers.dev/api/export"), adminEnv)).json();
    const exportedSeg = pubExport.videos["bili:BV1modTest01"][0];
    assert.equal("submitterHash" in exportedSeg, false);
    assert.equal("ipHash" in exportedSeg, false);

    // 4. Lock s1 -> downvote rejected with 403
    const lockResp = await worker.fetch(
      new Request("https://ghost.workers.dev/api/admin/lockSegment", {
        method: "POST",
        headers: { "Content-Type": "application/json", Authorization: "Bearer super-secret-admin-token" },
        body: JSON.stringify({ segmentId: s1.segment.id, locked: true })
      }),
      adminEnv
    );
    assert.equal(lockResp.status, 200);

    const lockedDownvote = await worker.fetch(
      new Request("https://ghost.workers.dev/api/vote", {
        method: "POST",
        headers: { "Content-Type": "application/json", "CF-Connecting-IP": "198.51.100.80" },
        body: JSON.stringify({ videoId: "BV1modTest01", segmentId: s1.segment.id, delta: -1 })
      }),
      adminEnv
    );
    assert.equal(lockedDownvote.status, 403);

    // 5. Shadow-ban by submitterHash with hideExisting=true hides unlocked s2 across IPs while keeping locked s1
    const banResp = await worker.fetch(
      new Request("https://ghost.workers.dev/api/admin/shadowBan", {
        method: "POST",
        headers: { "Content-Type": "application/json", Authorization: "Bearer super-secret-admin-token" },
        body: JSON.stringify({ submitterHash, reason: "slop injection", hideExisting: true })
      }),
      adminEnv
    );
    assert.equal(banResp.status, 200);

    const vid2AfterBan = await (
      await worker.fetch(new Request("https://ghost.workers.dev/api/segments?videoId=BV1modTest02"), adminEnv)
    ).json();
    assert.equal(vid2AfterBan.segments.length, 0);

    const vid1AfterBan = await (
      await worker.fetch(new Request("https://ghost.workers.dev/api/segments?videoId=BV1modTest01"), adminEnv)
    ).json();
    assert.equal(vid1AfterBan.segments.length, 1);

    // New submission from banned user is silently accepted (201) yet hidden from public reads
    const silentSub = await worker.fetch(
      new Request("https://ghost.workers.dev/api/segments", {
        method: "POST",
        headers: { "Content-Type": "application/json", "CF-Connecting-IP": "198.51.100.72" },
        body: JSON.stringify({ userID: "spammer-uid", videoId: "BV1modTest03", start: 5, end: 15, category: "sponsor" })
      }),
      adminEnv
    );
    assert.equal(silentSub.status, 201);
    const vid3Public = await (
      await worker.fetch(new Request("https://ghost.workers.dev/api/segments?videoId=BV1modTest03"), adminEnv)
    ).json();
    assert.equal(vid3Public.segments.length, 0);

    // Unban restores normal visibility for subsequent submissions
    const unbanResp = await worker.fetch(
      new Request("https://ghost.workers.dev/api/admin/unban", {
        method: "POST",
        headers: { "Content-Type": "application/json", Authorization: "Bearer super-secret-admin-token" },
        body: JSON.stringify({ submitterHash })
      }),
      adminEnv
    );
    assert.equal(unbanResp.status, 200);

    const afterUnban = await worker.fetch(
      new Request("https://ghost.workers.dev/api/segments", {
        method: "POST",
        headers: { "Content-Type": "application/json", "CF-Connecting-IP": "198.51.100.72" },
        body: JSON.stringify({ userID: "spammer-uid", videoId: "BV1modTest04", start: 5, end: 15, category: "sponsor" })
      }),
      adminEnv
    );
    assert.equal(afterUnban.status, 201);
    const vid4Public = await (
      await worker.fetch(new Request("https://ghost.workers.dev/api/segments?videoId=BV1modTest04"), adminEnv)
    ).json();
    assert.equal(vid4Public.segments.length, 1);
  } finally {
    db.close();
  }
});

test("Legacy v1.0.0 D1 schema upgrades cleanly with column migrations and preserves existing rows", () => {
  const legacyDb = new DatabaseSync(":memory:");
  try {
    legacyDb.exec(`
      CREATE TABLE segments (
        id TEXT PRIMARY KEY,
        video_id TEXT NOT NULL,
        raw_video_id TEXT NOT NULL,
        cid TEXT NOT NULL DEFAULT '',
        hash_prefix TEXT NOT NULL,
        start_time REAL NOT NULL,
        end_time REAL NOT NULL,
        category TEXT NOT NULL,
        action_type TEXT NOT NULL DEFAULT 'skip',
        votes INTEGER NOT NULL DEFAULT 1,
        hidden INTEGER NOT NULL DEFAULT 0,
        source TEXT NOT NULL DEFAULT 'cf-node',
        note TEXT NOT NULL DEFAULT '',
        updated_at INTEGER NOT NULL
      );
      INSERT INTO segments VALUES ('legacy-id', 'bili:BV1legacy001', 'BV1legacy001', '1234', 'abcd', 10, 20, 'sponsor', 'skip', 1, 0, 'cf-node', '', 1700000000000);
    `);
    const existingCols = new Set(legacyDb.prepare("PRAGMA table_info(segments)").all().map((c) => c.name));
    for (const [name, ddl] of [
      ["locked", "ALTER TABLE segments ADD COLUMN locked INTEGER NOT NULL DEFAULT 0"],
      ["submitter_hash", "ALTER TABLE segments ADD COLUMN submitter_hash TEXT NOT NULL DEFAULT ''"],
      ["ip_hash", "ALTER TABLE segments ADD COLUMN ip_hash TEXT NOT NULL DEFAULT ''"]
    ]) {
      if (!existingCols.has(name)) legacyDb.exec(ddl);
    }
    legacyDb.exec(schemaSql);
    const row = legacyDb.prepare("SELECT id, locked, submitter_hash, ip_hash FROM segments WHERE id = 'legacy-id'").get();
    assert.equal(row.id, "legacy-id");
    assert.equal(row.locked, 0);
    assert.equal(row.submitter_hash, "");
    assert.equal(row.ip_hash, "");
  } finally {
    legacyDb.close();
  }
});


