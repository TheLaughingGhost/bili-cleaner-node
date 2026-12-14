package store

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/TheLaughingGhost/bili-cleaner-node/internal/segment"
)

func floatPtr(v float64) *float64 { return &v }

func TestStoreCRUDVotingAndPrefix(t *testing.T) {
	ctx := context.Background()
	tmpDir := filepath.Join(t.TempDir(), "dir with spaces")
	dbPath := filepath.Join(tmpDir, "test.sqlite")

	st, err := Open(dbPath, "test-salt")
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer st.Close()

	if err := st.Ping(ctx); err != nil {
		t.Fatalf("Ping failed: %v", err)
	}

	// Add skip segment
	seg, created, err := st.AddSegment(ctx, segment.Input{
		VideoID:  "bili:BV1ghost999",
		Start:    120,
		End:      floatPtr(175),
		Category: "sponsor",
		CID:      "1001",
		Note:     "mid-roll ad",
	}, "10.0.0.1", "user-1")
	if err != nil {
		t.Fatalf("AddSegment failed: %v", err)
	}
	if !created || seg.Votes != 1 || seg.Source != "go-node" {
		t.Fatalf("unexpected created segment: created=%v seg=%+v", created, seg)
	}

	// Re-submitting identical segment from a second IP upvotes it rather than duplicating
	dupSeg, created2, err := st.AddSegment(ctx, segment.Input{
		VideoID:  "BV1ghost999",
		Start:    120,
		End:      floatPtr(175),
		Category: "sponsor",
	}, "10.0.0.2", "user-2")
	if err != nil {
		t.Fatalf("duplicate AddSegment failed: %v", err)
	}
	if created2 || dupSeg.Votes != 2 {
		t.Fatalf("expected existing segment upvoted to 2, got created=%v votes=%d", created2, dupSeg.Votes)
	}

	// Add a full-video label on the same video
	_, createdFull, err := st.AddSegment(ctx, segment.Input{
		VideoID:    "BV1ghost999",
		Start:      0,
		End:        floatPtr(0),
		Category:   "exclusive_access",
		ActionType: "full",
	}, "10.0.0.1", "user-1")
	if err != nil || !createdFull {
		t.Fatalf("AddSegment full label failed: created=%v err=%v", createdFull, err)
	}

	// Query by canonical, bare BV, and CID
	listCan, err := st.GetSegments(ctx, "bili:BV1ghost999", "")
	if err != nil || len(listCan) != 2 {
		t.Fatalf("GetSegments canonical: len=%d err=%v", len(listCan), err)
	}
	listRaw, err := st.GetSegments(ctx, "BV1ghost999", "1001")
	if err != nil || len(listRaw) != 2 {
		t.Fatalf("GetSegments raw+matching cid: len=%d err=%v", len(listRaw), err)
	}
	listOtherCID, err := st.GetSegments(ctx, "BV1ghost999", "9999")
	if err != nil || len(listOtherCID) != 1 || listOtherCID[0].ActionType != "full" {
		t.Fatalf("GetSegments unmatched cid should return only cid-less full label, got %+v err=%v", listOtherCID, err)
	}

	// Prefix query (4-char and 6-char) + filters
	fullHash := segment.SHA256Hex("BV1ghost999")
	buckets, err := st.GetSegmentsByHashPrefix(ctx, fullHash[:4], PrefixQueryOptions{})
	if err != nil || len(buckets) != 1 || len(buckets[0].Segments) != 2 {
		t.Fatalf("4-char prefix lookup failed: len=%d err=%v", len(buckets), err)
	}
	buckets6, err := st.GetSegmentsByHashPrefix(ctx, fullHash[:6], PrefixQueryOptions{
		Categories: map[string]struct{}{"sponsor": {}},
	})
	if err != nil || len(buckets6) != 1 || len(buckets6[0].Segments) != 1 {
		t.Fatalf("6-char filtered prefix lookup failed: %+v err=%v", buckets6, err)
	}
	labelBuckets, err := st.GetSegmentsByHashPrefix(ctx, fullHash[:4], PrefixQueryOptions{OnlyFullLabels: true})
	if err != nil || len(labelBuckets) != 1 || len(labelBuckets[0].Segments) != 1 || labelBuckets[0].Segments[0].ActionType != "full" {
		t.Fatalf("videoLabels prefix lookup failed: %+v err=%v", labelBuckets, err)
	}

	// Vote mismatch check
	if _, err := st.Vote(ctx, "bili:BV1wrong", seg.ID, -1, "10.0.0.1", "user-1"); !errors.Is(err, ErrVideoMismatch) {
		t.Fatalf("expected ErrVideoMismatch, got %v", err)
	}

	// VoteSponsorTime undo (type=20) removes 10.0.0.2's upvote -> drops votes from 2 to 1
	votesAfterUndo, err := st.VoteSponsorTime(ctx, seg.ID, 20, "10.0.0.2", "user-2")
	if err != nil || votesAfterUndo != 1 {
		t.Fatalf("expected votes=1 after undo, got %d err=%v", votesAfterUndo, err)
	}

	// Downvote from 3 distinct IPs -> drops to -3 (<= -2) and hides segment
	for _, ip := range []string{"10.0.0.1", "10.0.0.2", "10.0.0.3"} {
		if _, err := st.Vote(ctx, "bili:BV1ghost999", seg.ID, -1, ip, ""); err != nil {
			t.Fatalf("Vote(%s) failed: %v", ip, err)
		}
	}
	afterDownvote, err := st.GetSegments(ctx, "bili:BV1ghost999", "")
	if err != nil || len(afterDownvote) != 1 || afterDownvote[0].ActionType != "full" {
		t.Fatalf("expected downvoted skip segment hidden, got %+v err=%v", afterDownvote, err)
	}

	// Attempting to resurrect heavily downvoted non-full segment is rejected
	if _, err := st.Vote(ctx, "bili:BV1ghost999", seg.ID, 1, "10.0.0.9", ""); !errors.Is(err, ErrSegmentDownvoted) {
		t.Fatalf("expected ErrSegmentDownvoted on resurrection attempt, got %v", err)
	}

	// Views & Username persistence
	if err := st.IncrementViews(ctx, seg.ID); err != nil {
		t.Fatalf("IncrementViews failed: %v", err)
	}
	defaultA, err := st.GetUsername(ctx, "user-abc")
	if err != nil || defaultA != "" {
		t.Fatalf("expected empty default username when unset, got %q err=%v", defaultA, err)
	}
	defaultB, err := st.GetUsername(ctx, "user-xyz")
	if err != nil || defaultB != "" {
		t.Fatalf("expected empty default username for another unset user, got %q err=%v", defaultB, err)
	}
	if saved, err := st.SetUsername(ctx, "user-abc", "GhostPilot"); err != nil || saved != "GhostPilot" {
		t.Fatalf("SetUsername failed: %q err=%v", saved, err)
	}
	if name, err := st.GetUsername(ctx, "user-abc"); err != nil || name != "GhostPilot" {
		t.Fatalf("expected stored username GhostPilot, got %q err=%v", name, err)
	}
	pubID := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	if saved, err := st.SetUsernameWithPublicID(ctx, "owner-1", pubID, "CustomName"); err != nil || saved != "CustomName" {
		t.Fatalf("SetUsernameWithPublicID failed: %q err=%v", saved, err)
	}
	if name, err := st.GetUsername(ctx, pubID); err != nil || name != "CustomName" {
		t.Fatalf("expected CustomName via publicUserID, got %q err=%v", name, err)
	}
	if _, err := st.SetUsernameWithPublicID(ctx, "attacker-2", pubID, "Hijacked"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden on hijack attempt, got %v", err)
	}

	// ExportPack
	pack, err := st.ExportPack(ctx, "", 100)
	if err != nil {
		t.Fatalf("ExportPack failed: %v", err)
	}
	if pack.Schema != segment.PackSchema || len(pack.Videos["bili:BV1ghost999"]) != 1 {
		t.Fatalf("unexpected export pack: %+v", pack)
	}
}

