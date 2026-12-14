package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	"github.com/TheLaughingGhost/bili-cleaner-node/internal/segment"
)

var (
	ErrNotFound              = errors.New("segment not found")
	ErrVideoMismatch         = errors.New("segment does not belong to videoId")
	ErrSegmentLocked         = errors.New("vote rejected: segment is locked")
	ErrSegmentDownvoted      = errors.New("not allowed to upvote heavily downvoted segment")
	ErrTooManyVideoSegments  = errors.New("too many active segments for this video")
	ErrSubmissionRateLimited = errors.New("too many submissions for this video from your IP today")
	ErrForbidden             = errors.New("forbidden: user does not own this publicUserID")
)

const (
	DefaultMaxSegmentsPerVideo            = 50
	DefaultMaxSubmissionsPerIPPerDay      = 10
	DefaultMaxSubmissionsPerIPTotalPerDay = 40
	DefaultMaxSubmissionsPerUserPerDay    = 40
	statsCacheTTL                         = 5 * time.Second
	submissionLogRetentionMillis          = 24 * 60 * 60 * 1000
)

// Stats summarizes database counts and archive metadata.
type Stats struct {
	Videos         int64             `json:"videos"`
	Segments       int64             `json:"segments"`
	ActiveSegments int64             `json:"activeSegments"`
	Meta           map[string]string `json:"meta"`
}

// AuditCounts summarizes database health and moderation counts for operator audits.
type AuditCounts struct {
	TotalSegments     int64 `json:"totalSegments"`
	ActiveSegments    int64 `json:"activeSegments"`
	HiddenSegments    int64 `json:"hiddenSegments"`
	DownvotedSegments int64 `json:"downvotedSegments"`
	LockedSegments    int64 `json:"lockedSegments"`
	TotalVotes        int64 `json:"totalVotes"`
	UniqueVoters      int64 `json:"uniqueVoters"`
	TotalUsernames    int64 `json:"totalUsernames"`
	ShadowBannedIPs   int64 `json:"shadowBannedIps"`
	ShadowBannedUsers int64 `json:"shadowBannedUsers"`
}

// AuditUser summarizes a registered contributor without exposing raw credentials.
type AuditUser struct {
	PublicUserID            string `json:"publicUserId"`
	OwnerHash               string `json:"ownerHash"`
	Username                string `json:"username"`
	SubmittedSegments       int64  `json:"submittedSegments"`
	ActiveSubmittedSegments int64  `json:"activeSubmittedSegments"`
	UpdatedAt               int64  `json:"updatedAt"`
}

// AuditVoter summarizes an active voter keyed only by one-way salted IP hash.
type AuditVoter struct {
	VoterHash  string `json:"voterHash"`
	VoteCount  int64  `json:"voteCount"`
	NetDelta   int64  `json:"netDelta"`
	LastSeenAt int64  `json:"lastSeenAt,omitempty"`
}

// AuditSegment summarizes a recent segment row for operator slop review.
type AuditSegment struct {
	ID            string  `json:"id"`
	VideoID       string  `json:"videoId"`
	CID           string  `json:"cid"`
	Start         float64 `json:"start"`
	End           float64 `json:"end"`
	Category      string  `json:"category"`
	ActionType    string  `json:"actionType"`
	Votes         int     `json:"votes"`
	Locked        int     `json:"locked"`
	Hidden        int     `json:"hidden"`
	Note          string  `json:"note"`
	SubmitterHash string  `json:"submitterHash"`
	IPHash        string  `json:"ipHash"`
	UpdatedAt     int64   `json:"updatedAt"`
}

// AuditReport is returned by GET /api/admin/audit.
type AuditReport struct {
	OK             bool           `json:"ok"`
	AuditedAt      string         `json:"auditedAt"`
	Counts         AuditCounts    `json:"counts"`
	ActiveUsers    []AuditUser    `json:"activeUsers"`
	ActiveVoters   []AuditVoter   `json:"activeVoters"`
	RecentSegments []AuditSegment `json:"recentSegments"`
}

// PrefixQueryOptions controls filtering for k-anonymity hash-prefix queries.
type PrefixQueryOptions struct {
	OnlyFullLabels bool
	CID            string
	Categories     map[string]struct{}
	ActionTypes    map[string]struct{}
}

// SQLiteStore provides concurrency-safe SQLite WAL persistence with full schema
// compatibility alongside the Node.js server and Python archive importer.
type SQLiteStore struct {
	dbPath  string
	salt    string
	writeDB *sql.DB
	readDB  *sql.DB
	shared  bool

	maxSegmentsPerVideo            int
	maxSubmissionsPerIPPerDay      int
	maxSubmissionsPerIPTotalPerDay int
	maxSubmissionsPerUserPerDay    int

	writeMu sync.Mutex

	statsMu    sync.RWMutex
	statsCache *Stats
	statsAt    time.Time
}

// Open opens (or initializes) a SQLite-backed segment store.
// Pass ":memory:" for an ephemeral in-memory database suitable for tests.
func Open(dbPath, salt string) (*SQLiteStore, error) {
	if strings.TrimSpace(salt) == "" {
		salt = "laughing-ghost-salt"
	}
	if strings.TrimSpace(dbPath) == "" {
		dbPath = filepath.Join("server", "data", "laughing-ghost.sqlite")
	}

	isMemory := dbPath == ":memory:" || strings.HasPrefix(dbPath, "file::memory:")
	if !isMemory {
		if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
			return nil, fmt.Errorf("create db directory: %w", err)
		}
	}

	writeDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open write sqlite db: %w", err)
	}
	writeDB.SetMaxOpenConns(1)
	writeDB.SetMaxIdleConns(1)

	s := &SQLiteStore{
		dbPath:                         dbPath,
		salt:                           salt,
		writeDB:                        writeDB,
		readDB:                         writeDB,
		shared:                         isMemory,
		maxSegmentsPerVideo:            DefaultMaxSegmentsPerVideo,
		maxSubmissionsPerIPPerDay:      DefaultMaxSubmissionsPerIPPerDay,
		maxSubmissionsPerIPTotalPerDay: DefaultMaxSubmissionsPerIPTotalPerDay,
		maxSubmissionsPerUserPerDay:    DefaultMaxSubmissionsPerUserPerDay,
	}

	if err := s.initSchema(isMemory); err != nil {
		_ = writeDB.Close()
		return nil, err
	}

	if !isMemory {
		absPath, err := filepath.Abs(dbPath)
		if err != nil {
			_ = writeDB.Close()
			return nil, fmt.Errorf("resolve db path: %w", err)
		}
		readDSN := buildFileDSN(absPath, true)
		readDB, err := sql.Open("sqlite", readDSN)
		if err != nil {
			_ = writeDB.Close()
			return nil, fmt.Errorf("open read sqlite pool: %w", err)
		}
		readers := runtime.NumCPU()
		if readers < 2 {
			readers = 2
		}
		if readers > 16 {
			readers = 16
		}
		readDB.SetMaxOpenConns(readers)
		readDB.SetMaxIdleConns(readers)
		if err := readDB.Ping(); err != nil {
			_ = readDB.Close()
			_ = writeDB.Close()
			return nil, fmt.Errorf("ping read sqlite pool: %w", err)
		}
		s.readDB = readDB
	}

	return s, nil
}

