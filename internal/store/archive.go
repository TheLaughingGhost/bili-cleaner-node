package store

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/TheLaughingGhost/bili-cleaner-node/internal/segment"
)

// ImportResult summarizes a bulk archive import run.
type ImportResult struct {
	Inserted       int64
	Skipped        int64
	Videos         int64
	TotalSegments  int64
	ActiveSegments int64
	ArchiveSHA256  string
	Elapsed        time.Duration
}

// ShardBuildResult summarizes a 256-shard Cloudflare edge asset build.
type ShardBuildResult struct {
	Shards         int
	Videos         int
	ActiveSegments int64
	TotalBytes     int64
	MaxShardBytes  int64
	Elapsed        time.Duration
}

func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func openCSVReader(srcPath string) (io.ReadCloser, *zip.ReadCloser, error) {
	if strings.EqualFold(filepath.Ext(srcPath), ".zip") {
		zr, err := zip.OpenReader(srcPath)
		if err != nil {
			return nil, nil, fmt.Errorf("open archive zip: %w", err)
		}
		for _, f := range zr.File {
			if filepath.Base(f.Name) == "sponsorTimes.csv" {
				rc, err := f.Open()
				if err != nil {
					_ = zr.Close()
					return nil, nil, fmt.Errorf("open sponsorTimes.csv in zip: %w", err)
				}
				return rc, zr, nil
			}
		}
		_ = zr.Close()
		return nil, nil, errors.New("sponsorTimes.csv not found inside zip archive")
	}

	f, err := os.Open(srcPath)
	if err != nil {
		return nil, nil, fmt.Errorf("open csv file: %w", err)
	}
	return f, nil, nil
}