func TestAntiAbuseProtections(t *testing.T) {
	ctx := context.Background()
	st, err := Open(":memory:", "guard-salt")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	st.SetLimits(3, 2)

	// 1. Single-IP sybil userID rotation cannot cast multiple downvotes
	seg, _, err := st.AddSegment(ctx, segment.Input{
		VideoID:  "BV1guard001",
		Start:    10,
		End:      floatPtr(30),
		Category: "sponsor",
	}, "198.51.100.1", "creator")
	if err != nil {
		t.Fatalf("AddSegment: %v", err)
	}
	for _, fakeUser := range []string{"sybil-1", "sybil-2", "sybil-3"} {
		votes, err := st.VoteSponsorTime(ctx, seg.ID, 0, "198.51.100.50", fakeUser)
		if err != nil {
			t.Fatalf("VoteSponsorTime(%s): %v", fakeUser, err)
		}
		if votes != 0 {
			t.Fatalf("single IP rotating userID should only cast 1 vote (total=0), got %d", votes)
		}
	}

	// 2. Locked segment rejects downvotes
	if err := st.SetSegmentLocked(ctx, seg.ID, true); err != nil {
		t.Fatalf("SetSegmentLocked: %v", err)
	}
	if _, err := st.VoteSponsorTime(ctx, seg.ID, 0, "198.51.100.51", "troll"); !errors.Is(err, ErrSegmentLocked) {
		t.Fatalf("expected ErrSegmentLocked on locked segment downvote, got %v", err)
	}
	if _, err := st.Vote(ctx, "BV1guard001", seg.ID, -1, "198.51.100.51", "troll"); !errors.Is(err, ErrSegmentLocked) {
		t.Fatalf("expected ErrSegmentLocked via Vote, got %v", err)
	}

	// 3. Per-IP daily submission limit (2 per video per day)
	if _, _, err := st.AddSegment(ctx, segment.Input{
		VideoID: "BV1guard001", Start: 40, End: floatPtr(50), Category: "intro",
	}, "198.51.100.1", "creator"); err != nil {
		t.Fatalf("2nd submission should succeed: %v", err)
	}
	if _, _, err := st.AddSegment(ctx, segment.Input{
		VideoID: "BV1guard001", Start: 60, End: floatPtr(70), Category: "outro",
	}, "198.51.100.1", "creator"); !errors.Is(err, ErrSubmissionRateLimited) {
		t.Fatalf("3rd submission from same IP/video expected ErrSubmissionRateLimited, got %v", err)
	}

	// 4. Per-video active segment cap (max 3 total)
	if _, _, err := st.AddSegment(ctx, segment.Input{
		VideoID: "BV1guard001", Start: 80, End: floatPtr(90), Category: "outro",
	}, "198.51.100.2", "other"); err != nil {
		t.Fatalf("3rd total active segment should succeed: %v", err)
	}
	if _, _, err := st.AddSegment(ctx, segment.Input{
		VideoID: "BV1guard001", Start: 100, End: floatPtr(110), Category: "filler",
	}, "198.51.100.3", "another"); !errors.Is(err, ErrTooManyVideoSegments) {
		t.Fatalf("4th active segment expected ErrTooManyVideoSegments, got %v", err)
	}

	// 5. Silent shadow-banning + hideExisting + automatic IP -> userID ban propagation
	spammed, _, err := st.AddSegment(ctx, segment.Input{
		VideoID: "BV1spamVid01", Start: 5, End: floatPtr(15), Category: "sponsor",
	}, "203.0.113.7", "bad-actor-1")
	if err != nil {
		t.Fatalf("pre-ban submit: %v", err)
	}
	if err := st.ShadowBan(ctx, "203.0.113.7", "", "spam flood", true); err != nil {
		t.Fatalf("ShadowBan: %v", err)
	}
	// Existing community submission from banned IP should now be hidden
	afterBan, err := st.GetSegments(ctx, "BV1spamVid01", "")
	if err != nil || len(afterBan) != 0 {
		t.Fatalf("expected prior spam segment hidden, got %+v err=%v", afterBan, err)
	}
	// New submission from banned IP with a brand-new userID succeeds silently but stays hidden AND propagates ban to userID!
	if _, _, err := st.AddSegment(ctx, segment.Input{
		VideoID: "BV1spamVid01", Start: 20, End: floatPtr(30), Category: "sponsor",
	}, "203.0.113.7", "fresh-alt-user"); err != nil {
		t.Fatalf("shadow-banned submit should succeed silently: %v", err)
	}
	visible, err := st.GetSegments(ctx, "BV1spamVid01", "")
	if err != nil || len(visible) != 0 {
		t.Fatalf("shadow-banned submission must not be visible, got %+v", visible)
	}
	// Now fresh-alt-user switches to a clean IP -> propagated userID ban still catches them!
	bannedPropagated, err := st.IsShadowBanned(ctx, "fresh-alt-user", "198.51.100.200")
	if err != nil || !bannedPropagated {
		t.Fatalf("expected IP ban to propagate to fresh-alt-user, got banned=%v err=%v", bannedPropagated, err)
	}
	// Shadow-banned vote is silently ignored without mutating votes
	if _, err := st.Vote(ctx, "BV1guard001", seg.ID, 1, "203.0.113.7", "fresh-alt-user"); err != nil {
		t.Fatalf("shadow-banned vote should return nil error silently: %v", err)
	}
	_ = spammed

	// Unban restores normal behavior
	if err := st.Unban(ctx, "203.0.113.7", "fresh-alt-user"); err != nil {
		t.Fatalf("Unban: %v", err)
	}
	stillBanned, err := st.IsShadowBanned(ctx, "fresh-alt-user", "203.0.113.7")
	if err != nil || stillBanned {
		t.Fatalf("expected unbanned user/ip to be clean, got banned=%v err=%v", stillBanned, err)
	}
}

