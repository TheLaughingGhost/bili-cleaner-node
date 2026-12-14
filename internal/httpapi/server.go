package httpapi

import (
	"compress/gzip"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/TheLaughingGhost/bili-cleaner-node/internal/segment"
	"github.com/TheLaughingGhost/bili-cleaner-node/internal/store"
)

const (
	DefaultVersion             = "1.0.0"
	DefaultNodeName            = "bili-cleaner-go-node"
	DefaultMaxBodyBytes        = 64 * 1024
	DefaultRateLimitPerMin     = 240
	DefaultWriteRateLimit15Min = 20
	DefaultViewRateLimit15Min  = 20
	DefaultExportRateLimitMin  = 5
	DefaultMaxSegmentsPerReq   = 10
)

type proxyTrustMode int

const (
	proxyTrustNone proxyTrustMode = iota
	proxyTrustCloudflare
	proxyTrustXFF
	proxyTrustXRealIP
	proxyTrustCIDRs
)

// Config configures the Go HTTP backend server and its anti-abuse policies.
// For rate limits, 0 uses the secure default and any negative value disables that limiter.
type Config struct {
	NodeName               string
	Version                string
	RateLimitPerMin        int
	WriteRateLimitPer15Min int
	ViewRateLimitPer15Min  int
	ExportRateLimitPerMin  int
	MaxRateBuckets         int
	MaxSegmentsPerRequest  int
	MaxBodyBytes           int64
	TrustProxy             string
	ReadOnly               bool
	AdminToken             string
	StaticDir              string
	Logger                 *slog.Logger
}

// Server serves both LaughingGhost REST v1 and BilibiliSponsorBlock v0.18 wire APIs.
type Server struct {
	store                 *store.SQLiteStore
	nodeName              string
	version               string
	maxBodyBytes          int64
	maxSegmentsPerRequest int
	readOnly              bool
	adminToken            string
	staticDir             string
	logger                *slog.Logger

	proxyMode    proxyTrustMode
	proxyLabel   string
	trustedCIDRs []netip.Prefix

	readLimiter   *rateLimiter
	writeLimiter  *rateLimiter
	viewLimiter   *rateLimiter
	exportLimiter *rateLimiter
	inflight      *inflightLock

	startedAt time.Time
	mux       *http.ServeMux
}

// New constructs a configured HTTP API Server backed by st.
func New(st *store.SQLiteStore, cfg Config) *Server {
	if strings.TrimSpace(cfg.NodeName) == "" {
		cfg.NodeName = DefaultNodeName
	}
	if strings.TrimSpace(cfg.Version) == "" {
		cfg.Version = DefaultVersion
	}
	if cfg.MaxBodyBytes <= 0 {
		cfg.MaxBodyBytes = DefaultMaxBodyBytes
	}
	if cfg.MaxSegmentsPerRequest <= 0 {
		cfg.MaxSegmentsPerRequest = DefaultMaxSegmentsPerReq
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}

	readLim := resolveLimit(cfg.RateLimitPerMin, DefaultRateLimitPerMin)
	writeLim := resolveLimit(cfg.WriteRateLimitPer15Min, DefaultWriteRateLimit15Min)
	viewLim := resolveLimit(cfg.ViewRateLimitPer15Min, DefaultViewRateLimit15Min)
	exportLim := resolveLimit(cfg.ExportRateLimitPerMin, DefaultExportRateLimitMin)

	pMode, pLabel, cidrs := parseTrustProxy(cfg.TrustProxy)

	s := &Server{
		store:                 st,
		nodeName:              cfg.NodeName,
		version:               cfg.Version,
		maxBodyBytes:          cfg.MaxBodyBytes,
		maxSegmentsPerRequest: cfg.MaxSegmentsPerRequest,
		readOnly:              cfg.ReadOnly,
		adminToken:            strings.TrimSpace(cfg.AdminToken),
		staticDir:             cfg.StaticDir,
		logger:                cfg.Logger,
		proxyMode:             pMode,
		proxyLabel:            pLabel,
		trustedCIDRs:          cidrs,
		readLimiter:           newRateLimiter(readLim, time.Minute, cfg.MaxRateBuckets),
		writeLimiter:          newRateLimiter(writeLim, 15*time.Minute, cfg.MaxRateBuckets),
		viewLimiter:           newRateLimiter(viewLim, 15*time.Minute, cfg.MaxRateBuckets),
		exportLimiter:         newRateLimiter(exportLim, time.Minute, cfg.MaxRateBuckets),
		inflight:              newInflightLock(),
		startedAt:             time.Now(),
		mux:                   http.NewServeMux(),
	}
	s.registerRoutes()
	return s
}

func resolveLimit(configured, defaultVal int) int {
	if configured < 0 {
		return 0
	}
	if configured == 0 {
		return defaultVal
	}
	return configured
}

