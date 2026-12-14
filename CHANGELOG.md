# Changelog

All notable changes to **Bili-Cleaner Node** are documented in this file.

The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added
- **Anti-Slop Input Validation (Worker, Go & Node)**: Enforced strict canonical `videoId` allowlists, numeric-only `cid`, explicit `actionType` checks, 24-hour timestamp upper bounds, 6-hour max segment spans, `0..0` bounds for `full` labels, `videoDuration` sanity checks, control-character sanitization, and vote target existence verification.
- **Persistent Edge Write Rate Limiting (Cloudflare D1)**: Added D1-backed sliding/window rate-limit buckets (`rate_limits`) covering 15-minute per-IP write bursts, daily per-IP username changes, per-IP/per-video daily submissions, global daily per-IP submissions, and daily per-owner submissions across rotating IPs (plus matching global daily caps in Go SQLiteStore).
- **Privacy-Preserving Submitter Tracking & Edge Moderation**: Added one-way hashed `submitter_hash`, `ip_hash`, and `locked` columns to `segments` (with idempotent live D1/SQLite column migrations) and brought `POST /api/admin/shadowBan`, `POST /api/admin/unban`, `POST /api/admin/lockSegment`, and `GET /api/admin/audit` to Cloudflare Worker (plus `GET /api/admin/audit` to Go).

## [1.0.0] - 2026-12-10

### Added
- **Standalone Go + SQLite WAL Server**: Zero-CGO (`modernc.org/sqlite`) binary supporting `serve`, `import`, `shards`, `ban`, `unban`, `lock`, and `version` with dual REST v1 and BilibiliSponsorBlock v0.18 protocol compatibility.
- **Cloudflare Workers + D1 Edge Node**: Live production edge worker (`https://bili-cleaner.thelaughingghost.workers.dev`) backed by 256 SHA-256 prefix shards and D1 live writes/votes/usernames with zero tracking and a live `/privacy` page.
- **Abuse & Data Integrity Controls**: Rate limiting, anti-sybil IP voting, locked-segment downvote protection, dead-segment resurrection guard, shadow-banning with IP-to-userID propagation, `READ_ONLY` mode, and `ADMIN_TOKEN` management endpoints.
- **Cross-Platform Release Binaries**: Automated CI builds and `SHA256SUMS.txt` checksums for `linux/amd64`, `linux/arm64`, `darwin/arm64`, and `windows/amd64`.
