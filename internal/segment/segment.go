package segment

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"time"
)

const (
	// PackSchema identifies the portable LaughingGhost JSON mirror format.
	PackSchema = "laughing-ghost-segments/v1"
	// ShardsSchema identifies the 256-shard Cloudflare edge asset manifest format.
	ShardsSchema = "laughing-ghost-shards/v1"
	// MaxVideoIDLen caps accepted video identifier length.
	MaxVideoIDLen = 128
	// MaxCIDLen caps accepted Bilibili CID length.
	MaxCIDLen = 20
	// MaxNoteRunes caps segment note/description length.
	MaxNoteRunes = 160
	// MaxTimestampSeconds caps segment start/end timestamps at 24 hours.
	MaxTimestampSeconds = 86400.0
	// MaxSegmentDurationSeconds caps a single skip/mute segment length at 6 hours.
	MaxSegmentDurationSeconds = 21600.0
	// DurationToleranceSeconds allows minor player duration rounding drift.
	DurationToleranceSeconds = 5.0
)

var (
	ErrInvalidVideoID       = errors.New("invalid videoId")
	ErrInvalidCID           = errors.New("invalid cid")
	ErrInvalidCategory      = errors.New("invalid category")
	ErrInvalidActionType    = errors.New("invalid actionType")
	ErrInvalidTimeRange     = errors.New("invalid start/end range")
	ErrSegmentTooShort      = errors.New("segment must be at least 0.5s long")
	ErrSegmentTooLong       = errors.New("segment duration exceeds maximum allowed length")
	ErrInvalidVideoDuration = errors.New("invalid videoDuration")
	ErrExceedsVideoDuration = errors.New("segment exceeds videoDuration")
)

var validCategories = map[string]struct{}{
	"sponsor":          {},
	"selfpromo":        {},
	"intro":            {},
	"outro":            {},
	"interaction":      {},
	"poi_highlight":    {},
	"padding":          {},
	"exclusive_access": {},
	"filler":           {},
	"preview":          {},
	"music_offtopic":   {},
	"jumpscare":        {},
}

var categoryAliases = map[string]string{
	"highlight": "poi_highlight",
}

var validActionTypes = map[string]struct{}{
	"skip": {},
	"full": {},
	"poi":  {},
	"mute": {},
}

var (
	reBiliPart         = regexp.MustCompile(`^(bili:BV[0-9A-Za-z]+):p\d+$`)
	rePrefixedID       = regexp.MustCompile(`^(bili|yt|web):`)
	reBareBV           = regexp.MustCompile(`^(?i)BV[0-9A-Za-z]+$`)
	reValidCanonicalID = regexp.MustCompile(`^(?:bili:(?:BV[0-9A-Za-z]{7,16}|(?:ep|ss|av)\d{1,12})|yt:[0-9A-Za-z_-]{11})$`)
	reValidCID         = regexp.MustCompile(`^\d{1,20}$`)
	reHashPrefix       = regexp.MustCompile(`^[0-9a-f]{4,8}$`)
)

// Segment represents a normalized video segment using dual-protocol wire fields
// compatible with both BilibiliSponsorBlock v0.18 and LaughingGhost REST v1.
type Segment struct {
	UUID          string     `json:"UUID"`
	ID            string     `json:"id"`
	VideoID       string     `json:"videoId"`
	RawVideoID    string     `json:"rawVideoId"`
	Range         [2]float64 `json:"segment"`
	Start         float64    `json:"start"`
	End           float64    `json:"end"`
	Category      string     `json:"category"`
	ActionType    string     `json:"actionType"`
	CID           string     `json:"cid"`
	Votes         int        `json:"votes"`
	Locked        int        `json:"locked"`
	VideoDuration float64    `json:"videoDuration"`
	Description   string     `json:"description"`
	Source        string     `json:"source"`
	Note          string     `json:"note"`
	UpdatedAt     int64      `json:"updatedAt"`
}

// SyncWireFields guarantees dual-protocol aliases (UUID/id, segment/[start,end], description/note) stay consistent.
func (s *Segment) SyncWireFields() {
	if s.ID == "" && s.UUID != "" {
		s.ID = s.UUID
	}
	s.UUID = s.ID
	if s.RawVideoID == "" && s.VideoID != "" {
		s.RawVideoID = ToRawVideoID(s.VideoID)
	}
	s.Range = [2]float64{s.Start, s.End}
	if s.Note == "" && s.Description != "" {
		s.Note = s.Description
	}
	s.Description = s.Note
	if s.ActionType == "" {
		if s.Category == "poi_highlight" {
			s.ActionType = "poi"
		} else {
			s.ActionType = "skip"
		}
	}
	if s.Source == "" {
		s.Source = "go-node"
	}
}