func TestImportArchiveAndBuildShards(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "archive.sqlite")
	zipPath := filepath.Join(tmpDir, "database.zip")

	csvData := "videoID,startTime,endTime,votes,locked,incorrectVotes,UUID,userID,timeSubmitted,views,category,actionType,service,videoDuration,hidden,reputation,shadowHidden,hashedVideoID,userAgent,description,cid\n" +
		"BV19PBwYaEoB,15.5,45.25,4,0,0,uuid-skip-1,u1,1730000000000,12,sponsor,skip,Bilibili,300,0,0,0,,ext,ad,27369212570\n" +
		"BV19PBwYaEoB,0,0,2,0,0,uuid-full-1,u1,1730000000001,5,sponsor,full,Bilibili,300,0,0,0,,ext,,27369212570\n" +
		"BV19PBwYaEoB,50,60,1,0,0,uuid-hidden,u1,1730000000002,0,intro,skip,Bilibili,300,1,0,0,,ext,,\n" +
		"BV19PBwYaEoB,70,80,1,0,0,uuid-badcat,u1,1730000000003,0,invalid_cat,skip,Bilibili,300,0,0,0,,ext,,\n"

	zf, err := os.Create(zipPath)
	if err != nil {
		t.Fatalf("create zip: %v", err)
	}
	zw := zip.NewWriter(zf)
	w, err := zw.Create("sponsorTimes.csv")
	if err != nil {
		t.Fatalf("zip entry: %v", err)
	}
	if _, err := w.Write([]byte(csvData)); err != nil {
		t.Fatalf("write zip entry: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip writer: %v", err)
	}
	if err := zf.Close(); err != nil {
		t.Fatalf("close zip file: %v", err)
	}

	st, err := Open(dbPath, "test-salt")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	res, err := st.ImportArchive(ctx, zipPath, "archive:test")
	if err != nil {
		t.Fatalf("ImportArchive: %v", err)
	}
	if res.Inserted != 3 || res.Skipped != 1 || res.ActiveSegments != 2 || res.Videos != 1 {
		t.Fatalf("unexpected import result: %+v", res)
	}

	shardsDir := filepath.Join(tmpDir, "shards")
	shardRes, err := st.BuildShards(ctx, shardsDir)
	if err != nil {
		t.Fatalf("BuildShards: %v", err)
	}
	if shardRes.Shards != 256 || shardRes.Videos != 1 || shardRes.ActiveSegments != 2 {
		t.Fatalf("unexpected shard result: %+v", shardRes)
	}

	// Verify BV19PBwYaEoB lands in shard 49.json with sub-prefix "2e"
	rawShard, err := os.ReadFile(filepath.Join(shardsDir, "49.json"))
	if err != nil {
		t.Fatalf("read 49.json: %v", err)
	}
	var parsed struct {
		V map[string][][]any  `json:"v"`
		P map[string][]string `json:"p"`
	}
	if err := json.Unmarshal(rawShard, &parsed); err != nil {
		t.Fatalf("unmarshal 49.json: %v", err)
	}
	if len(parsed.V["BV19PBwYaEoB"]) != 2 {
		t.Fatalf("expected 2 segments in 49.json, got %d", len(parsed.V["BV19PBwYaEoB"]))
	}
	if len(parsed.P["2e"]) != 1 || parsed.P["2e"][0] != "BV19PBwYaEoB" {
		t.Fatalf("expected BV19PBwYaEoB under p['2e'], got %+v", parsed.P["2e"])
	}
}

