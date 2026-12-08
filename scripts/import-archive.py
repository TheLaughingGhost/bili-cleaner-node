#!/usr/bin/env python3
"""Stream-import a BilibiliSponsorBlock database.zip (sponsorTimes.csv) into SQLite.

Usage:
  python3 scripts/import-archive.py <path/to/database.zip|sponsorTimes.csv> [db_path]
"""

import csv
import hashlib
import io
import sqlite3
import sys
import time
import zipfile
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
DEFAULT_DB = ROOT / "server" / "data" / "laughing-ghost.sqlite"

VALID_CATEGORIES = {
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
    "jumpscare",
}
VALID_ACTIONS = {"skip", "full", "poi", "mute"}


def sha256_file(path: Path) -> str:
    h = hashlib.sha256()
    with path.open("rb") as f:
        for chunk in iter(lambda: f.read(1024 * 1024), b""):
            h.update(chunk)
    return h.hexdigest()


def open_csv_stream(src: Path):
    if src.suffix.lower() == ".zip":
        zf = zipfile.ZipFile(src, "r")
        stream = io.TextIOWrapper(zf.open("sponsorTimes.csv"), encoding="utf-8", errors="replace", newline="")
        return zf, stream
    stream = src.open("r", encoding="utf-8", errors="replace", newline="")
    return None, stream


def import_archive(src: Path, db_path: Path, snapshot_label: str = "archive:2026-11-22"):
    t0 = time.time()
    db_path.parent.mkdir(parents=True, exist_ok=True)
    digest = sha256_file(src)

    conn = sqlite3.connect(str(db_path))
    conn.execute("PRAGMA journal_mode = WAL;")
    conn.execute("PRAGMA synchronous = OFF;")
    conn.execute("PRAGMA temp_store = MEMORY;")
    conn.execute("PRAGMA cache_size = -64000;")

    conn.executescript("""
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
            updated_at INTEGER NOT NULL
        );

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
    """)

    # Drop indexes during bulk load for faster import, then rebuild cleanly
    conn.executescript("""
        DROP INDEX IF EXISTS idx_segments_video_id;
        DROP INDEX IF EXISTS idx_segments_raw_vid;
        DROP INDEX IF EXISTS idx_segments_hash_prefix;
    """)

    zf, stream = open_csv_stream(src)
    inserted = 0
    skipped = 0
    batch = []
    batch_size = 10000

    insert_sql = """
        INSERT OR REPLACE INTO segments (
            id, video_id, raw_video_id, cid, hash_prefix,
            start_time, end_time, category, action_type,
            votes, locked, hidden, views, duration, source, note, updated_at
        ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
    """

    try:
        reader = csv.DictReader(stream)
        conn.execute("BEGIN")
        for row in reader:
            raw_vid = (row.get("videoID") or "").strip()
            uuid = (row.get("UUID") or "").strip()
            cat = (row.get("category") or "").strip()
            if not raw_vid or not uuid or cat not in VALID_CATEGORIES:
                skipped += 1
                continue

            action = (row.get("actionType") or "skip").strip()
            if action not in VALID_ACTIONS:
                action = "poi" if cat == "poi_highlight" else "skip"

            try:
                start_t = round(float(row.get("startTime") or 0), 3)
                end_t = round(float(row.get("endTime") or 0), 3)
                votes = int(float(row.get("votes") or 0))
                locked = 1 if str(row.get("locked") or "0") != "0" else 0
                hidden = 1 if (str(row.get("hidden") or "0") != "0" or str(row.get("shadowHidden") or "0") != "0") else 0
                views = int(float(row.get("views") or 0))
                duration = round(float(row.get("videoDuration") or 0), 3)
                updated_at = int(float(row.get("timeSubmitted") or 0))
            except ValueError:
                skipped += 1
                continue

            if start_t < 0 or end_t < start_t:
                skipped += 1
                continue

            canonical_vid = f"bili:BV{raw_vid[2:]}" if raw_vid.upper().startswith("BV") else f"bili:{raw_vid}"
            hashed = (row.get("hashedVideoID") or "").strip().lower()
            hash_prefix = hashed[:4] if len(hashed) >= 4 else hashlib.sha256(raw_vid.encode()).hexdigest()[:4]
            cid = (row.get("cid") or "").strip()
            note = (row.get("description") or "").strip()[:160]

            batch.append((
                uuid,
                canonical_vid,
                raw_vid,
                cid,
                hash_prefix,
                start_t,
                end_t,
                cat,
                action,
                votes,
                locked,
                hidden,
                views,
                duration,
                snapshot_label,
                note,
                updated_at,
            ))

            if len(batch) >= batch_size:
                conn.executemany(insert_sql, batch)
                inserted += len(batch)
                batch.clear()

        if batch:
            conn.executemany(insert_sql, batch)
            inserted += len(batch)
            batch.clear()

        conn.execute("COMMIT")
    except Exception:
        conn.execute("ROLLBACK")
        raise
    finally:
        stream.close()
        if zf is not None:
            zf.close()

    # Rebuild indexes cleanly
    conn.executescript("""
        CREATE INDEX IF NOT EXISTS idx_segments_video_id ON segments(video_id);
        CREATE INDEX IF NOT EXISTS idx_segments_raw_vid ON segments(raw_video_id);
        CREATE INDEX IF NOT EXISTS idx_segments_hash_prefix ON segments(hash_prefix);
    """)

    totals = conn.execute("""
        SELECT COUNT(*),
               SUM(CASE WHEN hidden = 0 AND votes > -2 THEN 1 ELSE 0 END),
               COUNT(DISTINCT video_id)
        FROM segments
    """).fetchone()

    meta_entries = [
        ("archive_source", src.name),
        ("archive_snapshot", snapshot_label),
        ("archive_sha256", digest),
        ("imported_at", time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())),
        ("imported_rows", str(inserted)),
    ]
    conn.executemany(
        "INSERT INTO meta (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value",
        meta_entries,
    )
    conn.commit()
    conn.execute("PRAGMA synchronous = NORMAL;")
    conn.close()

    elapsed = time.time() - t0
    print(
        f"Imported {inserted:,} rows (skipped {skipped:,}) into {db_path} in {elapsed:.2f}s\n"
        f"DB totals -> videos: {totals[2]:,}, total segments: {totals[0]:,}, active segments: {totals[1]:,}\n"
        f"Archive SHA-256: {digest}"
    )


if __name__ == "__main__":
    if len(sys.argv) < 2:
        print("Usage: python3 scripts/import-archive.py <database.zip|sponsorTimes.csv> [db_path]", file=sys.stderr)
        sys.exit(1)
    src_path = Path(sys.argv[1]).resolve()
    dst_db = Path(sys.argv[2]).resolve() if len(sys.argv) >= 3 else DEFAULT_DB
    import_archive(src_path, dst_db)
