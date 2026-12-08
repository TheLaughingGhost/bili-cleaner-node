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
  votes INTEGER NOT NULL DEFAULT 1,
  hidden INTEGER NOT NULL DEFAULT 0,
  source TEXT NOT NULL DEFAULT 'cf-node',
  note TEXT NOT NULL DEFAULT '',
  updated_at INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_cf_segments_video_id ON segments(video_id);
CREATE INDEX IF NOT EXISTS idx_cf_segments_raw_vid ON segments(raw_video_id);
CREATE INDEX IF NOT EXISTS idx_cf_segments_hash_prefix ON segments(hash_prefix);

CREATE TABLE IF NOT EXISTS votes (
  segment_id TEXT NOT NULL,
  video_id TEXT NOT NULL,
  voter_hash TEXT NOT NULL,
  delta INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  PRIMARY KEY (segment_id, voter_hash)
);

CREATE INDEX IF NOT EXISTS idx_cf_votes_video_id ON votes(video_id);

CREATE TABLE IF NOT EXISTS usernames (
  public_user_id TEXT PRIMARY KEY,
  owner_hash TEXT NOT NULL,
  username TEXT NOT NULL,
  updated_at INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_cf_usernames_owner_hash ON usernames(owner_hash);