// Input captures raw user-submitted segment fields before validation and normalization.
type Input struct {
	ID            string
	VideoID       string
	CID           string
	Start         float64
	End           *float64
	Category      string
	ActionType    string
	Votes         int
	Locked        int
	VideoDuration float64
	Source        string
	Note          string
	UpdatedAt     int64
}

// VideoBucket groups segments under a single video for k-anonymity hash-prefix queries.
type VideoBucket struct {
	VideoID          string    `json:"videoID"`
	CanonicalVideoID string    `json:"videoId"`
	Hash             string    `json:"hash"`
	Segments         []Segment `json:"segments"`
}

// ExportPack represents a portable laughing-ghost-segments/v1 JSON mirror snapshot.
type ExportPack struct {
	Schema     string               `json:"schema"`
	ExportedAt string               `json:"exportedAt"`
	Videos     map[string][]Segment `json:"videos"`
}

// ResolveCategory validates and canonicalizes a segment category (handling known aliases).
func ResolveCategory(cat string) (string, bool) {
	trimmed := strings.TrimSpace(cat)
	if alias, ok := categoryAliases[trimmed]; ok {
		trimmed = alias
	}
	_, ok := validCategories[trimmed]
	return trimmed, ok
}

// IsValidActionType checks whether act is one of skip, full, poi, or mute.
func IsValidActionType(act string) bool {
	_, ok := validActionTypes[act]
	return ok
}

// StripBiliPart removes a trailing ":p<N>" multi-part suffix from canonical Bilibili BV IDs.
func StripBiliPart(videoID string) string {
	return reBiliPart.ReplaceAllString(videoID, "$1")
}

// ToCanonicalVideoID converts bare BV IDs and prefixed IDs into canonical form (e.g. "bili:BV...").
func ToCanonicalVideoID(input string) string {
	trimmed := strings.TrimSpace(input)
	if trimmed == "" {
		return ""
	}
	if rePrefixedID.MatchString(trimmed) {
		return StripBiliPart(trimmed)
	}
	if reBareBV.MatchString(trimmed) {
		return "bili:BV" + trimmed[2:]
	}
	return trimmed
}

// ToRawVideoID strips canonical platform prefixes ("bili:", "yt:") and multi-part suffixes.
func ToRawVideoID(canonical string) string {
	base := StripBiliPart(strings.TrimSpace(canonical))
	if strings.HasPrefix(base, "bili:") {
		return base[len("bili:"):]
	}
	if strings.HasPrefix(base, "yt:") {
		return base[len("yt:"):]
	}
	return base
}

// SHA256Hex returns the lowercase hexadecimal SHA-256 digest of s.
func SHA256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// HashPrefix returns the first 4 lowercase hex characters of SHA-256(rawVideoID).
func HashPrefix(rawVideoID string) string {
	return SHA256Hex(rawVideoID)[:4]
}

// NormalizeHashPrefix validates a 4-to-8 hex character k-anonymity lookup prefix.
func NormalizeHashPrefix(prefix string) (string, bool) {
	clean := strings.ToLower(strings.TrimSpace(prefix))
	if !reHashPrefix.MatchString(clean) {
		return "", false
	}
	return clean, true
}

// MakeID produces a deterministic identifier matching extension/shared/core.js makeSegmentId.
func MakeID(canonicalVideoID string, start, end float64, category, actionType string) string {
	s := int64(math.Round(start * 10))
	e := int64(math.Round(end * 10))
	if actionType == "" {
		actionType = "skip"
	}
	return fmt.Sprintf("%s|%s|%s|%d-%d", canonicalVideoID, category, actionType, s, e)
}

// IsValidCanonicalVideoID checks whether canonical matches an allowed Bilibili or YouTube video ID.
func IsValidCanonicalVideoID(canonical string) bool {
	return reValidCanonicalID.MatchString(canonical)
}

// IsValidCID checks whether cid is empty or strictly 1-20 ASCII digits.
func IsValidCID(cid string) bool {
	return cid == "" || reValidCID.MatchString(cid)
}

// SanitizeText strips ASCII control characters, trims whitespace, and caps length at maxRunes.
func SanitizeText(s string, maxRunes int) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
	}
	return TruncateRunes(strings.TrimSpace(b.String()), maxRunes)
}

// TruncateRunes trims s to at most maxRunes Unicode code points.
func TruncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	count := 0
	for idx := range s {
		if count == maxRunes {
			return s[:idx]
		}
		count++
	}
	return s
}

func roundTo(val float64, places float64) float64 {
	factor := math.Pow(10, places)
	return math.Round(val*factor) / factor
}

