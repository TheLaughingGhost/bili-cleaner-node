#!/usr/bin/env python3
"""Build 256 compact hash-prefix JSON shards (00.json..ff.json) from SQLite for Cloudflare Workers Static Assets.

Shard schema (O(1) direct video lookup AND O(1) 4-hex prefix lookup for <1ms CF Workers Free-tier CPU):
{
  "v": {
    "BV19PBwYaEoB": [
      [id, start, end, category, actionType, votes, cid, updatedAt],
      ...
    ]
  },
  "p": {
    "2e": ["BV19PBwYaEoB", ...]   // chars [2:4] of sha256(raw_video_id)
  }
}
"""

import json
import sqlite3
import sys
import time
from collections import defaultdict
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent.parent
DEFAULT_DB = ROOT / "server" / "data" / "laughing-ghost.sqlite"
OUT_DIR = ROOT / "cloudflare" / "public" / "shards"


def build_shards(db_path: Path, out_dir: Path):
    t0 = time.time()
    out_dir.mkdir(parents=True, exist_ok=True)

    conn = sqlite3.connect(str(db_path))
    meta = dict(conn.execute("SELECT key, value FROM meta").fetchall())

    v_buckets = [defaultdict(list) for _ in range(256)]
    p_buckets = [defaultdict(set) for _ in range(256)]
    total_segments = 0
    unique_videos = set()

    cur = conn.execute("""
        SELECT id, raw_video_id, cid, hash_prefix, start_time, end_time,
               category, action_type, votes, updated_at
        FROM segments
        WHERE hidden = 0 AND votes > -2
        ORDER BY raw_video_id ASC, start_time ASC, votes DESC
    """)

    for row in cur:
        seg_id, raw_vid, cid, hash_prefix, start_t, end_t, cat, act, votes, updated_at = row
        b_idx = int(hash_prefix[:2], 16)
        sub2 = hash_prefix[2:4].lower()
        v_buckets[b_idx][raw_vid].append([
            seg_id,
            round(float(start_t), 2),
            round(float(end_t), 2),
            cat,
            act,
            int(votes),
            cid or "",
            int(updated_at),
        ])
        p_buckets[b_idx][sub2].add(raw_vid)
        total_segments += 1
        unique_videos.add(raw_vid)

    conn.close()

    total_bytes = 0
    max_bytes = 0
    for i in range(256):
        hex2 = f"{i:02x}"
        shard_obj = {
            "v": v_buckets[i],
            "p": {k: sorted(v) for k, v in p_buckets[i].items()},
        }
        payload = json.dumps(shard_obj, ensure_ascii=False, separators=(",", ":")).encode("utf-8")
        (out_dir / f"{hex2}.json").write_bytes(payload)
        size = len(payload)
        total_bytes += size
        if size > max_bytes:
            max_bytes = size

    manifest = {
        "schema": "laughing-ghost-shards/v1",
        "shards": 256,
        "videos": len(unique_videos),
        "activeSegments": total_segments,
        "totalBytes": total_bytes,
        "maxShardBytes": max_bytes,
        "builtAt": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
        "archive": meta,
    }
    (out_dir / "manifest.json").write_text(json.dumps(manifest, indent=2), encoding="utf-8")

    elapsed = time.time() - t0
    print(
        f"Built 256 shards in {elapsed:.2f}s -> {out_dir}\n"
        f"Videos: {len(unique_videos):,} | Active segments: {total_segments:,}\n"
        f"Total size: {total_bytes / (1024 * 1024):.2f} MiB | Max shard: {max_bytes / 1024:.1f} KiB"
    )


if __name__ == "__main__":
    db = Path(sys.argv[1]).resolve() if len(sys.argv) >= 2 else DEFAULT_DB
    build_shards(db, OUT_DIR)
