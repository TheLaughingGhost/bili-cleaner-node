# Bili-Cleaner Node

> *No central server. No single point of failure. A federated architecture for video timestamps.*

Federated backend powering [**Bili-Cleaner**](https://github.com/TheLaughingGhost/bili-cleaner) (video fragments skipper + UI elements cleaner). Ships a **single-binary Go + SQLite WAL server** (`cmd/bili-cleaner-node`), a **Cloudflare Workers + 256 Edge Shards + D1** edge deployment (`https://bili-cleaner.thelaughingghost.workers.dev`), a legacy zero-dependency Node.js (`node:sqlite`) server, Chrome Web Store publishing assets, and a clean-room MV3 reference client.

## Live Edge Node

- **Endpoint:** `https://bili-cleaner.thelaughingghost.workers.dev`
- **Health check:** `https://bili-cleaner.thelaughingghost.workers.dev/health`
- **Privacy Policy:** `https://bili-cleaner.thelaughingghost.workers.dev/privacy`
- **Dataset:** 312,836+ videos / 464,747+ active segments across 256 O(1) edge shards + live D1 community overlay.

## Architecture

1. **Go + SQLite WAL Federated Backend (`cmd/bili-cleaner-node`, `internal/`)** - Zero-CGO static binary built with `modernc.org/sqlite`, dual read/write WAL connection pools, graceful shutdown, per-IP rate limiting, gzip responses, and built-in `import` (ZIP/CSV) and `shards` (256-shard builder) subcommands. Serves BOTH:
   - **Native BilibiliSponsorBlock v0.18 protocol:** `/api/ready`, `/api/skipSegments/{prefix}`, `/api/videoLabels/{prefix}`, `POST /api/skipSegments`, `POST /api/voteOnSponsorTime`, `POST /api/viewedVideoSponsorTime`, `/api/userInfo`, `/api/getUsername`, `POST /api/setUsername`, `/api/communityStats`, `/api/ota`
   - **LaughingGhost REST v1 protocol:** `/health`, `GET/POST /api/segments`, `POST /api/vote`, `GET /api/export`
2. **Cloudflare Workers + D1 Edge Node (`cloudflare/`)** - Runs the same dual protocol on the Cloudflare Free Tier using 256 static hash-prefix JSON shards + D1 live overlay.
3. **Static JSON Mirrors** - Portable `laughing-ghost-segments/v1` packs can be exported, shared, or hosted statically anywhere (GitHub Pages, Gist, IPFS, R2).
4. **Node.js Reference Server (`server/`)** - Lightweight Node 22 `node:sqlite` implementation sharing the exact same SQLite schema (`segments`, `votes`, `meta`).
5. **Chrome Web Store Submission Kit (`store-assets/` & `scripts/publish-cws-v2.mjs`)** - Ready-to-upload graphic assets, permission justifications, and Chrome Web Store API v2 publisher script.

## Quick Start (Go Backend — Recommended)

### 1. Build the Static Go Binary
```bash
make build
# Produces dist/bili-cleaner-node (CGO_ENABLED=0, zero runtime dependencies)
```

### 2. Import an Archived `database.zip` / `sponsorTimes.csv` Snapshot
```bash
./dist/bili-cleaner-node import -db server/data/laughing-ghost.sqlite server/data/archive/database.zip
```

### 3. Start the Go Federated Node
```bash
./dist/bili-cleaner-node serve -addr 127.0.0.1:8787 -db server/data/laughing-ghost.sqlite
```
Environment variables are also supported: `HOST`, `PORT`, `ADDR`, `LG_DB_PATH`, `LG_VOTER_SALT`, `NODE_NAME`, `TRUST_PROXY` (`none`, `cloudflare`, `x-forwarded-for`, `x-real-ip`, or comma-separated CIDRs), `READ_ONLY`, `RATE_LIMIT_PER_MIN`, `WRITE_RATE_LIMIT_PER_15M`, `VIEW_RATE_LIMIT_PER_15M`, `EXPORT_RATE_LIMIT_PER_MIN`, `MAX_SEGMENTS_PER_REQ`, `MAX_SEGMENTS_PER_VIDEO`, `MAX_IP_SUBMISSIONS_PER_DAY`, `ADMIN_TOKEN`, `STATIC_DIR`, and `LOG_FORMAT` (`text` or `json`).

### 4. Built-In Anti-DDoS & Anti-Vandalism Protections
- **Spoof-Proof Proxy Policy:** `TRUST_PROXY=none` by default (ignores spoofed `X-Forwarded-For` / `CF-Connecting-IP` headers unless explicitly enabled or matched against a trusted proxy CIDR allowlist).
- **Tiered Bounded-Memory Rate Limiters:** Separate per-IP limits for general reads (`240/min`), writes/votes (`20/15min` with `Retry-After`), view pings (`20/15min` silent `200`), and bulk exports (`5/min`), with a bounded `65,536`-bucket cap and in-flight submission locks.
- **Anti-Sybil & Data Integrity Guards:** IP-bound voter deduplication, `locked = 1` downvote protection, dead-segment (`votes <= -2`) resurrection guard, batch cap (`10` segments/request), per-video cap (`50` active segments), and 24h per-IP/video submission quota (`10`/day).
- **Silent Shadow-Bans + IP Propagation & Read-Only Kill-Switch:**
```bash
./dist/bili-cleaner-node ban -ip 203.0.113.5 -reason "spam"   # Silently hides submissions & propagates IP ban to new userIDs
./dist/bili-cleaner-node unban -ip 203.0.113.5
./dist/bili-cleaner-node lock <segment-id>                    # Protects segment from anonymous downvotes
./dist/bili-cleaner-node serve -read-only                     # Emergency read-only mode (writes -> 503, reads -> 200)
```
When `ADMIN_TOKEN` is configured, operator endpoints `POST /api/admin/shadowBan`, `POST /api/admin/unban`, and `POST /api/admin/lockSegment` are also enabled via `Authorization: Bearer <token>`.

### 5. Run with Docker
```bash
docker build -t bili-cleaner-node:1.0.0 .
docker run --rm -p 8787:8787 -v "$(pwd)/server/data:/data" bili-cleaner-node:1.0.0
```

### 6. Build 256 Cloudflare Edge Shards & Deploy (Free Tier Ready)
```bash
./dist/bili-cleaner-node shards -db server/data/laughing-ghost.sqlite -out cloudflare/public/shards
export CLOUDFLARE_API_TOKEN="<your-token>"
npm run cf:deploy   # Provisions D1, applies schema, and deploys Worker "bili-cleaner"
```

### 7. Run Test Suites
```bash
make test             # Run go vet + go test -race -v ./...
npm test              # Run Node.js SQLite server, Cloudflare Worker & MV3 tests
npm run icons         # Regenerate crisp 16/48/128px PNG icons
npm run store:assets  # Regenerate Chrome Web Store PNG graphics in store-assets/
npm run pack          # Build dist/bili-cleaner-lite-mv3.zip
```

## License
MIT (clean-room code). Imported third-party archive snapshots remain subject to their original community data license.