func parseTrustProxy(raw string) (proxyTrustMode, string, []netip.Prefix) {
	v := strings.TrimSpace(raw)
	switch strings.ToLower(v) {
	case "", "none", "false", "off":
		return proxyTrustNone, "none", nil
	case "cloudflare", "cf", "cf-connecting-ip":
		return proxyTrustCloudflare, "cloudflare", nil
	case "xff", "x-forwarded-for", "true":
		return proxyTrustXFF, "x-forwarded-for", nil
	case "x-real-ip", "real-ip":
		return proxyTrustXRealIP, "x-real-ip", nil
	}

	var prefixes []netip.Prefix
	for _, token := range strings.Split(v, ",") {
		part := strings.TrimSpace(token)
		if part == "" {
			continue
		}
		if pfx, err := netip.ParsePrefix(part); err == nil {
			prefixes = append(prefixes, pfx)
			continue
		}
		if addr, err := netip.ParseAddr(part); err == nil {
			prefixes = append(prefixes, netip.PrefixFrom(addr, addr.BitLen()))
		}
	}
	if len(prefixes) > 0 {
		return proxyTrustCIDRs, "cidr-allowlist", prefixes
	}
	return proxyTrustNone, "none", nil
}

// Close releases background resources (such as rate-limiter cleanup goroutines).
func (s *Server) Close() {
	s.readLimiter.Close()
	s.writeLimiter.Close()
	s.viewLimiter.Close()
	s.exportLimiter.Close()
}

func (s *Server) registerRoutes() {
	// Static / landing / privacy
	s.mux.HandleFunc("GET /{$}", s.handleIndex)
	s.mux.HandleFunc("GET /privacy", s.handlePrivacy)
	s.mux.HandleFunc("GET /privacy.html", s.handlePrivacy)

	// Operational endpoints
	s.mux.HandleFunc("GET /health", s.handleHealth)
	s.mux.HandleFunc("GET /api/ready", s.handleReady)

	// LaughingGhost REST v1 endpoints
	s.mux.HandleFunc("GET /api/segments", s.handleGetSegments)
	s.mux.HandleFunc("POST /api/segments", s.handlePostSegment)
	s.mux.HandleFunc("POST /api/vote", s.handlePostVote)
	s.mux.HandleFunc("GET /api/export", s.handleExport)

	// Native BilibiliSponsorBlock v0.18 wire protocol endpoints
	s.mux.HandleFunc("GET /api/skipSegments/{prefix}", s.handleSkipSegmentsByPrefix)
	s.mux.HandleFunc("GET /api/videoLabels/{prefix}", s.handleVideoLabelsByPrefix)
	s.mux.HandleFunc("POST /api/skipSegments", s.handlePostSkipSegments)
	s.mux.HandleFunc("POST /api/voteOnSponsorTime", s.handleVoteOnSponsorTime)
	s.mux.HandleFunc("POST /api/viewedVideoSponsorTime", s.handleViewedVideoSponsorTime)
	s.mux.HandleFunc("GET /api/userInfo", s.handleUserInfo)
	s.mux.HandleFunc("GET /api/getUsername", s.handleGetUsername)
	s.mux.HandleFunc("POST /api/setUsername", s.handleSetUsername)
	s.mux.HandleFunc("GET /api/communityStats", s.handleCommunityStats)
	s.mux.HandleFunc("GET /api/ota", s.handleOTA)

	// Operator moderation endpoints (only active when AdminToken is configured)
	s.mux.HandleFunc("POST /api/admin/shadowBan", s.handleAdminShadowBan)
	s.mux.HandleFunc("POST /api/admin/unban", s.handleAdminUnban)
	s.mux.HandleFunc("POST /api/admin/lockSegment", s.handleAdminLockSegment)
	s.mux.HandleFunc("GET /api/admin/audit", s.handleAdminAudit)

	// Fallback JSON 404
	s.mux.HandleFunc("/", s.handleNotFound)
}

// ServeHTTP applies CORS, general per-IP rate limiting, panic recovery, and request routing.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	setCORSHeaders(w)
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	defer func() {
		if rec := recover(); rec != nil {
			s.logger.Error("http handler panic", "panic", rec, "path", r.URL.Path)
			writeJSON(w, r, http.StatusInternalServerError, map[string]string{"error": "Internal server error"}, "no-store")
		}
	}()

	ip := s.extractClientIP(r)
	if ok, retryAfter := s.readLimiter.Allow(ip); !ok {
		writeRateLimitError(w, r, retryAfter, "Rate limit exceeded")
		return
	}

	s.mux.ServeHTTP(w, r)
}

func setCORSHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
	h.Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-Client-Name, X-Client-Version")
}

func writeRateLimitError(w http.ResponseWriter, r *http.Request, retryAfter time.Duration, msg string) {
	secs := int(retryAfter.Seconds())
	if secs < 1 {
		secs = 1
	}
	w.Header().Set("Retry-After", strconv.Itoa(secs))
	writeJSON(w, r, http.StatusTooManyRequests, map[string]string{"error": msg}, "no-store")
}

func parseRemoteAddr(remoteAddr string) string {
	host, _, err := net.SplitHostPort(strings.TrimSpace(remoteAddr))
	if err == nil && host != "" {
		return host
	}
	if clean := strings.TrimSpace(remoteAddr); clean != "" {
		return clean
	}
	return "127.0.0.1"
}

func parseValidIP(candidate string) (string, bool) {
	addr, err := netip.ParseAddr(strings.TrimSpace(candidate))
	if err != nil {
		return "", false
	}
	return addr.Unmap().String(), true
}

