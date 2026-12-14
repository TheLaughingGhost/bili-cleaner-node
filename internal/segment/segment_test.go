package segment

import (
	"errors"
	"math"
	"testing"
)

func floatPtr(v float64) *float64 { return &v }

func TestVideoIDConversions(t *testing.T) {
	cases := []struct {
		in        string
		canonical string
		raw       string
	}{
		{"BV19PBwYaEoB", "bili:BV19PBwYaEoB", "BV19PBwYaEoB"},
		{"bv19PBwYaEoB", "bili:BV19PBwYaEoB", "BV19PBwYaEoB"},
		{"bili:BV19PBwYaEoB:p3", "bili:BV19PBwYaEoB", "BV19PBwYaEoB"},
		{"bili:ep123456", "bili:ep123456", "ep123456"},
		{"yt:dQw4w9WgXcQ", "yt:dQw4w9WgXcQ", "dQw4w9WgXcQ"},
		{"web:example.org/watch/1", "web:example.org/watch/1", "web:example.org/watch/1"},
		{"  ", "", ""},
	}
	for _, tc := range cases {
		gotCan := ToCanonicalVideoID(tc.in)
		if gotCan != tc.canonical {
			t.Errorf("ToCanonicalVideoID(%q) = %q, want %q", tc.in, gotCan, tc.canonical)
		}
		gotRaw := ToRawVideoID(gotCan)
		if gotRaw != tc.raw {
			t.Errorf("ToRawVideoID(%q) = %q, want %q", gotCan, gotRaw, tc.raw)
		}
	}
}

func TestHashPrefix(t *testing.T) {
	// Real archive video BV19PBwYaEoB must hash to prefix "492e"
	if got := HashPrefix("BV19PBwYaEoB"); got != "492e" {
		t.Fatalf("HashPrefix(BV19PBwYaEoB) = %q, want 492e", got)
	}
	if p, ok := NormalizeHashPrefix("  492E  "); !ok || p != "492e" {
		t.Fatalf("NormalizeHashPrefix failed: got %q, %v", p, ok)
	}
	for _, bad := range []string{"", "492", "zzzz", "0123456789"} {
		if _, ok := NormalizeHashPrefix(bad); ok {
			t.Errorf("expected invalid prefix for %q", bad)
		}
	}
}