func TestStoreConcurrentReadsAndWrites(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "concurrent.sqlite")
	st, err := Open(dbPath, "race-salt")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	var wg sync.WaitGroup
	errCh := make(chan error, 64)

	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			start := float64(10 + idx*5)
			end := start + 3
			_, _, err := st.AddSegment(ctx, segment.Input{
				VideoID:  fmt.Sprintf("BV1race%02d", idx%4),
				Start:    start,
				End:      &end,
				Category: "sponsor",
			}, fmt.Sprintf("10.0.0.%d", idx), fmt.Sprintf("user-%d", idx))
			if err != nil {
				errCh <- err
			}
		}(i)
	}
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			if _, err := st.GetSegments(ctx, fmt.Sprintf("BV1race%02d", idx%4), ""); err != nil {
				errCh <- err
			}
			if _, err := st.Stats(ctx); err != nil {
				errCh <- err
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent store error: %v", err)
	}
}

func TestSubmitterTrackingGlobalCapsAndAudit(t *testing.T) {
	ctx := context.Background()
	st, err := Open(":memory:", "audit-salt")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	st.SetLimits(50, 10)
	st.SetGlobalDailyLimits(2, 3)

	if _, err := st.SetUsername(ctx, "rotating-actor", "RotateUser"); err != nil {
		t.Fatalf("SetUsername: %v", err)
	}

	// Global per-IP daily cap across distinct videos (2/day)
	if _, _, err := st.AddSegment(ctx, segment.Input{
		VideoID: "BV1globVid01", Start: 10, End: floatPtr(20), Category: "sponsor",
	}, "198.51.100.1", "rotating-actor"); err != nil {
		t.Fatalf("1st submit: %v", err)
	}
	if _, _, err := st.AddSegment(ctx, segment.Input{
		VideoID: "BV1globVid02", Start: 10, End: floatPtr(20), Category: "sponsor",
	}, "198.51.100.1", "rotating-actor"); err != nil {
		t.Fatalf("2nd submit: %v", err)
	}
	if _, _, err := st.AddSegment(ctx, segment.Input{
		VideoID: "BV1globVid03", Start: 10, End: floatPtr(20), Category: "sponsor",
	}, "198.51.100.1", "rotating-actor"); !errors.Is(err, ErrSubmissionRateLimited) {
		t.Fatalf("expected global IP cap ErrSubmissionRateLimited, got %v", err)
	}

	// Switching IP allows 3rd submit for rotating-actor, then 4th hits per-user cap (3/day)
	if _, _, err := st.AddSegment(ctx, segment.Input{
		VideoID: "BV1globVid03", Start: 10, End: floatPtr(20), Category: "sponsor",
	}, "198.51.100.2", "rotating-actor"); err != nil {
		t.Fatalf("3rd submit from second IP: %v", err)
	}
	if _, _, err := st.AddSegment(ctx, segment.Input{
		VideoID: "BV1globVid04", Start: 10, End: floatPtr(20), Category: "sponsor",
	}, "198.51.100.3", "rotating-actor"); !errors.Is(err, ErrSubmissionRateLimited) {
		t.Fatalf("expected global user cap ErrSubmissionRateLimited, got %v", err)
	}

	// Audit reports counts, active users with submitted count, and recent segments with hashes
	report, err := st.Audit(ctx, 10)
	if err != nil {
		t.Fatalf("Audit: %v", err)
	}
	if report.Counts.TotalSegments != 3 || report.Counts.ActiveSegments != 3 {
		t.Fatalf("unexpected audit counts: %+v", report.Counts)
	}
	if len(report.ActiveUsers) != 1 || report.ActiveUsers[0].Username != "RotateUser" || report.ActiveUsers[0].SubmittedSegments != 3 {
		t.Fatalf("unexpected audit users: %+v", report.ActiveUsers)
	}
	if len(report.RecentSegments) != 3 || report.RecentSegments[0].SubmitterHash == "" || report.RecentSegments[0].IPHash == "" {
		t.Fatalf("expected submitterHash and ipHash populated in audit: %+v", report.RecentSegments)
	}

	// Shadow-banning by userID alone hides all 3 segments submitted across different IPs
	if err := st.ShadowBan(ctx, "", "rotating-actor", "slop burst", true); err != nil {
		t.Fatalf("ShadowBan by userID: %v", err)
	}
	for _, vid := range []string{"BV1globVid01", "BV1globVid02", "BV1globVid03"} {
		segs, err := st.GetSegments(ctx, vid, "")
		if err != nil || len(segs) != 0 {
			t.Fatalf("expected %s segments hidden after user shadow-ban, got %+v err=%v", vid, segs, err)
		}
	}
}

