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