// Normalize validates and normalizes raw segment input into a wire-ready Segment.
func Normalize(in Input, fallbackVideoID string) (Segment, error) {
	rawVidInput := strings.TrimSpace(in.VideoID)
	if rawVidInput == "" {
		rawVidInput = strings.TrimSpace(fallbackVideoID)
	}
	canonical := ToCanonicalVideoID(rawVidInput)
	if canonical == "" || len(canonical) > MaxVideoIDLen || !IsValidCanonicalVideoID(canonical) {
		return Segment{}, ErrInvalidVideoID
	}

	cleanCID := strings.TrimSpace(in.CID)
	if !IsValidCID(cleanCID) {
		return Segment{}, ErrInvalidCID
	}

	cat, ok := ResolveCategory(in.Category)
	if !ok {
		return Segment{}, ErrInvalidCategory
	}

	act := strings.TrimSpace(in.ActionType)
	if act == "" {
		if cat == "poi_highlight" {
			act = "poi"
		} else {
			act = "skip"
		}
	} else if !IsValidActionType(act) {
		return Segment{}, ErrInvalidActionType
	}

	start := in.Start
	end := start
	if in.End != nil {
		end = *in.End
	}
	if math.IsNaN(start) || math.IsInf(start, 0) || math.IsNaN(end) || math.IsInf(end, 0) ||
		start < 0 || end < start || start > MaxTimestampSeconds || end > MaxTimestampSeconds {
		return Segment{}, ErrInvalidTimeRange
	}
	if act == "full" && (start != 0 || end != 0) {
		return Segment{}, ErrInvalidTimeRange
	}
	if act == "skip" || act == "mute" {
		span := end - start
		if span < 0.5 {
			return Segment{}, ErrSegmentTooShort
		}
		if span > MaxSegmentDurationSeconds {
			return Segment{}, ErrSegmentTooLong
		}
	}

	rStart := roundTo(start, 2)
	rEnd := roundTo(end, 2)
	rawVid := ToRawVideoID(canonical)

	dur := in.VideoDuration
	if math.IsNaN(dur) || math.IsInf(dur, 0) || dur < 0 || dur > MaxTimestampSeconds {
		return Segment{}, ErrInvalidVideoDuration
	}
	dur = roundTo(dur, 3)
	if dur > 0 && rEnd > dur+DurationToleranceSeconds {
		return Segment{}, ErrExceedsVideoDuration
	}

	id := strings.TrimSpace(in.ID)
	if id == "" {
		id = MakeID(canonical, rStart, rEnd, cat, act)
	}

	source := strings.TrimSpace(in.Source)
	if source == "" {
		source = "go-node"
	}

	updatedAt := in.UpdatedAt
	if updatedAt <= 0 {
		updatedAt = time.Now().UnixMilli()
	}

	cleanNote := SanitizeText(in.Note, MaxNoteRunes)
	seg := Segment{
		UUID:          id,
		ID:            id,
		VideoID:       canonical,
		RawVideoID:    rawVid,
		Range:         [2]float64{rStart, rEnd},
		Start:         rStart,
		End:           rEnd,
		Category:      cat,
		ActionType:    act,
		CID:           cleanCID,
		Votes:         in.Votes,
		Locked:        in.Locked,
		VideoDuration: dur,
		Description:   cleanNote,
		Source:        source,
		Note:          cleanNote,
		UpdatedAt:     updatedAt,
	}
	return seg, nil
}

// MergeSegments deduplicates, filters downvoted non-local entries, sorts, and merges
// overlapping skip/mute segments of the same category, matching extension/shared/core.js.
func MergeSegments(lists [][]Segment) []Segment {
	byID := make(map[string]Segment)
	for _, list := range lists {
		for _, seg := range list {
			seg.SyncWireFields()
			if seg.Source != "local" && seg.Votes <= -2 {
				continue
			}
			existing, ok := byID[seg.ID]
			if !ok || seg.Source == "local" || seg.Votes > existing.Votes {
				byID[seg.ID] = seg
			}
		}
	}

	if len(byID) == 0 {
		return []Segment{}
	}

	sorted := make([]Segment, 0, len(byID))
	for _, seg := range byID {
		sorted = append(sorted, seg)
	}
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].Start != sorted[j].Start {
			return sorted[i].Start < sorted[j].Start
		}
		if sorted[i].Votes != sorted[j].Votes {
			return sorted[i].Votes > sorted[j].Votes
		}
		return sorted[i].ID < sorted[j].ID
	})

	merged := make([]Segment, 0, len(sorted))
	for _, seg := range sorted {
		if len(merged) > 0 {
			prev := &merged[len(merged)-1]
			if prev.Category == seg.Category &&
				prev.ActionType == seg.ActionType &&
				(seg.ActionType == "skip" || seg.ActionType == "mute") &&
				seg.Start <= prev.End-0.25 {
				if prev.Source == "local" && seg.Source != "local" {
					continue
				}
				if seg.Source == "local" && prev.Source != "local" {
					merged[len(merged)-1] = seg
				} else if seg.Votes > prev.Votes {
					merged[len(merged)-1] = seg
				} else if seg.End > prev.End {
					prev.End = seg.End
					prev.Range[1] = seg.End
				}
				continue
			}
		}
		merged = append(merged, seg)
	}
	return merged
}
