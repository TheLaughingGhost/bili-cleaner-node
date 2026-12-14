package httpapi

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TheLaughingGhost/bili-cleaner-node/internal/segment"
	"github.com/TheLaughingGhost/bili-cleaner-node/internal/store"
)

func setupTestServer(t *testing.T, cfg Config) (*httptest.Server, *store.SQLiteStore) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "api.sqlite")
	st, err := store.Open(dbPath, "test-salt")
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	api := New(st, cfg)
	ts := httptest.NewServer(api)
	t.Cleanup(func() {
		ts.Close()
		api.Close()
		_ = st.Close()
	})
	return ts, st
}

func doJSON(t *testing.T, method, url string, body any, headers map[string]string) (*http.Response, []byte) {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal request body: %v", err)
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, url, r)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("HTTP %s %s failed: %v", method, url, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response body: %v", err)
	}
	return resp, raw
}

func TestDualProtocolEndpointsEndToEnd(t *testing.T) {
	ts, _ := setupTestServer(t, Config{
		RateLimitPerMin:        1000,
		WriteRateLimitPer15Min: 100,
		ExportRateLimitPerMin:  50,
		TrustProxy:             "x-forwarded-for",
	})

	// 1. CORS OPTIONS preflight
	resp, _ := doJSON(t, http.MethodOptions, ts.URL+"/api/segments", nil, nil)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("OPTIONS status = %d, want 204", resp.StatusCode)
	}
	if resp.Header.Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("missing CORS allow-origin header")
	}

	// 2. Embedded HTML status & privacy pages
	resp, raw := doJSON(t, http.MethodGet, ts.URL+"/", nil, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), "Bili-Cleaner") {
		t.Fatalf("GET / unexpected: status=%d", resp.StatusCode)
	}
	resp, raw = doJSON(t, http.MethodGet, ts.URL+"/privacy", nil, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), "Privacy Policy") {
		t.Fatalf("GET /privacy unexpected: status=%d", resp.StatusCode)
	}

	// 3. /api/ready and /health
	resp, raw = doJSON(t, http.MethodGet, ts.URL+"/api/ready", nil, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"ready"`) {
		t.Fatalf("GET /api/ready unexpected: %d %s", resp.StatusCode, raw)
	}
	resp, raw = doJSON(t, http.MethodGet, ts.URL+"/health", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /health status = %d", resp.StatusCode)
	}
	var health map[string]any
	if err := json.Unmarshal(raw, &health); err != nil {
		t.Fatalf("unmarshal health: %v", err)
	}
	if health["ok"] != true || health["runtime"] != "go" || health["readOnly"] != false {
		t.Fatalf("unexpected health payload: %+v", health)
	}

	// 4. LaughingGhost REST POST /api/segments requires a registered username first
	resp, raw = doJSON(t, http.MethodPost, ts.URL+"/api/segments", map[string]any{
		"videoId":  "bili:BV1ghost999",
		"start":    120,
		"end":      175,
		"category": "sponsor",
		"note":     "mid-roll ad",
	}, map[string]string{"X-Forwarded-For": "10.0.0.1"})
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(raw), "USERNAME_REQUIRED") {
		t.Fatalf("expected 403 USERNAME_REQUIRED without username, got %d %s", resp.StatusCode, raw)
	}
	resp, raw = doJSON(t, http.MethodPost, ts.URL+"/api/setUsername?userID=ghost-tester&username=GhostTester", nil, map[string]string{"X-Forwarded-For": "10.0.0.1"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("register test username status=%d body=%s", resp.StatusCode, raw)
	}

	resp, raw = doJSON(t, http.MethodPost, ts.URL+"/api/segments", map[string]any{
		"videoId":  "bili:BV1ghost999",
		"userID":   "ghost-tester",
		"start":    120,
		"end":      175,
		"category": "sponsor",
		"note":     "mid-roll ad",
	}, map[string]string{"X-Forwarded-For": "10.0.0.1"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/segments status = %d, body=%s", resp.StatusCode, raw)
	}
	var postOut struct {
		Segment segment.Segment `json:"segment"`
	}
	if err := json.Unmarshal(raw, &postOut); err != nil {
		t.Fatalf("unmarshal post segment: %v", err)
	}
	if postOut.Segment.Votes != 1 || postOut.Segment.UUID == "" || postOut.Segment.Range != [2]float64{120, 175} {
		t.Fatalf("unexpected posted segment: %+v", postOut.Segment)
	}

	// 5. GET /api/segments canonical & bare BV & missing videoId
	resp, _ = doJSON(t, http.MethodGet, ts.URL+"/api/segments", nil, nil)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for missing videoId, got %d", resp.StatusCode)
	}
	for _, q := range []string{"videoId=bili%3ABV1ghost999", "videoId=BV1ghost999"} {
		resp, raw = doJSON(t, http.MethodGet, ts.URL+"/api/segments?"+q, nil, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /api/segments?%s status=%d", q, resp.StatusCode)
		}
		var segResp struct {
			Segments []segment.Segment `json:"segments"`
		}
		if err := json.Unmarshal(raw, &segResp); err != nil || len(segResp.Segments) != 1 {
			t.Fatalf("GET /api/segments?%s unexpected: %s", q, raw)
		}
	}

	// 6. Native BilibiliSponsorBlock POST /api/skipSegments rejects unregistered userID, accepts registered userID
	resp, raw = doJSON(t, http.MethodPost, ts.URL+"/api/skipSegments", map[string]any{
		"videoID": "BV1ghost999",
		"userID":  "unregistered-user",
		"segments": []map[string]any{
			{"segment": []float64{2, 8}, "category": "intro", "actionType": "skip"},
		},
	}, map[string]string{"X-Forwarded-For": "10.0.0.10"})
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(raw), "USERNAME_REQUIRED") {
		t.Fatalf("expected 403 USERNAME_REQUIRED on skipSegments, got %d %s", resp.StatusCode, raw)
	}
	resp, raw = doJSON(t, http.MethodPost, ts.URL+"/api/skipSegments", map[string]any{
		"videoID": "BV1ghost999",
		"cid":     "27369212570",
		"userID":  "ghost-tester",
		"segments": []map[string]any{
			{"segment": []float64{2, 8}, "category": "intro", "actionType": "skip", "description": "opening"},
			{"segment": []float64{0, 0}, "category": "exclusive_access", "actionType": "full"},
		},
	}, map[string]string{"X-Forwarded-For": "10.0.0.10"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/skipSegments status=%d body=%s", resp.StatusCode, raw)
	}
	var nativeSaved []segment.Segment
	if err := json.Unmarshal(raw, &nativeSaved); err != nil || len(nativeSaved) != 2 {
		t.Fatalf("expected 2 native saved segments, got %s", raw)
	}

	// 7. Native k-anonymity GET /api/skipSegments/{prefix} and /api/videoLabels/{prefix}
	prefix := segment.HashPrefix("BV1ghost999")
	resp, raw = doJSON(t, http.MethodGet, ts.URL+"/api/skipSegments/"+prefix, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/skipSegments/%s status=%d body=%s", prefix, resp.StatusCode, raw)
	}
	var buckets []segment.VideoBucket
	if err := json.Unmarshal(raw, &buckets); err != nil || len(buckets) != 1 || len(buckets[0].Segments) != 3 {
		t.Fatalf("unexpected prefix buckets: %s", raw)
	}

	// Filtered by categories JSON array query param
	resp, raw = doJSON(t, http.MethodGet, ts.URL+"/api/skipSegments/"+prefix+`?categories=["intro"]`, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("filtered prefix status=%d body=%s", resp.StatusCode, raw)
	}
	if err := json.Unmarshal(raw, &buckets); err != nil || len(buckets) != 1 || len(buckets[0].Segments) != 1 || buckets[0].Segments[0].Category != "intro" {
		t.Fatalf("unexpected filtered buckets: %s", raw)
	}

	// videoLabels returns only full-video labels
	resp, raw = doJSON(t, http.MethodGet, ts.URL+"/api/videoLabels/"+prefix, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/videoLabels/%s status=%d body=%s", prefix, resp.StatusCode, raw)
	}
	if err := json.Unmarshal(raw, &buckets); err != nil || len(buckets) != 1 || len(buckets[0].Segments) != 1 || buckets[0].Segments[0].ActionType != "full" {
		t.Fatalf("unexpected videoLabels response: %s", raw)
	}

	// Unknown prefix returns 404 [] and invalid prefix returns 400
	resp, _ = doJSON(t, http.MethodGet, ts.URL+"/api/skipSegments/ffff", nil, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown prefix, got %d", resp.StatusCode)
	}
	resp, _ = doJSON(t, http.MethodGet, ts.URL+"/api/skipSegments/zz", nil, nil)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid prefix, got %d", resp.StatusCode)
	}

	// 8. Native voteOnSponsorTime: same-IP sybil rotation is deduplicated; distinct IP increments; undo restores
	introUUID := nativeSaved[0].UUID
	resp, raw = doJSON(t, http.MethodPost, ts.URL+"/api/voteOnSponsorTime?UUID="+introUUID+"&userID=sybil-alt&type=1", nil, map[string]string{"X-Forwarded-For": "10.0.0.10"})
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"votes":1`) {
		t.Fatalf("same-IP sybil upvote must stay deduplicated at 1: %d %s", resp.StatusCode, raw)
	}
	resp, raw = doJSON(t, http.MethodPost, ts.URL+"/api/voteOnSponsorTime?UUID="+introUUID+"&userID=voter2&type=1", nil, map[string]string{"X-Forwarded-For": "10.0.0.11"})
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"votes":2`) {
		t.Fatalf("distinct-IP upvote unexpected: %d %s", resp.StatusCode, raw)
	}
	resp, raw = doJSON(t, http.MethodPost, ts.URL+"/api/voteOnSponsorTime?UUID="+introUUID+"&userID=voter2&type=20", nil, map[string]string{"X-Forwarded-For": "10.0.0.11"})
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"votes":1`) {
		t.Fatalf("voteOnSponsorTime undo unexpected: %d %s", resp.StatusCode, raw)
	}
	resp, _ = doJSON(t, http.MethodPost, ts.URL+"/api/viewedVideoSponsorTime?UUID="+introUUID, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("viewedVideoSponsorTime status=%d", resp.StatusCode)
	}

	// 9. Username, userInfo, communityStats, OTA, export
	pubA := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	pubB := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	resp, raw = doJSON(t, http.MethodGet, ts.URL+"/api/userInfo?publicUserID="+pubA, nil, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"userName":""`) || !strings.Contains(string(raw), `"hasCustomUsername":false`) {
		t.Fatalf("default userInfo A unexpected: %d %s", resp.StatusCode, raw)
	}
	resp, raw = doJSON(t, http.MethodGet, ts.URL+"/api/userInfo?publicUserID="+pubB, nil, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"userName":""`) || !strings.Contains(string(raw), `"hasCustomUsername":false`) {
		t.Fatalf("default userInfo B unexpected: %d %s", resp.StatusCode, raw)
	}
	resp, raw = doJSON(t, http.MethodPost, ts.URL+"/api/setUsername?userID=u42&publicUserID="+pubA+"&username=CipherGhost", nil, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), "CipherGhost") {
		t.Fatalf("setUsername unexpected: %d %s", resp.StatusCode, raw)
	}
	resp, raw = doJSON(t, http.MethodGet, ts.URL+"/api/getUsername?userID=u42", nil, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), "CipherGhost") {
		t.Fatalf("getUsername unexpected: %d %s", resp.StatusCode, raw)
	}
	resp, raw = doJSON(t, http.MethodGet, ts.URL+"/api/userInfo?publicUserID="+pubA, nil, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), "CipherGhost") {
		t.Fatalf("userInfo unexpected: %d %s", resp.StatusCode, raw)
	}
	resp, _ = doJSON(t, http.MethodPost, ts.URL+"/api/setUsername?userID=intruder&publicUserID="+pubA+"&username=Hijacked", nil, nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on hijack attempt, got %d", resp.StatusCode)
	}
	resp, raw = doJSON(t, http.MethodGet, ts.URL+"/api/communityStats", nil, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"totalVideos":1`) {
		t.Fatalf("communityStats unexpected: %d %s", resp.StatusCode, raw)
	}
	resp, raw = doJSON(t, http.MethodGet, ts.URL+"/api/ota", nil, map[string]string{"X-Forwarded-Proto": "https"})
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), "https://") {
		t.Fatalf("ota unexpected: %d %s", resp.StatusCode, raw)
	}
	resp, raw = doJSON(t, http.MethodGet, ts.URL+"/api/export", nil, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), segment.PackSchema) {
		t.Fatalf("export unexpected: %d %s", resp.StatusCode, raw)
	}

	// 10. Downvote sponsor segment via POST /api/vote from 3 distinct IPs -> hidden
	for _, ip := range []string{"10.0.0.1", "10.0.0.2", "10.0.0.3"} {
		resp, raw = doJSON(t, http.MethodPost, ts.URL+"/api/vote", map[string]any{
			"videoId":   "bili:BV1ghost999",
			"segmentId": postOut.Segment.ID,
			"delta":     -1,
		}, map[string]string{"X-Forwarded-For": ip})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("POST /api/vote(%s) status=%d body=%s", ip, resp.StatusCode, raw)
		}
	}
	resp, raw = doJSON(t, http.MethodGet, ts.URL+"/api/segments?videoId=BV1ghost999", nil, nil)
	if resp.StatusCode != http.StatusOK || strings.Contains(string(raw), postOut.Segment.ID) {
		t.Fatalf("downvoted segment should be hidden: %s", raw)
	}

	// 11. Unknown route returns JSON 404
	resp, raw = doJSON(t, http.MethodGet, ts.URL+"/does-not-exist", nil, nil)
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(string(raw), `"Not found"`) {
		t.Fatalf("unknown route unexpected: %d %s", resp.StatusCode, raw)
	}
}

func TestSecurityHardening(t *testing.T) {
	// 1. Default TrustProxy ("none") ignores spoofed X-Forwarded-For headers!
	tsNoProxy, _ := setupTestServer(t, Config{
		RateLimitPerMin: 3,
		TrustProxy:      "none",
	})
	for i := 1; i <= 4; i++ {
		resp, _ := doJSON(t, http.MethodGet, tsNoProxy.URL+"/api/ready", nil, map[string]string{
			"X-Forwarded-For": fmt.Sprintf("203.0.113.%d", i),
		})
		if i <= 3 && resp.StatusCode != http.StatusOK {
			t.Fatalf("no-proxy request %d expected 200, got %d", i, resp.StatusCode)
		}
		if i == 4 {
			if resp.StatusCode != http.StatusTooManyRequests {
				t.Fatalf("spoofed XFF must NOT bypass rate limit; expected 429, got %d", resp.StatusCode)
			}
			if resp.Header.Get("Retry-After") == "" {
				t.Fatalf("expected Retry-After header on 429")
			}
		}
	}

	// 2. Tiered write/export/view limits, CIDR proxy trust, batch cap, bounded buckets, and admin moderation
	tsHard, _ := setupTestServer(t, Config{
		RateLimitPerMin:        500,
		WriteRateLimitPer15Min: 3,
		ViewRateLimitPer15Min:  2,
		ExportRateLimitPerMin:  2,
		MaxRateBuckets:         8,
		MaxSegmentsPerRequest:  2,
		TrustProxy:             "127.0.0.1/32,::1/128",
		AdminToken:             "super-secret-admin-token",
	})

	// Bounded buckets check under 30 distinct IPs
	for i := 1; i <= 30; i++ {
		resp, _ := doJSON(t, http.MethodGet, tsHard.URL+"/api/ready", nil, map[string]string{
			"X-Forwarded-For": fmt.Sprintf("198.51.100.%d", i),
		})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("unique IP %d failed: %d", i, resp.StatusCode)
		}
	}

	// Batch size cap (> 2 segments in one POST /api/skipSegments -> 400)
	resp, _ := doJSON(t, http.MethodPost, tsHard.URL+"/api/skipSegments", map[string]any{
		"videoID": "BV1batchCap",
		"segments": []map[string]any{
			{"segment": []float64{1, 5}, "category": "sponsor"},
			{"segment": []float64{10, 15}, "category": "intro"},
			{"segment": []float64{20, 25}, "category": "outro"},
		},
	}, map[string]string{"X-Forwarded-For": "10.1.0.1"})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for oversized segment batch, got %d", resp.StatusCode)
	}

	// Register a username on tsHard for write-limit, lock, and shadow-ban submission tests
	resp, rawReg := doJSON(t, http.MethodPost, tsHard.URL+"/api/setUsername?userID=hard-user&username=HardUser", nil, map[string]string{"X-Forwarded-For": "10.1.0.99"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("register hard-user failed: %d %s", resp.StatusCode, rawReg)
	}

	// Write rate limit (3 writes allowed; 4th -> 429 while GET still returns 200)
	for i := 1; i <= 4; i++ {
		resp, _ := doJSON(t, http.MethodPost, tsHard.URL+"/api/segments", map[string]any{
			"videoId":  "BV1writeLim",
			"userID":   "hard-user",
			"start":    float64(i * 10),
			"end":      float64(i*10 + 5),
			"category": "sponsor",
		}, map[string]string{"X-Forwarded-For": "10.1.0.2"})
		if i <= 3 && resp.StatusCode != http.StatusCreated {
			t.Fatalf("write %d expected 201, got %d", i, resp.StatusCode)
		}
		if i == 4 && resp.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("4th write expected 429, got %d", resp.StatusCode)
		}
	}
	if resp, _ := doJSON(t, http.MethodGet, tsHard.URL+"/api/segments?videoId=BV1writeLim", nil, map[string]string{"X-Forwarded-For": "10.1.0.2"}); resp.StatusCode != http.StatusOK {
		t.Fatalf("reads should remain 200 even after write quota exhausted, got %d", resp.StatusCode)
	}

	// Export rate limit (2 allowed, 3rd -> 429)
	for i := 1; i <= 3; i++ {
		resp, _ := doJSON(t, http.MethodGet, tsHard.URL+"/api/export?limit=5", nil, map[string]string{"X-Forwarded-For": "10.1.0.3"})
		if i <= 2 && resp.StatusCode != http.StatusOK {
			t.Fatalf("export %d expected 200, got %d", i, resp.StatusCode)
		}
		if i == 3 && resp.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("3rd export expected 429, got %d", resp.StatusCode)
		}
	}

	// View rate limit silently returns 200 even when exceeded
	for i := 1; i <= 4; i++ {
		resp, _ := doJSON(t, http.MethodPost, tsHard.URL+"/api/viewedVideoSponsorTime?UUID=fake", nil, map[string]string{"X-Forwarded-For": "10.1.0.4"})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("view ping %d expected silent 200, got %d", i, resp.StatusCode)
		}
	}

	// Admin endpoints require valid Bearer token
	resp, _ = doJSON(t, http.MethodPost, tsHard.URL+"/api/admin/shadowBan", map[string]any{"ip": "10.9.9.9"}, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("admin without token expected 401, got %d", resp.StatusCode)
	}
	resp, _ = doJSON(t, http.MethodPost, tsHard.URL+"/api/admin/shadowBan", map[string]any{"ip": "10.9.9.9"}, map[string]string{"Authorization": "Bearer wrong"})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("admin wrong token expected 403, got %d", resp.StatusCode)
	}

	// Create a segment, lock it via Admin API, and verify downvote returns 403
	resp, raw := doJSON(t, http.MethodPost, tsHard.URL+"/api/segments", map[string]any{
		"videoId": "BV1locked01", "userID": "hard-user", "start": 5, "end": 15, "category": "sponsor",
	}, map[string]string{"X-Forwarded-For": "10.1.0.20"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create segment for lock test: %d %s", resp.StatusCode, raw)
	}
	var created struct {
		Segment segment.Segment `json:"segment"`
	}
	_ = json.Unmarshal(raw, &created)

	resp, _ = doJSON(t, http.MethodPost, tsHard.URL+"/api/admin/lockSegment", map[string]any{
		"segmentId": created.Segment.ID,
		"locked":    true,
	}, map[string]string{"Authorization": "Bearer super-secret-admin-token"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("admin lockSegment expected 200, got %d", resp.StatusCode)
	}
	resp, _ = doJSON(t, http.MethodPost, tsHard.URL+"/api/vote", map[string]any{
		"videoId": "BV1locked01", "segmentId": created.Segment.ID, "delta": -1,
	}, map[string]string{"X-Forwarded-For": "10.1.0.21"})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("downvote on locked segment expected 403, got %d", resp.StatusCode)
	}

	// Shadow-ban IP via Admin API -> attacker still sees 201, but segment stays invisible to public
	resp, _ = doJSON(t, http.MethodPost, tsHard.URL+"/api/admin/shadowBan", map[string]any{
		"ip": "10.9.9.9", "reason": "vandal", "hideExisting": true,
	}, map[string]string{"Authorization": "Bearer super-secret-admin-token"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("admin shadowBan expected 200, got %d", resp.StatusCode)
	}
	resp, _ = doJSON(t, http.MethodPost, tsHard.URL+"/api/segments", map[string]any{
		"videoId": "BV1vandal01", "userID": "hard-user", "start": 1, "end": 9, "category": "sponsor",
	}, map[string]string{"X-Forwarded-For": "10.9.9.9"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("shadow-banned submit expected silent 201, got %d", resp.StatusCode)
	}
	resp, raw = doJSON(t, http.MethodGet, tsHard.URL+"/api/segments?videoId=BV1vandal01", nil, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"segments":[]`) {
		t.Fatalf("shadow-banned segment must be invisible to public: %s", raw)
	}

	// 3. Emergency Read-Only mode rejects writes with 503 while serving reads
	tsRO, _ := setupTestServer(t, Config{ReadOnly: true})
	resp, raw = doJSON(t, http.MethodGet, tsRO.URL+"/health", nil, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"readOnly":true`) {
		t.Fatalf("read-only /health unexpected: %d %s", resp.StatusCode, raw)
	}
	resp, _ = doJSON(t, http.MethodPost, tsRO.URL+"/api/segments", map[string]any{
		"videoId": "BV1ro01", "start": 1, "end": 5, "category": "sponsor",
	}, nil)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("read-only write expected 503, got %d", resp.StatusCode)
	}
}

func TestBodyLimitMalformedJSONAndGzip(t *testing.T) {
	ts, _ := setupTestServer(t, Config{
		RateLimitPerMin:        100,
		WriteRateLimitPer15Min: 100,
		MaxBodyBytes:           256,
		TrustProxy:             "x-forwarded-for",
	})

	// Malformed JSON -> 400
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/segments", strings.NewReader("{bad json"))
	req.Header.Set("X-Forwarded-For", "192.0.2.10")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("malformed json request: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for malformed JSON, got %d", resp.StatusCode)
	}

	// Oversized payload -> 413
	huge := `{"videoId":"BV1x","note":"` + strings.Repeat("a", 512) + `"}`
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/api/segments", strings.NewReader(huge))
	req.Header.Set("X-Forwarded-For", "192.0.2.11")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("oversized request: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for oversized body, got %d", resp.StatusCode)
	}

	// Gzip compression check with larger response (> 1024 bytes)
	tsBig, _ := setupTestServer(t, Config{
		RateLimitPerMin:        100,
		WriteRateLimitPer15Min: 100,
	})
	const gzipPubID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	resp, rawReg := doJSON(t, http.MethodPost, tsBig.URL+"/api/setUsername?userID=gzip-user&publicUserID="+gzipPubID+"&username=GzipUser", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("register gzip-user failed: %d %s", resp.StatusCode, rawReg)
	}
	// Spoofing gzip-user's publicUserID with an unregistered userID must still return 403 USERNAME_REQUIRED
	resp, rawSpoof := doJSON(t, http.MethodPost, tsBig.URL+"/api/skipSegments", map[string]any{
		"videoID":      "BV1gzipTest01",
		"userID":       "unregistered-spoofer",
		"publicUserID": gzipPubID,
		"segments":     []map[string]any{{"segment": []float64{1, 5}, "category": "intro", "actionType": "skip"}},
	}, nil)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(rawSpoof), "USERNAME_REQUIRED") {
		t.Fatalf("expected 403 USERNAME_REQUIRED for spoofed publicUserID, got %d %s", resp.StatusCode, rawSpoof)
	}
	for i := 0; i < 6; i++ {
		resp, rawSub := doJSON(t, http.MethodPost, tsBig.URL+"/api/segments", map[string]any{
			"videoId":  "BV1gzipTest01",
			"userID":   "gzip-user",
			"start":    float64(i * 20),
			"end":      float64(i*20 + 10),
			"category": "sponsor",
			"note":     strings.Repeat("x", 120),
		}, nil)
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("gzip setup POST /api/segments[%d] = %d %s", i, resp.StatusCode, rawSub)
		}
	}
	req, _ = http.NewRequest(http.MethodGet, tsBig.URL+"/api/export", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	client := &http.Client{Transport: &http.Transport{DisableCompression: true}}
	resp, err = client.Do(req)
	if err != nil {
		t.Fatalf("gzip request failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.Header.Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected gzip Content-Encoding, got %q", resp.Header.Get("Content-Encoding"))
	}
	gzr, err := gzip.NewReader(resp.Body)
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	defer gzr.Close()
	decoded, err := io.ReadAll(gzr)
	if err != nil || !strings.Contains(string(decoded), segment.PackSchema) {
		t.Fatalf("failed to decode gzip export payload: err=%v", err)
	}
}

func TestAdminAuditAndAntiSlopHTTPValidation(t *testing.T) {
	ts, _ := setupTestServer(t, Config{
		RateLimitPerMin:        500,
		WriteRateLimitPer15Min: 100,
		AdminToken:             "audit-secret-token",
		TrustProxy:             "x-forwarded-for",
	})

	// Unauthorized & invalid token on /api/admin/audit
	resp, _ := doJSON(t, http.MethodGet, ts.URL+"/api/admin/audit", nil, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without bearer token, got %d", resp.StatusCode)
	}
	resp, _ = doJSON(t, http.MethodGet, ts.URL+"/api/admin/audit", nil, map[string]string{"Authorization": "Bearer nope"})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for wrong token, got %d", resp.StatusCode)
	}

	// Register a user and test slop rejections
	resp, _ = doJSON(t, http.MethodPost, ts.URL+"/api/setUsername?userID=http-audit-user&username=AuditUser", nil, map[string]string{"X-Forwarded-For": "10.9.0.1"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("setUsername status=%d", resp.StatusCode)
	}
	for _, bad := range []map[string]any{
		{"videoId": "slop-id", "userID": "http-audit-user", "start": 10, "end": 20, "category": "sponsor"},
		{"videoId": "BV1audit0001", "cid": "bad-cid", "userID": "http-audit-user", "start": 10, "end": 20, "category": "sponsor"},
		{"videoId": "BV1audit0001", "userID": "http-audit-user", "start": 90000, "end": 90010, "category": "sponsor"},
		{"videoId": "BV1audit0001", "userID": "http-audit-user", "start": 10, "end": 30000, "category": "sponsor"},
		{"videoId": "BV1audit0001", "userID": "http-audit-user", "start": 0, "end": 50, "category": "sponsor", "actionType": "full"},
	} {
		resp, _ = doJSON(t, http.MethodPost, ts.URL+"/api/segments", bad, map[string]string{"X-Forwarded-For": "10.9.0.1"})
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("expected 400 for bad payload %+v, got %d", bad, resp.StatusCode)
		}
	}

	// Submit one valid segment
	resp, raw := doJSON(t, http.MethodPost, ts.URL+"/api/segments", map[string]any{
		"videoId":  "BV1audit0001",
		"cid":      "12345678",
		"userID":   "http-audit-user",
		"start":    15,
		"end":      45,
		"category": "sponsor",
	}, map[string]string{"X-Forwarded-For": "10.9.0.1"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 for valid segment, got %d %s", resp.StatusCode, raw)
	}
	var out struct {
		Segment segment.Segment `json:"segment"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal segment: %v", err)
	}

	// Invalid voteOnSponsorTime type=99 rejected with 400
	resp, _ = doJSON(t, http.MethodPost, ts.URL+"/api/voteOnSponsorTime?UUID="+out.Segment.UUID+"&type=99", nil, map[string]string{"X-Forwarded-For": "10.9.0.2"})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid voteType=99, got %d", resp.StatusCode)
	}

	// Authenticated /api/admin/audit returns counts, activeUsers, and recentSegments
	resp, raw = doJSON(t, http.MethodGet, ts.URL+"/api/admin/audit?limit=10", nil, map[string]string{"Authorization": "Bearer audit-secret-token"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on /api/admin/audit, got %d %s", resp.StatusCode, raw)
	}
	var report store.AuditReport
	if err := json.Unmarshal(raw, &report); err != nil {
		t.Fatalf("unmarshal audit report: %v", err)
	}
	if !report.OK || report.Counts.TotalSegments != 1 || len(report.ActiveUsers) != 1 || report.ActiveUsers[0].Username != "AuditUser" {
		t.Fatalf("unexpected audit report: %+v", report)
	}
}

