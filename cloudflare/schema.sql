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
  locked INTEGER NOT NULL DEFAULT 0,
  hidden INTEGER NOT NULL DEFAULT 0,
  source TEXT NOT NULL DEFAULT 'cf-node',
  note TEXT NOT NULL DEFAULT '',
  submitter_hash TEXT NOT NULL DEFAULT '',
  ip_hash TEXT NOT NULL DEFAULT '',
  updated_at INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_cf_segments_video_id ON segments(video_id);
CREATE INDEX IF NOT EXISTS idx_cf_segments_raw_vid ON segments(raw_video_id);
CREATE INDEX IF NOT EXISTS idx_cf_segments_hash_prefix ON segments(hash_prefix);
CREATE INDEX IF NOT EXISTS idx_cf_segments_submitter_hash ON segments(submitter_hash);
CREATE INDEX IF NOT EXISTS idx_cf_segments_ip_hash ON segments(ip_hash);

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

CREATE TABLE IF NOT EXISTS rate_limits (
  bucket_key TEXT PRIMARY KEY,
  count INTEGER NOT NULL,
  reset_at INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_cf_rate_limits_reset_at ON rate_limits(reset_at);

CREATE TABLE IF NOT EXISTS shadow_banned_users (
  user_hash TEXT PRIMARY KEY,
  reason TEXT NOT NULL DEFAULT '',
  banned_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS shadow_banned_ips (
  ip_hash TEXT PRIMARY KEY,
  reason TEXT NOT NULL DEFAULT '',
  banned_at INTEGER NOT NULL
);

