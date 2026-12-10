# Changelog

All notable changes to **Bili-Cleaner Node** are documented in this file.

The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [1.0.0] - 2026-12-10

### Added
- **Standalone Go + SQLite WAL Server**: Zero-CGO (`modernc.org/sqlite`) binary supporting `serve`, `import`, `shards`, `ban`, `unban`, `lock`, and `version` with dual REST v1 and BilibiliSponsorBlock v0.18 protocol compatibility.
- **Cloudflare Workers + D1 Edge Node**: Live production edge worker (`https://bili-cleaner.thelaughingghost.workers.dev`) backed by 256 SHA-256 prefix shards and D1 live writes/votes/usernames with zero tracking and a live `/privacy` page.
- **Abuse & Data Integrity Controls**: Rate limiting, anti-sybil IP voting, locked-segment downvote protection, dead-segment resurrection guard, shadow-banning with IP-to-userID propagation, `READ_ONLY` mode, and `ADMIN_TOKEN` management endpoints.
- **Cross-Platform Release Binaries**: Automated CI builds and `SHA256SUMS.txt` checksums for `linux/amd64`, `linux/arm64`, `darwin/arm64`, and `windows/amd64`.