// ImportArchive stream-imports a BilibiliSponsorBlock database.zip or sponsorTimes.csv
// into SQLite with batched transactions, matching scripts/import-archive.py.
func (s *SQLiteStore) ImportArchive(ctx context.Context, srcPath, snapshotLabel string) (ImportResult, error) {
	started := time.Now()
	if strings.TrimSpace(snapshotLabel) == "" {
		snapshotLabel = "archive:imported"
	}

	digest, err := sha256File(srcPath)
	if err != nil {
		return ImportResult{}, fmt.Errorf("hash archive: %w", err)
	}

	rc, zr, err := openCSVReader(srcPath)
	if err != nil {
		return ImportResult{}, err
	}
	defer func() {
		_ = rc.Close()
		if zr != nil {
			_ = zr.Close()
		}
	}()

	reader := csv.NewReader(rc)
	reader.FieldsPerRecord = -1
	reader.LazyQuotes = true
	reader.ReuseRecord = true

	headerRow, err := reader.Read()
	if err != nil {
		return ImportResult{}, fmt.Errorf("read csv header: %w", err)
	}
	colIdx := make(map[string]int, len(headerRow))
	for i, name := range headerRow {
		colIdx[strings.TrimPrefix(strings.TrimSpace(name), "\ufeff")] = i
	}

	getField := func(rec []string, name string) string {
		idx, ok := colIdx[name]
		if !ok || idx < 0 || idx >= len(rec) {
			return ""
		}
		return strings.TrimSpace(rec[idx])
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	if !s.shared {
		_, _ = s.writeDB.ExecContext(ctx, `PRAGMA synchronous = OFF; PRAGMA cache_size = -64000;`)
		defer func() {
			_, _ = s.writeDB.ExecContext(context.Background(), `PRAGMA synchronous = NORMAL;`)
		}()
	}

	if _, err := s.writeDB.ExecContext(ctx, `
		DROP INDEX IF EXISTS idx_segments_video_id;
		DROP INDEX IF EXISTS idx_segments_raw_vid;
		DROP INDEX IF EXISTS idx_segments_hash_prefix;
		DROP INDEX IF EXISTS idx_segments_updated_at;
	`); err != nil {
		return ImportResult{}, fmt.Errorf("drop indexes before import: %w", err)
	}

	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return ImportResult{}, fmt.Errorf("begin import tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	stmt, err := tx.PrepareContext(ctx, `
		INSERT OR REPLACE INTO segments (
			id, video_id, raw_video_id, cid, hash_prefix,
			start_time, end_time, category, action_type,
			votes, locked, hidden, views, duration, source, note, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`)
	if err != nil {
		return ImportResult{}, fmt.Errorf("prepare import stmt: %w", err)
	}
	defer stmt.Close()

	var inserted, skipped int64
	for {
		if err := ctx.Err(); err != nil {
			return ImportResult{}, err
		}
		rec, err := reader.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			skipped++
			continue
		}

		rawVid := getField(rec, "videoID")
		uuid := getField(rec, "UUID")
		cat, okCat := segment.ResolveCategory(getField(rec, "category"))
		if rawVid == "" || uuid == "" || !okCat {
			skipped++
			continue
		}

		action := getField(rec, "actionType")
		if !segment.IsValidActionType(action) {
			if cat == "poi_highlight" {
				action = "poi"
			} else {
				action = "skip"
			}
		}

		startT, err1 := parseFloatOrZero(getField(rec, "startTime"))
		endT, err2 := parseFloatOrZero(getField(rec, "endTime"))
		votesF, err3 := parseFloatOrZero(getField(rec, "votes"))
		viewsF, err4 := parseFloatOrZero(getField(rec, "views"))
		durF, err5 := parseFloatOrZero(getField(rec, "videoDuration"))
		tsF, err6 := parseFloatOrZero(getField(rec, "timeSubmitted"))
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil || err5 != nil || err6 != nil {
			skipped++
			continue
		}
		if startT < 0 || endT < startT {
			skipped++
			continue
		}

		startT = math.Round(startT*1000) / 1000
		endT = math.Round(endT*1000) / 1000
		durF = math.Round(durF*1000) / 1000

		locked := 0
		if v := getField(rec, "locked"); v != "" && v != "0" {
			locked = 1
		}
		hidden := 0
		if v := getField(rec, "hidden"); v != "" && v != "0" {
			hidden = 1
		}
		if v := getField(rec, "shadowHidden"); v != "" && v != "0" {
			hidden = 1
		}

		var canonicalVid string
		if len(rawVid) >= 2 && strings.EqualFold(rawVid[:2], "BV") {
			canonicalVid = "bili:BV" + rawVid[2:]
		} else {
			canonicalVid = "bili:" + rawVid
		}

		hashed := strings.ToLower(getField(rec, "hashedVideoID"))
		var hashPrefix string
		if len(hashed) >= 4 {
			hashPrefix = hashed[:4]
		} else {
			hashPrefix = segment.HashPrefix(rawVid)
		}

		cid := segment.TruncateRunes(getField(rec, "cid"), segment.MaxCIDLen)
		note := segment.TruncateRunes(getField(rec, "description"), segment.MaxNoteRunes)

		if _, err := stmt.ExecContext(ctx,
			uuid,
			canonicalVid,
			rawVid,
			cid,
			hashPrefix,
			startT,
			endT,
			cat,
			action,
			int64(votesF),
			locked,
			hidden,
			int64(viewsF),
			durF,
			snapshotLabel,
			note,
			int64(tsF),
		); err != nil {
			return ImportResult{}, fmt.Errorf("insert archive row %q: %w", uuid, err)
		}
		inserted++
	}

	if err := stmt.Close(); err != nil {
		return ImportResult{}, fmt.Errorf("close import stmt: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return ImportResult{}, fmt.Errorf("commit archive import: %w", err)
	}

	if _, err := s.writeDB.ExecContext(ctx, `
		CREATE INDEX IF NOT EXISTS idx_segments_video_id ON segments(video_id);
		CREATE INDEX IF NOT EXISTS idx_segments_raw_vid ON segments(raw_video_id);
		CREATE INDEX IF NOT EXISTS idx_segments_hash_prefix ON segments(hash_prefix);
		CREATE INDEX IF NOT EXISTS idx_segments_updated_at ON segments(updated_at DESC);
	`); err != nil {
		return ImportResult{}, fmt.Errorf("rebuild indexes after import: %w", err)
	}

	metaEntries := [][2]string{
		{"archive_source", filepath.Base(srcPath)},
		{"archive_snapshot", snapshotLabel},
		{"archive_sha256", digest},
		{"imported_at", time.Now().UTC().Format(time.RFC3339)},
		{"imported_rows", strconv.FormatInt(inserted, 10)},
	}
	for _, kv := range metaEntries {
		if _, err := s.writeDB.ExecContext(ctx, `
			INSERT INTO meta (key, value) VALUES (?, ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value
		`, kv[0], kv[1]); err != nil {
			return ImportResult{}, fmt.Errorf("write archive meta %q: %w", kv[0], err)
		}
	}

	s.invalidateStats()
	stats, err := s.Stats(ctx)
	if err != nil {
		return ImportResult{}, err
	}

	return ImportResult{
		Inserted:       inserted,
		Skipped:        skipped,
		Videos:         stats.Videos,
		TotalSegments:  stats.Segments,
		ActiveSegments: stats.ActiveSegments,
		ArchiveSHA256:  digest,
		Elapsed:        time.Since(started),
	}, nil
}

func parseFloatOrZero(raw string) (float64, error) {
	if raw == "" {
		return 0, nil
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, fmt.Errorf("invalid float %q", raw)
	}
	return v, nil
}

// BuildShards compiles all active SQLite segments into 256 compact JSON edge shards
// (00.json..ff.json) plus manifest.json, matching cloudflare/scripts/build-shards.py.
func (s *SQLiteStore) BuildShards(ctx context.Context, outDir string) (ShardBuildResult, error) {
	started := time.Now()
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return ShardBuildResult{}, fmt.Errorf("create shards dir: %w", err)
	}

	stats, err := s.Stats(ctx)
	if err != nil {
		return ShardBuildResult{}, err
	}

	type shardDoc struct {
		V map[string][][8]any `json:"v"`
		P map[string][]string `json:"p"`
	}

	vBuckets := make([]map[string][][8]any, 256)
	pSets := make([]map[string]map[string]struct{}, 256)
	for i := 0; i < 256; i++ {
		vBuckets[i] = make(map[string][][8]any)
		pSets[i] = make(map[string]map[string]struct{})
	}

	rows, err := s.readDB.QueryContext(ctx, `
		SELECT id, raw_video_id, cid, hash_prefix, start_time, end_time,
		       category, action_type, votes, updated_at
		FROM segments
		WHERE hidden = 0 AND votes > -2
		ORDER BY raw_video_id ASC, start_time ASC, votes DESC
	`)
	if err != nil {
		return ShardBuildResult{}, fmt.Errorf("query rows for shards: %w", err)
	}
	defer rows.Close()

	uniqueVideos := make(map[string]struct{})
	var totalSegments int64

	for rows.Next() {
		var (
			id, rawVid, cid, hashPrefix, cat, act string
			startT, endT                          float64
			votes                                 int
			updatedAt                             int64
		)
		if err := rows.Scan(&id, &rawVid, &cid, &hashPrefix, &startT, &endT, &cat, &act, &votes, &updatedAt); err != nil {
			return ShardBuildResult{}, fmt.Errorf("scan shard row: %w", err)
		}
		if len(hashPrefix) < 4 {
			hashPrefix = segment.HashPrefix(rawVid)
		}
		bIdx, err := strconv.ParseInt(hashPrefix[:2], 16, 32)
		if err != nil || bIdx < 0 || bIdx >= 256 {
			continue
		}
		sub2 := strings.ToLower(hashPrefix[2:4])

		tuple := [8]any{
			id,
			math.Round(startT*100) / 100,
			math.Round(endT*100) / 100,
			cat,
			act,
			votes,
			cid,
			updatedAt,
		}
		vBuckets[bIdx][rawVid] = append(vBuckets[bIdx][rawVid], tuple)
		if pSets[bIdx][sub2] == nil {
			pSets[bIdx][sub2] = make(map[string]struct{})
		}
		pSets[bIdx][sub2][rawVid] = struct{}{}
		uniqueVideos[rawVid] = struct{}{}
		totalSegments++
	}
	if err := rows.Err(); err != nil {
		return ShardBuildResult{}, fmt.Errorf("iterate shard rows: %w", err)
	}

	var totalBytes, maxBytes int64
	for i := 0; i < 256; i++ {
		if err := ctx.Err(); err != nil {
			return ShardBuildResult{}, err
		}
		pMap := make(map[string][]string, len(pSets[i]))
		for sub2, vidSet := range pSets[i] {
			vids := make([]string, 0, len(vidSet))
			for v := range vidSet {
				vids = append(vids, v)
			}
			sort.Strings(vids)
			pMap[sub2] = vids
		}

		payload, err := json.Marshal(shardDoc{
			V: vBuckets[i],
			P: pMap,
		})
		if err != nil {
			return ShardBuildResult{}, fmt.Errorf("marshal shard %02x: %w", i, err)
		}
		shardPath := filepath.Join(outDir, fmt.Sprintf("%02x.json", i))
		if err := os.WriteFile(shardPath, payload, 0o644); err != nil {
			return ShardBuildResult{}, fmt.Errorf("write shard %02x: %w", i, err)
		}
		sz := int64(len(payload))
		totalBytes += sz
		if sz > maxBytes {
			maxBytes = sz
		}
	}

	manifest := map[string]any{
		"schema":         segment.ShardsSchema,
		"shards":         256,
		"videos":         len(uniqueVideos),
		"activeSegments": totalSegments,
		"totalBytes":     totalBytes,
		"maxShardBytes":  maxBytes,
		"builtAt":        time.Now().UTC().Format(time.RFC3339),
		"archive":        stats.Meta,
	}
	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return ShardBuildResult{}, fmt.Errorf("marshal manifest: %w", err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "manifest.json"), manifestBytes, 0o644); err != nil {
		return ShardBuildResult{}, fmt.Errorf("write manifest: %w", err)
	}

	return ShardBuildResult{
		Shards:         256,
		Videos:         len(uniqueVideos),
		ActiveSegments: totalSegments,
		TotalBytes:     totalBytes,
		MaxShardBytes:  maxBytes,
		Elapsed:        time.Since(started),
	}, nil
}