// SetLimits customizes anti-spam segment caps (pass <= 0 to disable a specific cap).
func (s *SQLiteStore) SetLimits(maxSegmentsPerVideo, maxSubmissionsPerIPPerDay int) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.maxSegmentsPerVideo = maxSegmentsPerVideo
	s.maxSubmissionsPerIPPerDay = maxSubmissionsPerIPPerDay
}

// SetGlobalDailyLimits customizes daily per-IP and per-user submission caps across all videos.
func (s *SQLiteStore) SetGlobalDailyLimits(maxPerIPTotalPerDay, maxPerUserPerDay int) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.maxSubmissionsPerIPTotalPerDay = maxPerIPTotalPerDay
	s.maxSubmissionsPerUserPerDay = maxPerUserPerDay
}

func buildFileDSN(absPath string, readOnly bool) string {
	u := url.URL{
		Scheme: "file",
		Path:   filepath.ToSlash(absPath),
	}
	q := url.Values{}
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "temp_store(2)")
	if readOnly {
		q.Add("_pragma", "query_only(1)")
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func (s *SQLiteStore) initSchema(isMemory bool) error {
	pragmas := `
		PRAGMA busy_timeout = 5000;
		PRAGMA temp_store = MEMORY;
	`
	if !isMemory {
		pragmas = `
			PRAGMA journal_mode = WAL;
			PRAGMA synchronous = NORMAL;
			PRAGMA busy_timeout = 5000;
			PRAGMA temp_store = MEMORY;
		`
	}
	if _, err := s.writeDB.Exec(pragmas); err != nil {
		return fmt.Errorf("configure sqlite pragmas: %w", err)
	}

	const ddl = `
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
			submitter_hash TEXT NOT NULL DEFAULT '',
			ip_hash TEXT NOT NULL DEFAULT '',
			updated_at INTEGER NOT NULL
		);

		CREATE INDEX IF NOT EXISTS idx_segments_video_id ON segments(video_id);
		CREATE INDEX IF NOT EXISTS idx_segments_raw_vid ON segments(raw_video_id);
		CREATE INDEX IF NOT EXISTS idx_segments_hash_prefix ON segments(hash_prefix);
		CREATE INDEX IF NOT EXISTS idx_segments_updated_at ON segments(updated_at DESC);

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

		CREATE TABLE IF NOT EXISTS usernames (
			user_hash TEXT PRIMARY KEY,
			owner_hash TEXT NOT NULL DEFAULT '',
			username TEXT NOT NULL,
			updated_at INTEGER NOT NULL
		);

		CREATE INDEX IF NOT EXISTS idx_usernames_owner_hash ON usernames(owner_hash);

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

		CREATE TABLE IF NOT EXISTS submissions_log (
			ip_hash TEXT NOT NULL,
			user_hash TEXT NOT NULL DEFAULT '',
			video_id TEXT NOT NULL,
			submitted_at INTEGER NOT NULL
		);

		CREATE INDEX IF NOT EXISTS idx_submissions_log_lookup
			ON submissions_log(ip_hash, video_id, submitted_at);
	`
	if _, err := s.writeDB.Exec(ddl); err != nil {
		return fmt.Errorf("initialize sqlite schema: %w", err)
	}
	// Backwards-compatible migrations for existing SQLite files
	_, _ = s.writeDB.Exec(`ALTER TABLE usernames ADD COLUMN owner_hash TEXT NOT NULL DEFAULT ''`)
	_, _ = s.writeDB.Exec(`CREATE INDEX IF NOT EXISTS idx_usernames_owner_hash ON usernames(owner_hash)`)
	_, _ = s.writeDB.Exec(`ALTER TABLE segments ADD COLUMN submitter_hash TEXT NOT NULL DEFAULT ''`)
	_, _ = s.writeDB.Exec(`ALTER TABLE segments ADD COLUMN ip_hash TEXT NOT NULL DEFAULT ''`)
	_, _ = s.writeDB.Exec(`CREATE INDEX IF NOT EXISTS idx_segments_submitter_hash ON segments(submitter_hash)`)
	_, _ = s.writeDB.Exec(`CREATE INDEX IF NOT EXISTS idx_segments_ip_hash ON segments(ip_hash)`)
	_, _ = s.writeDB.Exec(`ALTER TABLE submissions_log ADD COLUMN user_hash TEXT NOT NULL DEFAULT ''`)
	_, _ = s.writeDB.Exec(`CREATE INDEX IF NOT EXISTS idx_submissions_log_ip_time ON submissions_log(ip_hash, submitted_at)`)
	_, _ = s.writeDB.Exec(`CREATE INDEX IF NOT EXISTS idx_submissions_log_user_time ON submissions_log(user_hash, submitted_at)`)
	return nil
}

// Ping verifies database connectivity.
func (s *SQLiteStore) Ping(ctx context.Context) error {
	return s.readDB.PingContext(ctx)
}

// Close closes underlying SQLite connection pools cleanly.
func (s *SQLiteStore) Close() error {
	var firstErr error
	if !s.shared && s.readDB != nil {
		if err := s.readDB.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if s.writeDB != nil {
		if err := s.writeDB.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// HashVoter computes a salted 16-hex-character one-way hash.
func (s *SQLiteStore) HashVoter(identity string) string {
	id := strings.TrimSpace(identity)
	if id == "" {
		id = "anon"
	}
	return segment.SHA256Hex(s.salt + ":" + id)[:16]
}

// HashIP computes a domain-separated salted hash for IP-based bans and submission quotas.
func (s *SQLiteStore) HashIP(ip string) string {
	return s.HashVoter("ip:" + strings.TrimSpace(ip))
}

// HashUser computes a domain-separated salted hash for a client-supplied userID.
func (s *SQLiteStore) HashUser(userID string) string {
	return s.HashVoter("user:" + strings.TrimSpace(userID))
}

func (s *SQLiteStore) invalidateStats() {
	s.statsMu.Lock()
	s.statsCache = nil
	s.statsMu.Unlock()
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanSegment(sc rowScanner) (segment.Segment, error) {
	var seg segment.Segment
	err := sc.Scan(
		&seg.ID,
		&seg.VideoID,
		&seg.RawVideoID,
		&seg.CID,
		&seg.Start,
		&seg.End,
		&seg.Category,
		&seg.ActionType,
		&seg.Votes,
		&seg.Locked,
		&seg.VideoDuration,
		&seg.Source,
		&seg.Note,
		&seg.UpdatedAt,
	)
	if err != nil {
		return segment.Segment{}, err
	}
	seg.SyncWireFields()
	return seg, nil
}

// ShadowBan records a silent shadow-ban for an IP address and/or userID.
// When hideExisting is true, unlocked community-submitted segments attributed to that IP or userID are hidden.
func (s *SQLiteStore) ShadowBan(ctx context.Context, ip, userID, reason string, hideExisting bool) error {
	cleanIP := strings.TrimSpace(ip)
	cleanUser := strings.TrimSpace(userID)
	if cleanIP == "" && cleanUser == "" {
		return errors.New("ip or userID is required")
	}
	cleanReason := segment.SanitizeText(reason, 160)
	now := time.Now().UnixMilli()

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin shadow-ban tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if cleanIP != "" {
		ipHash := s.HashIP(cleanIP)
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO shadow_banned_ips (ip_hash, reason, banned_at)
			VALUES (?, ?, ?)
			ON CONFLICT(ip_hash) DO UPDATE SET reason = excluded.reason, banned_at = excluded.banned_at
		`, ipHash, cleanReason, now); err != nil {
			return fmt.Errorf("insert shadow_banned_ips: %w", err)
		}
		if hideExisting {
			voterHash := s.HashVoter(cleanIP)
			if _, err := tx.ExecContext(ctx, `
				UPDATE segments
				SET hidden = 1, updated_at = ?
				WHERE source IN ('go-node', 'node', 'cf-node')
				  AND locked = 0
				  AND (ip_hash = ? OR id IN (SELECT segment_id FROM votes WHERE voter_hash = ? AND delta > 0))
			`, now, ipHash, voterHash); err != nil {
				return fmt.Errorf("hide existing segments for banned ip: %w", err)
			}
		}
	}

	if cleanUser != "" {
		userHash := s.HashUser(cleanUser)
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO shadow_banned_users (user_hash, reason, banned_at)
			VALUES (?, ?, ?)
			ON CONFLICT(user_hash) DO UPDATE SET reason = excluded.reason, banned_at = excluded.banned_at
		`, userHash, cleanReason, now); err != nil {
			return fmt.Errorf("insert shadow_banned_users: %w", err)
		}
		if hideExisting {
			if _, err := tx.ExecContext(ctx, `
				UPDATE segments
				SET hidden = 1, updated_at = ?
				WHERE source IN ('go-node', 'node', 'cf-node')
				  AND locked = 0
				  AND submitter_hash = ?
			`, now, userHash); err != nil {
				return fmt.Errorf("hide existing segments for banned user: %w", err)
			}
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit shadow-ban tx: %w", err)
	}
	s.invalidateStats()
	return nil
}

// Unban removes shadow-ban records for the specified IP and/or userID.
func (s *SQLiteStore) Unban(ctx context.Context, ip, userID string) error {
	cleanIP := strings.TrimSpace(ip)
	cleanUser := strings.TrimSpace(userID)
	if cleanIP == "" && cleanUser == "" {
		return errors.New("ip or userID is required")
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	if cleanIP != "" {
		if _, err := s.writeDB.ExecContext(ctx, `DELETE FROM shadow_banned_ips WHERE ip_hash = ?`, s.HashIP(cleanIP)); err != nil {
			return fmt.Errorf("delete shadow_banned_ips: %w", err)
		}
	}
	if cleanUser != "" {
		if _, err := s.writeDB.ExecContext(ctx, `DELETE FROM shadow_banned_users WHERE user_hash = ?`, s.HashUser(cleanUser)); err != nil {
			return fmt.Errorf("delete shadow_banned_users: %w", err)
		}
	}
	return nil
}

// IsShadowBanned checks whether either userID or clientIP is shadow-banned.
// Matching upstream SponsorBlockServer, if clientIP is banned and a new userID
// is seen from that IP, the shadow-ban is automatically propagated to userID.
func (s *SQLiteStore) IsShadowBanned(ctx context.Context, userID, clientIP string) (bool, error) {
	cleanUser := strings.TrimSpace(userID)
	cleanIP := strings.TrimSpace(clientIP)

	var userBanned, ipBanned bool
	if cleanUser != "" {
		var dummy int
		err := s.readDB.QueryRowContext(ctx, `SELECT 1 FROM shadow_banned_users WHERE user_hash = ? LIMIT 1`, s.HashUser(cleanUser)).Scan(&dummy)
		if err == nil {
			userBanned = true
		} else if !errors.Is(err, sql.ErrNoRows) {
			return false, fmt.Errorf("check shadow_banned_users: %w", err)
		}
	}
	if cleanIP != "" {
		var dummy int
		err := s.readDB.QueryRowContext(ctx, `SELECT 1 FROM shadow_banned_ips WHERE ip_hash = ? LIMIT 1`, s.HashIP(cleanIP)).Scan(&dummy)
		if err == nil {
			ipBanned = true
		} else if !errors.Is(err, sql.ErrNoRows) {
			return false, fmt.Errorf("check shadow_banned_ips: %w", err)
		}
	}

	if ipBanned && !userBanned && cleanUser != "" {
		// Propagate IP shadow-ban to the newly seen userID.
		s.writeMu.Lock()
		_, _ = s.writeDB.ExecContext(ctx, `
			INSERT INTO shadow_banned_users (user_hash, reason, banned_at)
			VALUES (?, 'propagated-from-banned-ip', ?)
			ON CONFLICT(user_hash) DO NOTHING
		`, s.HashUser(cleanUser), time.Now().UnixMilli())
		s.writeMu.Unlock()
	}

	return userBanned || ipBanned, nil
}

// SetSegmentLocked sets or clears the locked flag on a segment to protect it from anonymous downvotes.
func (s *SQLiteStore) SetSegmentLocked(ctx context.Context, segmentID string, locked bool) error {
	segmentID = strings.TrimSpace(segmentID)
	if segmentID == "" {
		return ErrNotFound
	}
	val := 0
	if locked {
		val = 1
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	res, err := s.writeDB.ExecContext(ctx, `UPDATE segments SET locked = ?, updated_at = ? WHERE id = ?`, val, time.Now().UnixMilli(), segmentID)
	if err != nil {
		return fmt.Errorf("update segment lock: %w", err)
	}
	affected, err := res.RowsAffected()
	if err == nil && affected == 0 {
		return ErrNotFound
	}
	s.invalidateStats()
	return nil
}

// GetSegments fetches, filters, and merges active segments for a video (optionally scoped by CID).
func (s *SQLiteStore) GetSegments(ctx context.Context, videoID, cid string) ([]segment.Segment, error) {
	canonical := segment.ToCanonicalVideoID(videoID)
	raw := segment.ToRawVideoID(canonical)
	if canonical == "" {
		return []segment.Segment{}, nil
	}

	var (
		rows *sql.Rows
		err  error
	)
	cid = strings.TrimSpace(cid)
	if cid != "" {
		rows, err = s.readDB.QueryContext(ctx, `
			SELECT id, video_id, raw_video_id, cid, start_time, end_time, category,
			       action_type, votes, locked, duration, source, note, updated_at
			FROM segments
			WHERE (video_id = ? OR raw_video_id = ?) AND (cid = ? OR cid = '') AND hidden = 0 AND votes > -2
			ORDER BY start_time ASC, votes DESC
		`, canonical, raw, cid)
	} else {
		rows, err = s.readDB.QueryContext(ctx, `
			SELECT id, video_id, raw_video_id, cid, start_time, end_time, category,
			       action_type, votes, locked, duration, source, note, updated_at
			FROM segments
			WHERE (video_id = ? OR raw_video_id = ?) AND hidden = 0 AND votes > -2
			ORDER BY start_time ASC, votes DESC
		`, canonical, raw)
	}
	if err != nil {
		return nil, fmt.Errorf("query segments: %w", err)
	}
	defer rows.Close()

	list := make([]segment.Segment, 0, 8)
	for rows.Next() {
		seg, err := scanSegment(rows)
		if err != nil {
			return nil, fmt.Errorf("scan segment: %w", err)
		}
		list = append(list, seg)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate segments: %w", err)
	}

	return segment.MergeSegments([][]segment.Segment{list}), nil
}

// GetSegmentsByHashPrefix performs a k-anonymity 4-to-8 hex character SHA-256 prefix lookup.
func (s *SQLiteStore) GetSegmentsByHashPrefix(ctx context.Context, prefix string, opts PrefixQueryOptions) ([]segment.VideoBucket, error) {
	clean, ok := segment.NormalizeHashPrefix(prefix)
	if !ok {
		return []segment.VideoBucket{}, nil
	}

	rows, err := s.readDB.QueryContext(ctx, `
		SELECT id, video_id, raw_video_id, cid, start_time, end_time, category,
		       action_type, votes, locked, duration, source, note, updated_at
		FROM segments
		WHERE hash_prefix = ? AND hidden = 0 AND votes > -2
		ORDER BY raw_video_id ASC, start_time ASC, votes DESC
	`, clean[:4])
	if err != nil {
		return nil, fmt.Errorf("query segments by prefix: %w", err)
	}
	defer rows.Close()

	order := make([]string, 0, 16)
	buckets := make(map[string]*segment.VideoBucket)
	hashCache := make(map[string]string)
	wantCID := strings.TrimSpace(opts.CID)

	for rows.Next() {
		seg, err := scanSegment(rows)
		if err != nil {
			return nil, fmt.Errorf("scan prefix segment: %w", err)
		}
		if opts.OnlyFullLabels && seg.ActionType != "full" {
			continue
		}
		if wantCID != "" && seg.CID != "" && seg.CID != wantCID {
			continue
		}
		if len(opts.Categories) > 0 {
			if _, match := opts.Categories[seg.Category]; !match {
				continue
			}
		}
		if len(opts.ActionTypes) > 0 {
			if _, match := opts.ActionTypes[seg.ActionType]; !match {
				continue
			}
		}

		fullHash, cached := hashCache[seg.RawVideoID]
		if !cached {
			fullHash = segment.SHA256Hex(seg.RawVideoID)
			hashCache[seg.RawVideoID] = fullHash
		}
		if !strings.HasPrefix(fullHash, clean) {
			continue
		}

		bucket, exists := buckets[seg.RawVideoID]
		if !exists {
			bucket = &segment.VideoBucket{
				VideoID:          seg.RawVideoID,
				CanonicalVideoID: seg.VideoID,
				Hash:             fullHash,
				Segments:         make([]segment.Segment, 0, 4),
			}
			buckets[seg.RawVideoID] = bucket
			order = append(order, seg.RawVideoID)
		}
		bucket.Segments = append(bucket.Segments, seg)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate prefix segments: %w", err)
	}

	result := make([]segment.VideoBucket, 0, len(order))
	for _, rawVid := range order {
		result = append(result, *buckets[rawVid])
	}
	return result, nil
}

// AddSegment validates and stores a new segment, or upvotes the existing entry if its deterministic ID already exists.
// Voter deduplication is bound to voterIP (preventing sybil userID rotation); shadow-banned actors are silently hidden.
// Returns (segment, created, error).
func (s *SQLiteStore) AddSegment(ctx context.Context, in segment.Input, voterIP, userID string) (segment.Segment, bool, error) {
	if in.Source == "" {
		in.Source = "go-node"
	}
	in.Votes = 1
	if in.UpdatedAt <= 0 {
		in.UpdatedAt = time.Now().UnixMilli()
	}

	seg, err := segment.Normalize(in, in.VideoID)
	if err != nil {
		return segment.Segment{}, false, err
	}

	banned, err := s.IsShadowBanned(ctx, userID, voterIP)
	if err != nil {
		return segment.Segment{}, false, err
	}

	voterHash := s.HashVoter(voterIP)
	ipHash := s.HashIP(voterIP)
	submitterHash := ""
	if strings.TrimSpace(userID) != "" {
		submitterHash = s.HashUser(userID)
	}
	hashPrefix := segment.HashPrefix(seg.RawVideoID)

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return segment.Segment{}, false, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	existing, err := scanSegment(tx.QueryRowContext(ctx, `
		SELECT id, video_id, raw_video_id, cid, start_time, end_time, category,
		       action_type, votes, locked, duration, source, note, updated_at
		FROM segments
		WHERE id = ?
	`, seg.ID))
	if err == nil {
		if banned {
			// Silently accept without modifying votes for shadow-banned actors.
			return existing, false, nil
		}
		if existing.Votes <= -2 && existing.ActionType != "full" {
			return segment.Segment{}, false, ErrSegmentDownvoted
		}
		updated, err := applyVoteTx(ctx, tx, existing, 1, voterHash)
		if err != nil {
			return segment.Segment{}, false, err
		}
		if err := tx.Commit(); err != nil {
			return segment.Segment{}, false, fmt.Errorf("commit upvote tx: %w", err)
		}
		s.invalidateStats()
		return updated, false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return segment.Segment{}, false, fmt.Errorf("lookup existing segment: %w", err)
	}

	// Enforce per-video active segment cap and 24h per-IP/per-user submission caps.
	if !banned {
		if s.maxSegmentsPerVideo > 0 {
			var activeCount int
			if err := tx.QueryRowContext(ctx, `
				SELECT COUNT(*) FROM segments
				WHERE video_id = ? AND hidden = 0 AND votes > -2
			`, seg.VideoID).Scan(&activeCount); err != nil {
				return segment.Segment{}, false, fmt.Errorf("count video segments: %w", err)
			}
			if activeCount >= s.maxSegmentsPerVideo {
				return segment.Segment{}, false, ErrTooManyVideoSegments
			}
		}

		cutoff := time.Now().UnixMilli() - submissionLogRetentionMillis
		if s.maxSubmissionsPerIPPerDay > 0 {
			var recentCount int
			if err := tx.QueryRowContext(ctx, `
				SELECT COUNT(*) FROM submissions_log
				WHERE ip_hash = ? AND video_id = ? AND submitted_at > ?
			`, ipHash, seg.VideoID, cutoff).Scan(&recentCount); err != nil {
				return segment.Segment{}, false, fmt.Errorf("count ip video submissions: %w", err)
			}
			if recentCount >= s.maxSubmissionsPerIPPerDay {
				return segment.Segment{}, false, ErrSubmissionRateLimited
			}
		}

		if s.maxSubmissionsPerIPTotalPerDay > 0 {
			var recentIPTotal int
			if err := tx.QueryRowContext(ctx, `
				SELECT COUNT(*) FROM submissions_log
				WHERE ip_hash = ? AND submitted_at > ?
			`, ipHash, cutoff).Scan(&recentIPTotal); err != nil {
				return segment.Segment{}, false, fmt.Errorf("count ip daily submissions: %w", err)
			}
			if recentIPTotal >= s.maxSubmissionsPerIPTotalPerDay {
				return segment.Segment{}, false, ErrSubmissionRateLimited
			}
		}

		if submitterHash != "" && s.maxSubmissionsPerUserPerDay > 0 {
			var recentUserTotal int
			if err := tx.QueryRowContext(ctx, `
				SELECT COUNT(*) FROM submissions_log
				WHERE user_hash = ? AND submitted_at > ?
			`, submitterHash, cutoff).Scan(&recentUserTotal); err != nil {
				return segment.Segment{}, false, fmt.Errorf("count user daily submissions: %w", err)
			}
			if recentUserTotal >= s.maxSubmissionsPerUserPerDay {
				return segment.Segment{}, false, ErrSubmissionRateLimited
			}
		}
	}

	hiddenFlag := 0
	initialVotes := 1
	if banned {
		hiddenFlag = 1
		initialVotes = 0
	}

	_, err = tx.ExecContext(ctx, `
		INSERT INTO segments (
			id, video_id, raw_video_id, cid, hash_prefix,
			start_time, end_time, category, action_type,
			votes, locked, hidden, views, duration, source, note, submitter_hash, ip_hash, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		seg.ID,
		seg.VideoID,
		seg.RawVideoID,
		seg.CID,
		hashPrefix,
		seg.Start,
		seg.End,
		seg.Category,
		seg.ActionType,
		initialVotes,
		0,
		hiddenFlag,
		0,
		seg.VideoDuration,
		seg.Source,
		seg.Note,
		submitterHash,
		ipHash,
		seg.UpdatedAt,
	)
	if err != nil {
		return segment.Segment{}, false, fmt.Errorf("insert segment: %w", err)
	}

	if !banned {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO votes (segment_id, voter_hash, delta)
			VALUES (?, ?, 1)
			ON CONFLICT(segment_id, voter_hash) DO UPDATE SET delta = excluded.delta
		`, seg.ID, voterHash); err != nil {
			return segment.Segment{}, false, fmt.Errorf("insert initial vote: %w", err)
		}

		now := time.Now().UnixMilli()
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO submissions_log (ip_hash, user_hash, video_id, submitted_at) VALUES (?, ?, ?, ?)
		`, ipHash, submitterHash, seg.VideoID, now); err != nil {
			return segment.Segment{}, false, fmt.Errorf("record submission log: %w", err)
		}
		_, _ = tx.ExecContext(ctx, `DELETE FROM submissions_log WHERE submitted_at <= ?`, now-submissionLogRetentionMillis)
	}

	if err := tx.Commit(); err != nil {
		return segment.Segment{}, false, fmt.Errorf("commit segment tx: %w", err)
	}
	s.invalidateStats()
	return seg, true, nil
}

func applyVoteTx(ctx context.Context, tx *sql.Tx, row segment.Segment, value int, voterHash string) (segment.Segment, error) {
	var prevDelta int
	err := tx.QueryRowContext(ctx, `
		SELECT delta FROM votes WHERE segment_id = ? AND voter_hash = ?
	`, row.ID, voterHash).Scan(&prevDelta)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return segment.Segment{}, fmt.Errorf("read previous vote: %w", err)
	}

	nextVotes := row.Votes - prevDelta + value
	now := time.Now().UnixMilli()

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO votes (segment_id, voter_hash, delta)
		VALUES (?, ?, ?)
		ON CONFLICT(segment_id, voter_hash) DO UPDATE SET delta = excluded.delta
	`, row.ID, voterHash, value); err != nil {
		return segment.Segment{}, fmt.Errorf("upsert vote: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `
		UPDATE segments SET votes = ?, updated_at = ? WHERE id = ?
	`, nextVotes, now, row.ID); err != nil {
		return segment.Segment{}, fmt.Errorf("update segment votes: %w", err)
	}

	row.Votes = nextVotes
	row.UpdatedAt = now
	row.SyncWireFields()
	return row, nil
}

// Vote casts an idempotent upvote (delta >= 0) or downvote (delta < 0) bound to voterIP.
// Locked segments reject downvotes; heavily downvoted non-full segments reject upvotes;
// shadow-banned actors are silently ignored.
func (s *SQLiteStore) Vote(ctx context.Context, videoID, segmentID string, delta int, voterIP, userID string) (segment.Segment, error) {
	segmentID = strings.TrimSpace(segmentID)
	if segmentID == "" {
		return segment.Segment{}, ErrNotFound
	}
	val := 1
	if delta < 0 {
		val = -1
	}

	banned, err := s.IsShadowBanned(ctx, userID, voterIP)
	if err != nil {
		return segment.Segment{}, err
	}

	voterHash := s.HashVoter(voterIP)

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return segment.Segment{}, fmt.Errorf("begin vote tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	row, err := scanSegment(tx.QueryRowContext(ctx, `
		SELECT id, video_id, raw_video_id, cid, start_time, end_time, category,
		       action_type, votes, locked, duration, source, note, updated_at
		FROM segments
		WHERE id = ?
	`, segmentID))
	if errors.Is(err, sql.ErrNoRows) {
		return segment.Segment{}, ErrNotFound
	}
	if err != nil {
		return segment.Segment{}, fmt.Errorf("find segment for vote: %w", err)
	}

	if strings.TrimSpace(videoID) != "" {
		canonical := segment.ToCanonicalVideoID(videoID)
		raw := segment.ToRawVideoID(canonical)
		if row.VideoID != canonical && row.RawVideoID != raw {
			return segment.Segment{}, ErrVideoMismatch
		}
	}

	if banned {
		return row, nil
	}
	if row.Locked != 0 && val < 0 {
		return segment.Segment{}, ErrSegmentLocked
	}
	if row.Votes <= -2 && row.ActionType != "full" && val > 0 {
		return segment.Segment{}, ErrSegmentDownvoted
	}

	updated, err := applyVoteTx(ctx, tx, row, val, voterHash)
	if err != nil {
		return segment.Segment{}, err
	}
	if err := tx.Commit(); err != nil {
		return segment.Segment{}, fmt.Errorf("commit vote tx: %w", err)
	}
	s.invalidateStats()
	return updated, nil
}

// VoteSponsorTime implements the native BilibiliSponsorBlock vote protocol:
// voteType 0 = downvote (-1), 1 = upvote (+1), 20 = undo previous vote.
// Votes are bound to voterIP to block single-IP sybil userID rotation.
func (s *SQLiteStore) VoteSponsorTime(ctx context.Context, segmentID string, voteType int, voterIP, userID string) (int, error) {
	segmentID = strings.TrimSpace(segmentID)
	if segmentID == "" {
		return 0, ErrNotFound
	}

	banned, err := s.IsShadowBanned(ctx, userID, voterIP)
	if err != nil {
		return 0, err
	}

	voterHash := s.HashVoter(voterIP)

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin sponsor vote tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	row, err := scanSegment(tx.QueryRowContext(ctx, `
		SELECT id, video_id, raw_video_id, cid, start_time, end_time, category,
		       action_type, votes, locked, duration, source, note, updated_at
		FROM segments
		WHERE id = ?
	`, segmentID))
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("find segment for sponsor vote: %w", err)
	}

	if banned {
		return row.Votes, nil
	}

	var nextVotes int
	if voteType == 20 {
		var prevDelta int
		err := tx.QueryRowContext(ctx, `
			SELECT delta FROM votes WHERE segment_id = ? AND voter_hash = ?
		`, row.ID, voterHash).Scan(&prevDelta)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return 0, fmt.Errorf("read vote for undo: %w", err)
		}
		if prevDelta != 0 {
			if _, err := tx.ExecContext(ctx, `
				DELETE FROM votes WHERE segment_id = ? AND voter_hash = ?
			`, row.ID, voterHash); err != nil {
				return 0, fmt.Errorf("delete vote: %w", err)
			}
			nextVotes = row.Votes - prevDelta
			if _, err := tx.ExecContext(ctx, `
				UPDATE segments SET votes = ?, updated_at = ? WHERE id = ?
			`, nextVotes, time.Now().UnixMilli(), row.ID); err != nil {
				return 0, fmt.Errorf("update votes after undo: %w", err)
			}
		} else {
			nextVotes = row.Votes
		}
	} else {
		val := 1
		if voteType == 0 {
			val = -1
		}
		if row.Locked != 0 && val < 0 {
			return 0, ErrSegmentLocked
		}
		if row.Votes <= -2 && row.ActionType != "full" && val > 0 {
			return 0, ErrSegmentDownvoted
		}
		updated, err := applyVoteTx(ctx, tx, row, val, voterHash)
		if err != nil {
			return 0, err
		}
		nextVotes = updated.Votes
	}

	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit sponsor vote tx: %w", err)
	}
	s.invalidateStats()
	return nextVotes, nil
}

// IncrementViews bumps the view counter for a skipped segment.
func (s *SQLiteStore) IncrementViews(ctx context.Context, segmentID string) error {
	segmentID = strings.TrimSpace(segmentID)
	if segmentID == "" {
		return nil
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err := s.writeDB.ExecContext(ctx, `UPDATE segments SET views = views + 1 WHERE id = ?`, segmentID)
	return err
}

func isHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

// GetUsername looks up a stored pseudonym by publicUserID or hashed userID, returning empty string when unset.
func (s *SQLiteStore) GetUsername(ctx context.Context, userIdentity string) (string, error) {
	trimmed := strings.TrimSpace(userIdentity)
	if trimmed == "" {
		return "", nil
	}
	var name string
	var err error
	if isHex64(trimmed) {
		key := strings.ToLower(trimmed)
		err = s.readDB.QueryRowContext(ctx, `SELECT username FROM usernames WHERE user_hash = ?`, key).Scan(&name)
	} else {
		userHash := s.HashUser(trimmed)
		err = s.readDB.QueryRowContext(ctx,
			`SELECT username FROM usernames WHERE user_hash = ? OR owner_hash = ? ORDER BY updated_at DESC LIMIT 1`,
			userHash, userHash,
		).Scan(&name)
	}
	if errors.Is(err, sql.ErrNoRows) || strings.TrimSpace(name) == "" {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("query username: %w", err)
	}
	return name, nil
}

// HasCustomUsername reports whether the user has explicitly saved a custom username.
// When userID is provided, ownership is strictly verified against the salted hash of userID.
func (s *SQLiteStore) HasCustomUsername(ctx context.Context, publicUserID, userID string) (bool, error) {
	trimmedPub := strings.TrimSpace(publicUserID)
	trimmedUser := strings.TrimSpace(userID)
	var name string
	if trimmedUser != "" {
		ownerHash := s.HashUser(trimmedUser)
		err := s.readDB.QueryRowContext(ctx,
			`SELECT username FROM usernames WHERE user_hash = ? OR owner_hash = ? ORDER BY updated_at DESC LIMIT 1`,
			ownerHash, ownerHash,
		).Scan(&name)
		if err == nil && strings.TrimSpace(name) != "" {
			return true, nil
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return false, fmt.Errorf("check custom username by userID: %w", err)
		}
		return false, nil
	}
	if isHex64(trimmedPub) {
		err := s.readDB.QueryRowContext(ctx, `SELECT username FROM usernames WHERE user_hash = ?`, strings.ToLower(trimmedPub)).Scan(&name)
		if err == nil && strings.TrimSpace(name) != "" {
			return true, nil
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return false, fmt.Errorf("check custom username by publicUserID: %w", err)
		}
	}
	return false, nil
}

// SetUsername saves a sanitized display pseudonym keyed by salted user hash.
func (s *SQLiteStore) SetUsername(ctx context.Context, userIdentity, username string) (string, error) {
	return s.SetUsernameWithPublicID(ctx, userIdentity, "", username)
}

// SetUsernameWithPublicID binds a sanitized display pseudonym to publicUserID (or hashed userID) with owner verification.
func (s *SQLiteStore) SetUsernameWithPublicID(ctx context.Context, userIdentity, publicUserID, username string) (string, error) {
	clean := segment.SanitizeText(username, 64)
	trimmedUser := strings.TrimSpace(userIdentity)
	trimmedPub := strings.TrimSpace(publicUserID)
	if clean == "" {
		return "", errors.New("username cannot be empty")
	}
	if trimmedUser == "" {
		return clean, nil
	}
	ownerHash := s.HashUser(trimmedUser)
	key := ownerHash
	if isHex64(trimmedPub) {
		key = strings.ToLower(trimmedPub)
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	var existingOwner string
	err := s.writeDB.QueryRowContext(ctx, `SELECT owner_hash FROM usernames WHERE user_hash = ?`, key).Scan(&existingOwner)
	if err == nil && existingOwner != "" && existingOwner != ownerHash {
		return "", ErrForbidden
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("check username owner: %w", err)
	}
	_, err = s.writeDB.ExecContext(ctx, `
		INSERT INTO usernames (user_hash, owner_hash, username, updated_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(user_hash) DO UPDATE SET username = excluded.username, updated_at = excluded.updated_at
	`, key, ownerHash, clean, time.Now().UnixMilli())
	if err != nil {
		return "", fmt.Errorf("upsert username: %w", err)
	}
	return clean, nil
}

// ExportPack exports active segments as a portable laughing-ghost-segments/v1 JSON pack.
func (s *SQLiteStore) ExportPack(ctx context.Context, videoID string, limit int) (segment.ExportPack, error) {
	pack := segment.ExportPack{
		Schema:     segment.PackSchema,
		ExportedAt: time.Now().UTC().Format(time.RFC3339Nano),
		Videos:     make(map[string][]segment.Segment),
	}

	videoID = strings.TrimSpace(videoID)
	if videoID != "" {
		canonical := segment.ToCanonicalVideoID(videoID)
		segs, err := s.GetSegments(ctx, canonical, "")
		if err != nil {
			return pack, err
		}
		if len(segs) > 0 {
			for i := range segs {
				segs[i].Source = "mirror"
			}
			pack.Videos[canonical] = segs
		}
		return pack, nil
	}

	if limit <= 0 {
		limit = 2000
	}
	if limit > 20000 {
		limit = 20000
	}

	rows, err := s.readDB.QueryContext(ctx, `
		SELECT id, video_id, raw_video_id, cid, start_time, end_time, category,
		       action_type, votes, locked, duration, source, note, updated_at
		FROM segments
		WHERE hidden = 0 AND votes > -2
		ORDER BY updated_at DESC
		LIMIT ?
	`, limit)
	if err != nil {
		return pack, fmt.Errorf("export query: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		seg, err := scanSegment(rows)
		if err != nil {
			return pack, fmt.Errorf("scan export row: %w", err)
		}
		seg.Source = "mirror"
		pack.Videos[seg.VideoID] = append(pack.Videos[seg.VideoID], seg)
	}
	if err := rows.Err(); err != nil {
		return pack, fmt.Errorf("iterate export rows: %w", err)
	}

	return pack, nil
}

// SetMeta inserts or updates a metadata key-value entry.
func (s *SQLiteStore) SetMeta(ctx context.Context, key, value string) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err := s.writeDB.ExecContext(ctx, `
		INSERT INTO meta (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value
	`, key, value)
	if err != nil {
		return fmt.Errorf("set meta %q: %w", key, err)
	}
	s.invalidateStats()
	return nil
}

// Stats returns database segment/video counts and metadata with short-lived in-memory caching.
func (s *SQLiteStore) Stats(ctx context.Context) (Stats, error) {
	s.statsMu.RLock()
	if s.statsCache != nil && time.Since(s.statsAt) < statsCacheTTL {
		cached := cloneStats(*s.statsCache)
		s.statsMu.RUnlock()
		return cached, nil
	}
	s.statsMu.RUnlock()

	var totalSegments, videos int64
	var activeSegments sql.NullInt64
	err := s.readDB.QueryRowContext(ctx, `
		SELECT
			COUNT(*) AS totalSegments,
			SUM(CASE WHEN hidden = 0 AND votes > -2 THEN 1 ELSE 0 END) AS activeSegments,
			COUNT(DISTINCT video_id) AS videos
		FROM segments
	`).Scan(&totalSegments, &activeSegments, &videos)
	if err != nil {
		return Stats{}, fmt.Errorf("query stats: %w", err)
	}

	meta := make(map[string]string)
	rows, err := s.readDB.QueryContext(ctx, `SELECT key, value FROM meta`)
	if err != nil {
		return Stats{}, fmt.Errorf("query meta: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return Stats{}, fmt.Errorf("scan meta: %w", err)
		}
		meta[k] = v
	}
	if err := rows.Err(); err != nil {
		return Stats{}, fmt.Errorf("iterate meta: %w", err)
	}

	out := Stats{
		Videos:         videos,
		Segments:       totalSegments,
		ActiveSegments: activeSegments.Int64,
		Meta:           meta,
	}

	s.statsMu.Lock()
	cached := cloneStats(out)
	s.statsCache = &cached
	s.statsAt = time.Now()
	s.statsMu.Unlock()

	return out, nil
}

func cloneStats(in Stats) Stats {
	meta := make(map[string]string, len(in.Meta))
	keys := make([]string, 0, len(in.Meta))
	for k := range in.Meta {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		meta[k] = in.Meta[k]
	}
	return Stats{
		Videos:         in.Videos,
		Segments:       in.Segments,
		ActiveSegments: in.ActiveSegments,
		Meta:           meta,
	}
}

// Audit returns an operator-focused slop-detection report with one-way hashed identifiers only.
func (s *SQLiteStore) Audit(ctx context.Context, limit int) (AuditReport, error) {
	if limit <= 0 {
		limit = 25
	}
	if limit > 100 {
		limit = 100
	}

	report := AuditReport{
		OK:             true,
		AuditedAt:      time.Now().UTC().Format(time.RFC3339Nano),
		ActiveUsers:    []AuditUser{},
		ActiveVoters:   []AuditVoter{},
		RecentSegments: []AuditSegment{},
	}

	if err := s.readDB.QueryRowContext(ctx, `
		SELECT
			(SELECT COUNT(*) FROM segments),
			(SELECT COUNT(*) FROM segments WHERE hidden = 0 AND votes > -2),
			(SELECT COUNT(*) FROM segments WHERE hidden != 0),
			(SELECT COUNT(*) FROM segments WHERE votes <= -2),
			(SELECT COUNT(*) FROM segments WHERE locked != 0),
			(SELECT COUNT(*) FROM votes),
			(SELECT COUNT(DISTINCT voter_hash) FROM votes),
			(SELECT COUNT(*) FROM usernames),
			(SELECT COUNT(*) FROM shadow_banned_ips),
			(SELECT COUNT(*) FROM shadow_banned_users)
	`).Scan(
		&report.Counts.TotalSegments,
		&report.Counts.ActiveSegments,
		&report.Counts.HiddenSegments,
		&report.Counts.DownvotedSegments,
		&report.Counts.LockedSegments,
		&report.Counts.TotalVotes,
		&report.Counts.UniqueVoters,
		&report.Counts.TotalUsernames,
		&report.Counts.ShadowBannedIPs,
		&report.Counts.ShadowBannedUsers,
	); err != nil {
		return AuditReport{}, fmt.Errorf("audit counts: %w", err)
	}

	userRows, err := s.readDB.QueryContext(ctx, `
		SELECT
			u.user_hash,
			u.owner_hash,
			u.username,
			u.updated_at,
			(SELECT COUNT(*) FROM segments seg WHERE seg.submitter_hash != '' AND (seg.submitter_hash = u.owner_hash OR seg.submitter_hash = u.user_hash)) AS submitted_count,
			(SELECT COUNT(*) FROM segments seg WHERE seg.submitter_hash != '' AND (seg.submitter_hash = u.owner_hash OR seg.submitter_hash = u.user_hash) AND seg.hidden = 0 AND seg.votes > -2) AS active_count
		FROM usernames u
		ORDER BY u.updated_at DESC
		LIMIT ?
	`, limit)
	if err != nil {
		return AuditReport{}, fmt.Errorf("audit users: %w", err)
	}
	defer userRows.Close()
	for userRows.Next() {
		var u AuditUser
		if err := userRows.Scan(&u.PublicUserID, &u.OwnerHash, &u.Username, &u.UpdatedAt, &u.SubmittedSegments, &u.ActiveSubmittedSegments); err != nil {
			return AuditReport{}, fmt.Errorf("scan audit user: %w", err)
		}
		report.ActiveUsers = append(report.ActiveUsers, u)
	}
	if err := userRows.Err(); err != nil {
		return AuditReport{}, fmt.Errorf("iterate audit users: %w", err)
	}

	voterRows, err := s.readDB.QueryContext(ctx, `
		SELECT voter_hash, COUNT(*) AS vote_count, SUM(delta) AS net_delta
		FROM votes
		GROUP BY voter_hash
		ORDER BY vote_count DESC
		LIMIT ?
	`, limit)
	if err != nil {
		return AuditReport{}, fmt.Errorf("audit voters: %w", err)
	}
	defer voterRows.Close()
	for voterRows.Next() {
		var v AuditVoter
		if err := voterRows.Scan(&v.VoterHash, &v.VoteCount, &v.NetDelta); err != nil {
			return AuditReport{}, fmt.Errorf("scan audit voter: %w", err)
		}
		report.ActiveVoters = append(report.ActiveVoters, v)
	}
	if err := voterRows.Err(); err != nil {
		return AuditReport{}, fmt.Errorf("iterate audit voters: %w", err)
	}

	segRows, err := s.readDB.QueryContext(ctx, `
		SELECT id, video_id, cid, start_time, end_time, category, action_type,
		       votes, locked, hidden, note, submitter_hash, ip_hash, updated_at
		FROM segments
		ORDER BY updated_at DESC
		LIMIT ?
	`, limit)
	if err != nil {
		return AuditReport{}, fmt.Errorf("audit segments: %w", err)
	}
	defer segRows.Close()
	for segRows.Next() {
		var seg AuditSegment
		if err := segRows.Scan(
			&seg.ID, &seg.VideoID, &seg.CID, &seg.Start, &seg.End, &seg.Category,
			&seg.ActionType, &seg.Votes, &seg.Locked, &seg.Hidden, &seg.Note,
			&seg.SubmitterHash, &seg.IPHash, &seg.UpdatedAt,
		); err != nil {
			return AuditReport{}, fmt.Errorf("scan audit segment: %w", err)
		}
		report.RecentSegments = append(report.RecentSegments, seg)
	}
	if err := segRows.Err(); err != nil {
		return AuditReport{}, fmt.Errorf("iterate audit segments: %w", err)
	}

	return report, nil
}