func (s *Server) extractClientIP(r *http.Request) string {
	remote := parseRemoteAddr(r.RemoteAddr)
	remoteNorm, remoteValid := parseValidIP(remote)
	if remoteValid {
		remote = remoteNorm
	}

	switch s.proxyMode {
	case proxyTrustCloudflare:
		if ip, ok := parseValidIP(r.Header.Get("CF-Connecting-IP")); ok {
			return ip
		}
	case proxyTrustXFF:
		if raw := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); raw != "" {
			first := strings.TrimSpace(strings.Split(raw, ",")[0])
			if ip, ok := parseValidIP(first); ok {
				return ip
			}
		}
	case proxyTrustXRealIP:
		if ip, ok := parseValidIP(r.Header.Get("X-Real-IP")); ok {
			return ip
		}
	case proxyTrustCIDRs:
		if addr, err := netip.ParseAddr(remote); err == nil && s.isTrustedProxy(addr.Unmap()) {
			if ip, ok := parseValidIP(r.Header.Get("CF-Connecting-IP")); ok {
				return ip
			}
			if raw := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); raw != "" {
				first := strings.TrimSpace(strings.Split(raw, ",")[0])
				if ip, ok := parseValidIP(first); ok {
					return ip
				}
			}
			if ip, ok := parseValidIP(r.Header.Get("X-Real-IP")); ok {
				return ip
			}
		}
	}

	return remote
}

func (s *Server) isTrustedProxy(addr netip.Addr) bool {
	for _, pfx := range s.trustedCIDRs {
		if pfx.Contains(addr) {
			return true
		}
	}
	return false
}

func (s *Server) guardWrite(w http.ResponseWriter, r *http.Request) (string, bool) {
	if s.readOnly {
		writeJSON(w, r, http.StatusServiceUnavailable, map[string]string{"error": "Node is running in read-only mode"}, "no-store")
		return "", false
	}
	ip := s.extractClientIP(r)
	if ok, retryAfter := s.writeLimiter.Allow(ip); !ok {
		writeRateLimitError(w, r, retryAfter, "Too many write requests, please try again later")
		return "", false
	}
	return ip, true
}

