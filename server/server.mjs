import http from "node:http";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { SegmentStore } from "./store.mjs";

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const MAX_BODY_BYTES = 64 * 1024;

function readJsonBody(req) {
  return new Promise((resolve, reject) => {
    let size = 0;
    const chunks = [];
    req.on("data", (chunk) => {
      size += chunk.length;
      if (size > MAX_BODY_BYTES) {
        reject(Object.assign(new Error("Payload too large"), { status: 413 }));
        req.destroy();
        return;
      }
      chunks.push(chunk);
    });
    req.on("end", () => {
      try {
        const raw = Buffer.concat(chunks).toString("utf8");
        resolve(raw ? JSON.parse(raw) : {});
      } catch (_) {
        reject(Object.assign(new Error("Malformed JSON body"), { status: 400 }));
      }
    });
    req.on("error", reject);
  });
}

function sendJson(res, status, payload) {
  const body = JSON.stringify(payload);
  res.writeHead(status, {
    "Content-Type": "application/json; charset=utf-8",
    "Access-Control-Allow-Origin": "*",
    "Access-Control-Allow-Methods": "GET, POST, OPTIONS",
    "Access-Control-Allow-Headers": "Content-Type",
    "Cache-Control": "no-store"
  });
  res.end(body);
}

export function createAppServer(options = {}) {
  const dbPath =
    options.dbPath ||
    options.dataFile ||
    process.env.LG_DB_PATH ||
    path.join(__dirname, "data", "laughing-ghost.sqlite");
  const salt = options.salt || process.env.LG_VOTER_SALT || "laughing-ghost-salt";
  const rateLimitPerMin = options.rateLimitPerMin || 240;
  const store = new SegmentStore(dbPath, salt);

  const buckets = new Map();
  function isRateLimited(ip) {
    const now = Date.now();
    const entry = buckets.get(ip) || { count: 0, resetAt: now + 60_000 };
    if (now > entry.resetAt) {
      entry.count = 0;
      entry.resetAt = now + 60_000;
    }
    entry.count++;
    buckets.set(ip, entry);
    return entry.count > rateLimitPerMin;
  }

  const server = http.createServer(async (req, res) => {
    if (req.method === "OPTIONS") {
      res.writeHead(204, {
        "Access-Control-Allow-Origin": "*",
        "Access-Control-Allow-Methods": "GET, POST, OPTIONS",
        "Access-Control-Allow-Headers": "Content-Type"
      });
      res.end();
      return;
    }

    const clientIp =
      (req.headers["x-forwarded-for"] || "").toString().split(",")[0].trim() ||
      req.socket.remoteAddress ||
      "127.0.0.1";

    if (isRateLimited(clientIp)) {
      sendJson(res, 429, { error: "Rate limit exceeded" });
      return;
    }

    const url = new URL(req.url || "/", `http://${req.headers.host || "localhost"}`);

    try {
      if (req.method === "GET" && url.pathname === "/health") {
        sendJson(res, 200, {
          ok: true,
          node: "laughing-ghost-skip-node",
          version: "1.0.0",
          ...store.stats()
        });
        return;
      }

      if (req.method === "GET" && url.pathname === "/api/segments") {
        const videoId = url.searchParams.get("videoId") || url.searchParams.get("videoID");
        const cid = url.searchParams.get("cid") || "";
        if (!videoId) {
          sendJson(res, 400, { error: "Missing videoId query parameter" });
          return;
        }
        sendJson(res, 200, {
          videoId,
          segments: store.getSegments(videoId, cid)
        });
        return;
      }

      // Privacy-preserving k-anonymity prefix lookup: GET /api/skipSegments/<4-8 hex chars>
      const hashMatch = req.method === "GET" && url.pathname.match(/^\/api\/skipSegments\/([0-9a-fA-F]{4,8})$/);
      if (hashMatch) {
        const items = store.getSegmentsByHashPrefix(hashMatch[1]);
        sendJson(res, 200, items);
        return;
      }

      if (req.method === "POST" && url.pathname === "/api/segments") {
        const body = await readJsonBody(req);
        const result = store.addSegment(body.videoId || body.videoID, body, clientIp);
        if (!result.ok) {
          sendJson(res, result.status, { error: result.error });
          return;
        }
        sendJson(res, result.status, { segment: result.segment });
        return;
      }

      if (req.method === "POST" && url.pathname === "/api/vote") {
        const body = await readJsonBody(req);
        const result = store.vote(body.videoId || body.videoID, body.segmentId || body.UUID, Number(body.delta), clientIp);
        if (!result.ok) {
          sendJson(res, result.status, { error: result.error });
          return;
        }
        sendJson(res, result.status, { segment: result.segment });
        return;
      }

      if (req.method === "GET" && url.pathname === "/api/export") {
        const videoId = url.searchParams.get("videoId") || "";
        const limit = Number(url.searchParams.get("limit") || 2000);
        sendJson(res, 200, store.exportPack({ videoId, limit }));
        return;
      }

      sendJson(res, 404, { error: "Not found" });
    } catch (err) {
      sendJson(res, err.status || 500, { error: err.message || "Internal server error" });
    }
  });

  server.on("close", () => {
    try {
      store.close();
    } catch (_) {}
  });

  return { server, store };
}

const isDirectRun = process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url);
if (isDirectRun) {
  const port = Number(process.env.PORT || 8787);
  const host = process.env.HOST || "127.0.0.1";
  const { server, store } = createAppServer();
  server.listen(port, host, () => {
    const s = store.stats();
    console.log(
      `[LaughingGhost Node] listening on http://${host}:${port} (${s.activeSegments} active segments across ${s.videos} videos)`
    );
  });
}