func TestNormalizeValidation(t *testing.T) {
	seg, err := Normalize(Input{
		VideoID:  "BV1ghost999",
		Start:    12.345,
		End:      floatPtr(45.678),
		Category: "sponsor",
		Note:     "mid-roll",
	}, "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if seg.VideoID != "bili:BV1ghost999" || seg.RawVideoID != "BV1ghost999" {
		t.Fatalf("unexpected video ids: %+v", seg)
	}
	if seg.Start != 12.35 || seg.End != 45.68 {
		t.Fatalf("expected rounded bounds 12.35..45.68, got %v..%v", seg.Start, seg.End)
	}
	if seg.Range != [2]float64{12.35, 45.68} {
		t.Fatalf("expected wire range synced, got %v", seg.Range)
	}
	if seg.ID != "bili:BV1ghost999|sponsor|skip|124-457" || seg.UUID != seg.ID {
		t.Fatalf("unexpected deterministic id: %q", seg.ID)
	}

	// Category alias highlight -> poi_highlight with default actionType=poi and equal start/end allowed
	poi, err := Normalize(Input{
		VideoID:  "bili:BV1ghost999",
		Start:    60,
		Category: "highlight",
	}, "")
	if err != nil {
		t.Fatalf("expected highlight alias to succeed, got %v", err)
	}
	if poi.Category != "poi_highlight" || poi.ActionType != "poi" || poi.Start != 60 || poi.End != 60 {
		t.Fatalf("unexpected poi segment: %+v", poi)
	}

	// Full-video label allows start == end == 0
	full, err := Normalize(Input{
		VideoID:    "bili:BV1ghost999",
		Start:      0,
		End:        floatPtr(0),
		Category:   "exclusive_access",
		ActionType: "full",
	}, "")
	if err != nil {
		t.Fatalf("expected full label to succeed, got %v", err)
	}
	if full.ActionType != "full" {
		t.Fatalf("expected actionType full, got %q", full.ActionType)
	}

	// Error cases
	for _, badVid := range []string{"", "BV1x", "not-a-video", "web:spam.example/x", "bili:BV1 bad id"} {
		if _, err := Normalize(Input{VideoID: badVid, Start: 1, End: floatPtr(5), Category: "sponsor"}, ""); !errors.Is(err, ErrInvalidVideoID) {
			t.Errorf("expected ErrInvalidVideoID for %q, got %v", badVid, err)
		}
	}
	if _, err := Normalize(Input{VideoID: "BV1test00001", CID: "abc", Start: 1, End: floatPtr(5), Category: "sponsor"}, ""); !errors.Is(err, ErrInvalidCID) {
		t.Errorf("expected ErrInvalidCID, got %v", err)
	}
	if _, err := Normalize(Input{VideoID: "BV1test00001", Start: 1, End: floatPtr(5), Category: "nope"}, ""); !errors.Is(err, ErrInvalidCategory) {
		t.Errorf("expected ErrInvalidCategory, got %v", err)
	}
	if _, err := Normalize(Input{VideoID: "BV1test00001", Start: 1, End: floatPtr(5), Category: "sponsor", ActionType: "slop"}, ""); !errors.Is(err, ErrInvalidActionType) {
		t.Errorf("expected ErrInvalidActionType, got %v", err)
	}
	if _, err := Normalize(Input{VideoID: "BV1test00001", Start: 10, End: floatPtr(10.2), Category: "sponsor"}, ""); !errors.Is(err, ErrSegmentTooShort) {
		t.Errorf("expected ErrSegmentTooShort, got %v", err)
	}
	if _, err := Normalize(Input{VideoID: "BV1test00001", Start: 10, End: floatPtr(30000), Category: "sponsor"}, ""); !errors.Is(err, ErrSegmentTooLong) {
		t.Errorf("expected ErrSegmentTooLong, got %v", err)
	}
	if _, err := Normalize(Input{VideoID: "BV1test00001", Start: 90000, End: floatPtr(90010), Category: "sponsor"}, ""); !errors.Is(err, ErrInvalidTimeRange) {
		t.Errorf("expected ErrInvalidTimeRange for >24h timestamp, got %v", err)
	}
	if _, err := Normalize(Input{VideoID: "BV1test00001", Start: 0, End: floatPtr(60), Category: "sponsor", ActionType: "full"}, ""); !errors.Is(err, ErrInvalidTimeRange) {
		t.Errorf("expected ErrInvalidTimeRange for non-zero full label, got %v", err)
	}
	if _, err := Normalize(Input{VideoID: "BV1test00001", Start: 20, End: floatPtr(10), Category: "sponsor"}, ""); !errors.Is(err, ErrInvalidTimeRange) {
		t.Errorf("expected ErrInvalidTimeRange, got %v", err)
	}
	if _, err := Normalize(Input{VideoID: "BV1test00001", Start: math.NaN(), End: floatPtr(10), Category: "sponsor"}, ""); !errors.Is(err, ErrInvalidTimeRange) {
		t.Errorf("expected ErrInvalidTimeRange for NaN, got %v", err)
	}
	if _, err := Normalize(Input{VideoID: "BV1test00001", Start: 10, End: floatPtr(120), VideoDuration: 100, Category: "sponsor"}, ""); !errors.Is(err, ErrExceedsVideoDuration) {
		t.Errorf("expected ErrExceedsVideoDuration, got %v", err)
	}
	if _, err := Normalize(Input{VideoID: "BV1test00001", Start: 10, End: floatPtr(20), VideoDuration: 90000, Category: "sponsor"}, ""); !errors.Is(err, ErrInvalidVideoDuration) {
		t.Errorf("expected ErrInvalidVideoDuration, got %v", err)
	}
	sanitized, err := Normalize(Input{VideoID: "BV1test00001", CID: "98765", Start: 10, End: floatPtr(20), Category: "sponsor", Note: "hi\x00\x07\nthere "}, "")
	if err != nil || sanitized.Note != "hithere" || sanitized.CID != "98765" {
		t.Errorf("expected sanitized note and numeric cid, got seg=%+v err=%v", sanitized, err)
	}
}

func TestMergeSegments(t *testing.T) {
	local := []Segment{
		{ID: "loc1", VideoID: "bili:BV1test", Start: 10, End: 30, Category: "sponsor", ActionType: "skip", Source: "local", Votes: 0},
	}
	remote := []Segment{
		{ID: "rem1", VideoID: "bili:BV1test", Start: 12, End: 32, Category: "sponsor", ActionType: "skip", Source: "go-node", Votes: 5},
		{ID: "rem2", VideoID: "bili:BV1test", Start: 50, End: 75, Category: "intro", ActionType: "skip", Source: "go-node", Votes: 2},
		{ID: "rem3", VideoID: "bili:BV1test", Start: 70, End: 82, Category: "intro", ActionType: "skip", Source: "go-node", Votes: 1},
		{ID: "rem4", VideoID: "bili:BV1test", Start: 90, End: 110, Category: "sponsor", ActionType: "skip", Source: "go-node", Votes: -3},
	}

	merged := MergeSegments([][]Segment{local, remote})
	if len(merged) != 2 {
		t.Fatalf("expected 2 merged segments, got %d: %+v", len(merged), merged)
	}
	if merged[0].Source != "local" || merged[0].Start != 10 || merged[0].End != 30 {
		t.Errorf("expected local segment preserved, got %+v", merged[0])
	}
	if merged[1].Category != "intro" || merged[1].Start != 50 || merged[1].End != 82 {
		t.Errorf("expected overlapping intro segments merged to 50..82, got %+v", merged[1])
	}
}