func writeJSON(w http.ResponseWriter, r *http.Request, status int, payload any, cacheControl string) {
	raw, err := json.Marshal(payload)
	if err != nil {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"Failed to serialize response"}`))
		return
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if cacheControl == "" {
		cacheControl = "no-store"
	}
	w.Header().Set("Cache-Control", cacheControl)

	if len(raw) >= 1024 && r != nil && strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Add("Vary", "Accept-Encoding")
		w.WriteHeader(status)
		gz := gzip.NewWriter(w)
		_, _ = gz.Write(raw)
		_ = gz.Close()
		return
	}

	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

var (
	errBodyTooLarge  = errors.New("Payload too large")
	errMalformedJSON = errors.New("Malformed JSON body")
)

func (s *Server) decodeJSONBody(w http.ResponseWriter, r *http.Request, dst any, allowEmpty bool) error {
	if r.Body == nil {
		if allowEmpty {
			return nil
		}
		return errMalformedJSON
	}
	limited := http.MaxBytesReader(w, r.Body, s.maxBodyBytes)
	raw, err := io.ReadAll(limited)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return errBodyTooLarge
		}
		return errMalformedJSON
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		if allowEmpty {
			return nil
		}
		return errMalformedJSON
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return errMalformedJSON
	}
	return nil
}

func writeDecodeError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, errBodyTooLarge) {
		writeJSON(w, r, http.StatusRequestEntityTooLarge, map[string]string{"error": err.Error()}, "no-store")
		return
	}
	writeJSON(w, r, http.StatusBadRequest, map[string]string{"error": err.Error()}, "no-store")
}

func (s *Server) handleIndex(w http.ResponseWriter, _ *http.Request) {
	s.serveStaticHTML(w, "index.html", fallbackIndexHTML)
}

func (s *Server) handlePrivacy(w http.ResponseWriter, _ *http.Request) {
	s.serveStaticHTML(w, "privacy.html", fallbackPrivacyHTML)
}

func (s *Server) handleNotFound(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, r, http.StatusNotFound, map[string]string{"error": "Not found"}, "no-store")
}

func (s *Server) handleReady(w http.ResponseWriter, r *http.Request) {
	if err := s.store.Ping(r.Context()); err != nil {
		writeJSON(w, r, http.StatusServiceUnavailable, map[string]any{"ok": false, "status": "unavailable"}, "no-store")
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{"ok": true, "status": "ready"}, "no-store")
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	stats, err := s.store.Stats(r.Context())
	if err != nil {
		s.logger.Error("health stats query failed", "err", err)
		writeJSON(w, r, http.StatusInternalServerError, map[string]string{"error": "Database error"}, "no-store")
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{
		"ok":             true,
		"node":           s.nodeName,
		"version":        s.version,
		"runtime":        "go",
		"goVersion":      runtime.Version(),
		"protocol":       []string{"laughing-ghost-v1", "bilibili-sponsorblock-v0.18"},
		"storage":        "sqlite-wal",
		"readOnly":       s.readOnly,
		"trustProxy":     s.proxyLabel,
		"videos":         stats.Videos,
		"segments":       stats.Segments,
		"activeSegments": stats.ActiveSegments,
		"uptimeSeconds":  int64(time.Since(s.startedAt).Seconds()),
		"meta":           stats.Meta,
	}, "no-store")
}

func (s *Server) handleGetSegments(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	videoID := strings.TrimSpace(q.Get("videoId"))
	if videoID == "" {
		videoID = strings.TrimSpace(q.Get("videoID"))
	}
	if videoID == "" {
		writeJSON(w, r, http.StatusBadRequest, map[string]string{"error": "Missing videoId query parameter"}, "no-store")
		return
	}
	cid := strings.TrimSpace(q.Get("cid"))

	segs, err := s.store.GetSegments(r.Context(), videoID, cid)
	if err != nil {
		s.logger.Error("get segments failed", "videoId", videoID, "err", err)
		writeJSON(w, r, http.StatusInternalServerError, map[string]string{"error": "Database error"}, "no-store")
		return
	}
	if segs == nil {
		segs = []segment.Segment{}
	}
	writeJSON(w, r, http.StatusOK, map[string]any{
		"videoId":  videoID,
		"segments": segs,
	}, "public, max-age=30")
}

func (s *Server) handleSkipSegmentsByPrefix(w http.ResponseWriter, r *http.Request) {
	s.handlePrefixLookup(w, r, false)
}

func (s *Server) handleVideoLabelsByPrefix(w http.ResponseWriter, r *http.Request) {
	s.handlePrefixLookup(w, r, true)
}

func (s *Server) handlePrefixLookup(w http.ResponseWriter, r *http.Request, onlyFullLabels bool) {
	prefix, ok := segment.NormalizeHashPrefix(r.PathValue("prefix"))
	if !ok {
		writeJSON(w, r, http.StatusBadRequest, map[string]string{"error": "Invalid hash prefix (expected 4-8 hex chars)"}, "no-store")
		return
	}

	q := r.URL.Query()
	opts := store.PrefixQueryOptions{
		OnlyFullLabels: onlyFullLabels,
		CID:            strings.TrimSpace(q.Get("cid")),
		Categories:     parseCategoryFilter(q),
		ActionTypes:    parseActionTypeFilter(q),
	}

	items, err := s.store.GetSegmentsByHashPrefix(r.Context(), prefix, opts)
	if err != nil {
		s.logger.Error("prefix lookup failed", "prefix", prefix, "err", err)
		writeJSON(w, r, http.StatusInternalServerError, map[string]string{"error": "Database error"}, "no-store")
		return
	}
	if len(items) == 0 {
		writeJSON(w, r, http.StatusNotFound, []segment.VideoBucket{}, "public, max-age=30")
		return
	}
	writeJSON(w, r, http.StatusOK, items, "public, max-age=60")
}

func parseListQueryParam(rawValues []string) []string {
	var out []string
	for _, raw := range rawValues {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "[") {
			var arr []string
			if err := json.Unmarshal([]byte(trimmed), &arr); err == nil {
				for _, item := range arr {
					if v := strings.TrimSpace(item); v != "" {
						out = append(out, v)
					}
				}
				continue
			}
		}
		for _, part := range strings.Split(trimmed, ",") {
			if v := strings.TrimSpace(part); v != "" {
				out = append(out, v)
			}
		}
	}
	return out
}

func parseCategoryFilter(q map[string][]string) map[string]struct{} {
	raw := append(parseListQueryParam(q["categories"]), parseListQueryParam(q["category"])...)
	if len(raw) == 0 {
		return nil
	}
	set := make(map[string]struct{}, len(raw))
	for _, item := range raw {
		if resolved, ok := segment.ResolveCategory(item); ok {
			set[resolved] = struct{}{}
		}
	}
	if len(set) == 0 {
		return nil
	}
	return set
}

func parseActionTypeFilter(q map[string][]string) map[string]struct{} {
	raw := append(parseListQueryParam(q["actionTypes"]), parseListQueryParam(q["actionType"])...)
	if len(raw) == 0 {
		return nil
	}
	set := make(map[string]struct{}, len(raw))
	for _, item := range raw {
		if segment.IsValidActionType(item) {
			set[item] = struct{}{}
		}
	}
	if len(set) == 0 {
		return nil
	}
	return set
}

type postSegmentPayload struct {
	VideoID       string   `json:"videoId"`
	VideoIDUpper  string   `json:"videoID"`
	UserID        string   `json:"userID"`
	PublicUserID  string   `json:"publicUserID"`
	CID           string   `json:"cid"`
	Start         *float64 `json:"start"`
	End           *float64 `json:"end"`
	Category      string   `json:"category"`
	ActionType    string   `json:"actionType"`
	Note          string   `json:"note"`
	Description   string   `json:"description"`
	VideoDuration float64  `json:"videoDuration"`
}

func (s *Server) requireRegisteredUsername(w http.ResponseWriter, r *http.Request, userID string) bool {
	if strings.TrimSpace(userID) == "" {
		writeJSON(w, r, http.StatusForbidden, map[string]string{
			"error": "Please set a username before submitting segments.",
			"code":  "USERNAME_REQUIRED",
		}, "no-store")
		return false
	}
	hasName, err := s.store.HasCustomUsername(r.Context(), "", userID)
	if err != nil {
		s.logger.Error("check custom username failed", "err", err)
		writeJSON(w, r, http.StatusInternalServerError, map[string]string{"error": "Database error"}, "no-store")
		return false
	}
	if !hasName {
		writeJSON(w, r, http.StatusForbidden, map[string]string{
			"error": "Please set a username before submitting segments.",
			"code":  "USERNAME_REQUIRED",
		}, "no-store")
		return false
	}
	return true
}

func (s *Server) handlePostSegment(w http.ResponseWriter, r *http.Request) {
	ip, ok := s.guardWrite(w, r)
	if !ok {
		return
	}

	var body postSegmentPayload
	if err := s.decodeJSONBody(w, r, &body, false); err != nil {
		writeDecodeError(w, r, err)
		return
	}

	videoID := strings.TrimSpace(body.VideoID)
	if videoID == "" {
		videoID = strings.TrimSpace(body.VideoIDUpper)
	}
	if body.Start == nil {
		writeJSON(w, r, http.StatusBadRequest, map[string]string{"error": "Missing start time"}, "no-store")
		return
	}
	if !s.requireRegisteredUsername(w, r, body.UserID) {
		return
	}

	lockKey := ip + "|" + segment.ToCanonicalVideoID(videoID)
	if !s.inflight.TryAcquire(lockKey) {
		writeJSON(w, r, http.StatusTooManyRequests, map[string]string{"error": "Submission already in progress"}, "no-store")
		return
	}
	defer s.inflight.Release(lockKey)

	note := body.Note
	if note == "" {
		note = body.Description
	}

	seg, created, err := s.store.AddSegment(r.Context(), segment.Input{
		VideoID:       videoID,
		CID:           body.CID,
		Start:         *body.Start,
		End:           body.End,
		Category:      body.Category,
		ActionType:    body.ActionType,
		VideoDuration: body.VideoDuration,
		Source:        "go-node",
		Note:          note,
	}, ip, body.UserID)
	if err != nil {
		s.writeStoreError(w, r, "post segment", err)
		return
	}

	status := http.StatusCreated
	if !created {
		status = http.StatusOK
	}
	writeJSON(w, r, status, map[string]any{"segment": seg}, "no-store")
}

type nativeSkipSegmentItem struct {
	Segment     []float64 `json:"segment"`
	Start       *float64  `json:"start"`
	End         *float64  `json:"end"`
	Category    string    `json:"category"`
	ActionType  string    `json:"actionType"`
	CID         string    `json:"cid"`
	Description string    `json:"description"`
	Note        string    `json:"note"`
}

type postSkipSegmentsPayload struct {
	VideoID       string                  `json:"videoID"`
	VideoIDLower  string                  `json:"videoId"`
	CID           string                  `json:"cid"`
	UserID        string                  `json:"userID"`
	PublicUserID  string                  `json:"publicUserID"`
	VideoDuration float64                 `json:"videoDuration"`
	StartTime     *float64                `json:"startTime"`
	EndTime       *float64                `json:"endTime"`
	Category      string                  `json:"category"`
	ActionType    string                  `json:"actionType"`
	Description   string                  `json:"description"`
	Segments      []nativeSkipSegmentItem `json:"segments"`
}

func (s *Server) handlePostSkipSegments(w http.ResponseWriter, r *http.Request) {
	ip, ok := s.guardWrite(w, r)
	if !ok {
		return
	}

	var body postSkipSegmentsPayload
	if err := s.decodeJSONBody(w, r, &body, false); err != nil {
		writeDecodeError(w, r, err)
		return
	}

	videoID := strings.TrimSpace(body.VideoID)
	if videoID == "" {
		videoID = strings.TrimSpace(body.VideoIDLower)
	}

	items := body.Segments
	if len(items) == 0 {
		if body.StartTime == nil {
			writeJSON(w, r, http.StatusBadRequest, map[string]string{"error": "Missing segments or startTime"}, "no-store")
			return
		}
		segTuple := []float64{*body.StartTime}
		if body.EndTime != nil {
			segTuple = append(segTuple, *body.EndTime)
		}
		items = []nativeSkipSegmentItem{
			{
				Segment:     segTuple,
				Category:    body.Category,
				ActionType:  body.ActionType,
				CID:         body.CID,
				Description: body.Description,
			},
		}
	}

	if len(items) > s.maxSegmentsPerRequest {
		writeJSON(w, r, http.StatusBadRequest, map[string]string{
			"error": "Too many segments in a single request (max " + strconv.Itoa(s.maxSegmentsPerRequest) + ")",
		}, "no-store")
		return
	}
	if !s.requireRegisteredUsername(w, r, body.UserID) {
		return
	}

	lockKey := ip + "|" + segment.ToCanonicalVideoID(videoID)
	if !s.inflight.TryAcquire(lockKey) {
		writeJSON(w, r, http.StatusTooManyRequests, map[string]string{"error": "Submission already in progress"}, "no-store")
		return
	}
	defer s.inflight.Release(lockKey)

	saved := make([]segment.Segment, 0, len(items))
	for _, item := range items {
		var start float64
		var endPtr *float64
		if len(item.Segment) >= 1 {
			start = item.Segment[0]
			if len(item.Segment) >= 2 {
				e := item.Segment[1]
				endPtr = &e
			}
		} else if item.Start != nil {
			start = *item.Start
			endPtr = item.End
		} else {
			writeJSON(w, r, http.StatusBadRequest, map[string]string{"error": "Missing segment start/end range"}, "no-store")
			return
		}

		cid := strings.TrimSpace(item.CID)
		if cid == "" {
			cid = strings.TrimSpace(body.CID)
		}
		note := item.Description
		if note == "" {
			note = item.Note
		}

		seg, _, err := s.store.AddSegment(r.Context(), segment.Input{
			VideoID:       videoID,
			CID:           cid,
			Start:         start,
			End:           endPtr,
			Category:      item.Category,
			ActionType:    item.ActionType,
			VideoDuration: body.VideoDuration,
			Source:        "go-node",
			Note:          note,
		}, ip, body.UserID)
		if err != nil {
			s.writeStoreError(w, r, "post skipSegments", err)
			return
		}
		saved = append(saved, seg)
	}

	writeJSON(w, r, http.StatusOK, saved, "no-store")
}

type postVotePayload struct {
	VideoID      string `json:"videoId"`
	VideoIDUpper string `json:"videoID"`
	UserID       string `json:"userID"`
	SegmentID    string `json:"segmentId"`
	UUID         string `json:"UUID"`
	Delta        int    `json:"delta"`
}

func (s *Server) handlePostVote(w http.ResponseWriter, r *http.Request) {
	ip, ok := s.guardWrite(w, r)
	if !ok {
		return
	}

	var body postVotePayload
	if err := s.decodeJSONBody(w, r, &body, false); err != nil {
		writeDecodeError(w, r, err)
		return
	}

	videoID := strings.TrimSpace(body.VideoID)
	if videoID == "" {
		videoID = strings.TrimSpace(body.VideoIDUpper)
	}
	segID := strings.TrimSpace(body.SegmentID)
	if segID == "" {
		segID = strings.TrimSpace(body.UUID)
	}
	if segID == "" {
		writeJSON(w, r, http.StatusBadRequest, map[string]string{"error": "Missing segmentId"}, "no-store")
		return
	}

	updated, err := s.store.Vote(r.Context(), videoID, segID, body.Delta, ip, body.UserID)
	if err != nil {
		s.writeStoreError(w, r, "vote", err)
		return
	}

	writeJSON(w, r, http.StatusOK, map[string]any{
		"ok":        true,
		"segmentId": updated.ID,
		"segment":   updated,
	}, "no-store")
}

type voteSponsorTimePayload struct {
	UUID   string `json:"UUID"`
	UserID string `json:"userID"`
	Type   *int   `json:"type"`
}

func (s *Server) handleVoteOnSponsorTime(w http.ResponseWriter, r *http.Request) {
	ip, ok := s.guardWrite(w, r)
	if !ok {
		return
	}

	q := r.URL.Query()
	var body voteSponsorTimePayload
	if err := s.decodeJSONBody(w, r, &body, true); err != nil {
		writeDecodeError(w, r, err)
		return
	}

	uuid := strings.TrimSpace(q.Get("UUID"))
	if uuid == "" {
		uuid = strings.TrimSpace(body.UUID)
	}
	if uuid == "" {
		writeJSON(w, r, http.StatusBadRequest, map[string]string{"error": "Missing UUID"}, "no-store")
		return
	}

	userID := strings.TrimSpace(q.Get("userID"))
	if userID == "" {
		userID = strings.TrimSpace(body.UserID)
	}

	voteType := 1
	if rawType := strings.TrimSpace(q.Get("type")); rawType != "" {
		parsed, err := strconv.Atoi(rawType)
		if err != nil {
			writeJSON(w, r, http.StatusBadRequest, map[string]string{"error": "Invalid type parameter"}, "no-store")
			return
		}
		voteType = parsed
	} else if body.Type != nil {
		voteType = *body.Type
	}
	if voteType != 0 && voteType != 1 && voteType != 20 {
		writeJSON(w, r, http.StatusBadRequest, map[string]string{"error": "Invalid type parameter"}, "no-store")
		return
	}

	votes, err := s.store.VoteSponsorTime(r.Context(), uuid, voteType, ip, userID)
	if err != nil {
		s.writeStoreError(w, r, "voteOnSponsorTime", err)
		return
	}

	writeJSON(w, r, http.StatusOK, map[string]any{
		"ok":    true,
		"UUID":  uuid,
		"votes": votes,
	}, "no-store")
}

type viewedPayload struct {
	UUID string `json:"UUID"`
}

func (s *Server) handleViewedVideoSponsorTime(w http.ResponseWriter, r *http.Request) {
	if s.readOnly {
		writeJSON(w, r, http.StatusOK, map[string]any{"ok": true}, "no-store")
		return
	}
	ip := s.extractClientIP(r)
	// Matching upstream SponsorBlockServer: silently accept excess view pings with 200 so clients don't retry.
	if ok, _ := s.viewLimiter.Allow(ip); !ok {
		writeJSON(w, r, http.StatusOK, map[string]any{"ok": true}, "no-store")
		return
	}

	var body viewedPayload
	if err := s.decodeJSONBody(w, r, &body, true); err != nil {
		writeDecodeError(w, r, err)
		return
	}
	uuid := strings.TrimSpace(r.URL.Query().Get("UUID"))
	if uuid == "" {
		uuid = strings.TrimSpace(body.UUID)
	}
	if uuid != "" {
		if err := s.store.IncrementViews(r.Context(), uuid); err != nil {
			s.logger.Warn("increment views failed", "uuid", uuid, "err", err)
		}
	}
	writeJSON(w, r, http.StatusOK, map[string]any{"ok": true}, "no-store")
}

func (s *Server) handleUserInfo(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	pubID := strings.TrimSpace(q.Get("publicUserID"))
	userID := strings.TrimSpace(q.Get("userID"))
	identity := pubID
	if identity == "" {
		identity = userID
	}
	name, err := s.store.GetUsername(r.Context(), identity)
	if err != nil {
		name = ""
	}
	hasCustom, _ := s.store.HasCustomUsername(r.Context(), pubID, userID)
	writeJSON(w, r, http.StatusOK, map[string]any{
		"userID":              pubID,
		"userName":            name,
		"hasCustomUsername":   hasCustom,
		"minutesSaved":        0,
		"segmentCount":        0,
		"ignoredSegmentCount": 0,
		"viewCount":           0,
		"ignoredViewCount":    0,
		"warnings":            0,
		"reputation":          0,
		"vip":                 false,
		"lastSegmentID":       nil,
	}, "no-store")
}

func (s *Server) handleGetUsername(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	pubID := strings.TrimSpace(q.Get("publicUserID"))
	userID := strings.TrimSpace(q.Get("userID"))
	identity := pubID
	if identity == "" {
		identity = userID
	}
	name, err := s.store.GetUsername(r.Context(), identity)
	if err != nil {
		name = ""
	}
	hasCustom, _ := s.store.HasCustomUsername(r.Context(), pubID, userID)
	writeJSON(w, r, http.StatusOK, map[string]any{"userName": name, "hasCustomUsername": hasCustom}, "no-store")
}

type setUsernamePayload struct {
	UserID       string `json:"userID"`
	PublicUserID string `json:"publicUserID"`
	Username     string `json:"username"`
}

func (s *Server) handleSetUsername(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.guardWrite(w, r); !ok {
		return
	}

	var body setUsernamePayload
	if err := s.decodeJSONBody(w, r, &body, true); err != nil {
		writeDecodeError(w, r, err)
		return
	}
	q := r.URL.Query()
	userID := strings.TrimSpace(q.Get("userID"))
	if userID == "" {
		userID = strings.TrimSpace(body.UserID)
	}
	publicUserID := strings.TrimSpace(q.Get("publicUserID"))
	if publicUserID == "" {
		publicUserID = strings.TrimSpace(body.PublicUserID)
	}
	username := strings.TrimSpace(q.Get("username"))
	if username == "" {
		username = strings.TrimSpace(body.Username)
	}
	if len(userID) > 128 {
		writeJSON(w, r, http.StatusBadRequest, map[string]string{"error": "Invalid userID"}, "no-store")
		return
	}
	if segment.SanitizeText(username, 64) == "" {
		writeJSON(w, r, http.StatusBadRequest, map[string]string{"error": "Username cannot be empty"}, "no-store")
		return
	}
	saved, err := s.store.SetUsernameWithPublicID(r.Context(), userID, publicUserID, username)
	if err != nil {
		if errors.Is(err, store.ErrForbidden) {
			writeJSON(w, r, http.StatusForbidden, map[string]string{"error": "Forbidden"}, "no-store")
			return
		}
		s.logger.Error("setUsername failed", "err", err)
		writeJSON(w, r, http.StatusInternalServerError, map[string]string{"error": "Database error"}, "no-store")
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{"ok": true, "userName": saved}, "no-store")
}

func (s *Server) handleCommunityStats(w http.ResponseWriter, r *http.Request) {
	stats, err := s.store.Stats(r.Context())
	if err != nil {
		writeJSON(w, r, http.StatusInternalServerError, map[string]string{"error": "Database error"}, "no-store")
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{
		"totalVideos":   stats.Videos,
		"totalSegments": stats.ActiveSegments,
		"activeUsers":   0,
	}, "public, max-age=60")
}

func (s *Server) handleOTA(w http.ResponseWriter, r *http.Request) {
	scheme := "http"
	if s.proxyMode != proxyTrustNone {
		if proto := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")); proto != "" {
			scheme = strings.TrimSpace(strings.Split(proto, ",")[0])
		}
	}
	if r.TLS != nil {
		scheme = "https"
	}
	host := r.Host
	if host == "" {
		host = "127.0.0.1:8787"
	}
	writeJSON(w, r, http.StatusOK, map[string]any{
		"schemaVersion": 1,
		"data": map[string]any{
			"version": 1,
			"nodes": []map[string]string{
				{
					"id":      "bili-cleaner-primary",
					"address": scheme + "://" + host,
					"kind":    "primary",
				},
			},
		},
	}, "public, max-age=60")
}

func (s *Server) handleExport(w http.ResponseWriter, r *http.Request) {
	ip := s.extractClientIP(r)
	if ok, retryAfter := s.exportLimiter.Allow(ip); !ok {
		writeRateLimitError(w, r, retryAfter, "Export rate limit exceeded")
		return
	}

	q := r.URL.Query()
	videoID := strings.TrimSpace(q.Get("videoId"))
	if videoID == "" {
		videoID = strings.TrimSpace(q.Get("videoID"))
	}
	limit := 2000
	if rawLimit := strings.TrimSpace(q.Get("limit")); rawLimit != "" {
		if parsed, err := strconv.Atoi(rawLimit); err == nil {
			limit = parsed
		}
	}

	pack, err := s.store.ExportPack(r.Context(), videoID, limit)
	if err != nil {
		s.logger.Error("export failed", "err", err)
		writeJSON(w, r, http.StatusInternalServerError, map[string]string{"error": "Database error"}, "no-store")
		return
	}
	writeJSON(w, r, http.StatusOK, pack, "public, max-age=30")
}

func (s *Server) requireAdmin(w http.ResponseWriter, r *http.Request) bool {
	if s.adminToken == "" {
		writeJSON(w, r, http.StatusNotFound, map[string]string{"error": "Not found"}, "no-store")
		return false
	}
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	const prefix = "Bearer "
	if !strings.HasPrefix(auth, prefix) {
		writeJSON(w, r, http.StatusUnauthorized, map[string]string{"error": "Missing bearer token"}, "no-store")
		return false
	}
	provided := strings.TrimSpace(strings.TrimPrefix(auth, prefix))
	if subtle.ConstantTimeCompare([]byte(provided), []byte(s.adminToken)) != 1 {
		writeJSON(w, r, http.StatusForbidden, map[string]string{"error": "Invalid admin token"}, "no-store")
		return false
	}
	return true
}

type adminShadowBanPayload struct {
	IP           string `json:"ip"`
	UserID       string `json:"userID"`
	Reason       string `json:"reason"`
	HideExisting bool   `json:"hideExisting"`
}

func (s *Server) handleAdminShadowBan(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r) {
		return
	}
	var body adminShadowBanPayload
	if err := s.decodeJSONBody(w, r, &body, false); err != nil {
		writeDecodeError(w, r, err)
		return
	}
	if err := s.store.ShadowBan(r.Context(), body.IP, body.UserID, body.Reason, body.HideExisting); err != nil {
		writeJSON(w, r, http.StatusBadRequest, map[string]string{"error": err.Error()}, "no-store")
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{"ok": true}, "no-store")
}

func (s *Server) handleAdminUnban(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r) {
		return
	}
	var body adminShadowBanPayload
	if err := s.decodeJSONBody(w, r, &body, false); err != nil {
		writeDecodeError(w, r, err)
		return
	}
	if err := s.store.Unban(r.Context(), body.IP, body.UserID); err != nil {
		writeJSON(w, r, http.StatusBadRequest, map[string]string{"error": err.Error()}, "no-store")
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{"ok": true}, "no-store")
}

type adminLockSegmentPayload struct {
	SegmentID string `json:"segmentId"`
	UUID      string `json:"UUID"`
	Locked    bool   `json:"locked"`
}

func (s *Server) handleAdminLockSegment(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r) {
		return
	}
	var body adminLockSegmentPayload
	if err := s.decodeJSONBody(w, r, &body, false); err != nil {
		writeDecodeError(w, r, err)
		return
	}
	segID := strings.TrimSpace(body.SegmentID)
	if segID == "" {
		segID = strings.TrimSpace(body.UUID)
	}
	if err := s.store.SetSegmentLocked(r.Context(), segID, body.Locked); err != nil {
		s.writeStoreError(w, r, "admin lockSegment", err)
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{"ok": true, "segmentId": segID, "locked": body.Locked}, "no-store")
}

func (s *Server) handleAdminAudit(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r) {
		return
	}
	limit := 25
	if rawLimit := strings.TrimSpace(r.URL.Query().Get("limit")); rawLimit != "" {
		if parsed, err := strconv.Atoi(rawLimit); err == nil {
			limit = parsed
		}
	}
	report, err := s.store.Audit(r.Context(), limit)
	if err != nil {
		s.logger.Error("admin audit failed", "err", err)
		writeJSON(w, r, http.StatusInternalServerError, map[string]string{"error": "Database error"}, "no-store")
		return
	}
	writeJSON(w, r, http.StatusOK, report, "no-store")
}

func (s *Server) writeStoreError(w http.ResponseWriter, r *http.Request, op string, err error) {
	switch {
	case isValidationError(err):
		writeJSON(w, r, http.StatusBadRequest, map[string]string{"error": err.Error()}, "no-store")
	case errors.Is(err, store.ErrNotFound), errors.Is(err, store.ErrVideoMismatch):
		writeJSON(w, r, http.StatusNotFound, map[string]string{"error": err.Error()}, "no-store")
	case errors.Is(err, store.ErrSegmentLocked), errors.Is(err, store.ErrSegmentDownvoted):
		writeJSON(w, r, http.StatusForbidden, map[string]string{"error": err.Error()}, "no-store")
	case errors.Is(err, store.ErrTooManyVideoSegments), errors.Is(err, store.ErrSubmissionRateLimited):
		writeJSON(w, r, http.StatusTooManyRequests, map[string]string{"error": err.Error()}, "no-store")
	default:
		s.logger.Error(op+" failed", "err", err)
		writeJSON(w, r, http.StatusInternalServerError, map[string]string{"error": "Database error"}, "no-store")
	}
}

func isValidationError(err error) bool {
	return errors.Is(err, segment.ErrInvalidVideoID) ||
		errors.Is(err, segment.ErrInvalidCID) ||
		errors.Is(err, segment.ErrInvalidCategory) ||
		errors.Is(err, segment.ErrInvalidActionType) ||
		errors.Is(err, segment.ErrInvalidTimeRange) ||
		errors.Is(err, segment.ErrSegmentTooShort) ||
		errors.Is(err, segment.ErrSegmentTooLong) ||
		errors.Is(err, segment.ErrInvalidVideoDuration) ||
		errors.Is(err, segment.ErrExceedsVideoDuration)
}
