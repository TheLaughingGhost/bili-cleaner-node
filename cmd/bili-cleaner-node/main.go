package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/TheLaughingGhost/bili-cleaner-node/internal/httpapi"
	"github.com/TheLaughingGhost/bili-cleaner-node/internal/store"
)

var version = httpapi.DefaultVersion

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return runServe(args)
	}

	switch args[0] {
	case "serve":
		return runServe(args[1:])
	case "import":
		return runImport(args[1:])
	case "shards":
		return runShards(args[1:])
	case "ban":
		return runBan(args[1:])
	case "unban":
		return runUnban(args[1:])
	case "lock":
		return runLock(args[1:])
	case "version", "-v", "--version":
		fmt.Printf("bili-cleaner-node %s (%s %s/%s)\n", version, runtime.Version(), runtime.GOOS, runtime.GOARCH)
		return nil
	case "help", "-h", "--help":
		printUsage()
		return nil
	default:
		printUsage()
		return fmt.Errorf("unknown subcommand %q", args[0])
	}
}

func printUsage() {
	fmt.Println(`bili-cleaner-node - Hardened Go + SQLite WAL federated backend for Bili-Cleaner

Usage:
  bili-cleaner-node [serve] [flags]    Start the dual-protocol HTTP server (default)
  bili-cleaner-node import [flags] <database.zip|sponsorTimes.csv>
                                       Import a community archive into SQLite
  bili-cleaner-node shards [flags]     Build 256 compact Cloudflare edge JSON shards
  bili-cleaner-node ban [flags]        Shadow-ban an abusive IP and/or userID
  bili-cleaner-node unban [flags]      Remove a shadow-ban for an IP and/or userID
  bili-cleaner-node lock [flags] <segmentID>
                                       Lock (or unlock) a segment against downvotes
  bili-cleaner-node version            Print version and Go runtime info`)
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envIntOr(key string, fallback int) int {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return fallback
}

func envBoolOr(key string, fallback bool) bool {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			return b
		}
	}
	return fallback
}

func defaultListenAddr() string {
	if addr := strings.TrimSpace(os.Getenv("ADDR")); addr != "" {
		return addr
	}
	host := envOr("HOST", "127.0.0.1")
	port := envOr("PORT", "8787")
	return host + ":" + port
}

func defaultStaticDir() string {
	if v := strings.TrimSpace(os.Getenv("STATIC_DIR")); v != "" {
		return v
	}
	candidate := filepath.Join("cloudflare", "public")
	if info, err := os.Stat(candidate); err == nil && info.IsDir() {
		return candidate
	}
	return ""
}

func runServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	addr := fs.String("addr", defaultListenAddr(), "HTTP listen address (host:port)")
	dbPath := fs.String("db", envOr("LG_DB_PATH", filepath.Join("server", "data", "laughing-ghost.sqlite")), "Path to SQLite database file")
	salt := fs.String("salt", envOr("LG_VOTER_SALT", "laughing-ghost-salt"), "Salt for one-way voter/IP hashing")
	nodeName := fs.String("node-name", envOr("NODE_NAME", httpapi.DefaultNodeName), "Node identifier reported by /health")
	trustProxy := fs.String("trust-proxy", envOr("TRUST_PROXY", "none"), "Proxy header trust mode: none, cloudflare, x-forwarded-for, x-real-ip, or comma-separated proxy CIDRs")
	readOnly := fs.Bool("read-only", envBoolOr("READ_ONLY", false), "Emergency read-only mode (rejects all write endpoints with 503)")
	rateLimit := fs.Int("rate-limit", envIntOr("RATE_LIMIT_PER_MIN", httpapi.DefaultRateLimitPerMin), "Max general requests per IP per minute (<0 disables)")
	writeRateLimit := fs.Int("write-rate-limit", envIntOr("WRITE_RATE_LIMIT_PER_15M", httpapi.DefaultWriteRateLimit15Min), "Max write/vote requests per IP per 15 minutes (<0 disables)")
	viewRateLimit := fs.Int("view-rate-limit", envIntOr("VIEW_RATE_LIMIT_PER_15M", httpapi.DefaultViewRateLimit15Min), "Max view pings per IP per 15 minutes (<0 disables)")
	exportRateLimit := fs.Int("export-rate-limit", envIntOr("EXPORT_RATE_LIMIT_PER_MIN", httpapi.DefaultExportRateLimitMin), "Max /api/export requests per IP per minute (<0 disables)")
	maxSegPerReq := fs.Int("max-segments-per-req", envIntOr("MAX_SEGMENTS_PER_REQ", httpapi.DefaultMaxSegmentsPerReq), "Max segments accepted per POST /api/skipSegments request")
	maxSegPerVideo := fs.Int("max-segments-per-video", envIntOr("MAX_SEGMENTS_PER_VIDEO", store.DefaultMaxSegmentsPerVideo), "Max active segments allowed per video (0 disables)")
	maxIPSubPerDay := fs.Int("max-ip-submissions-per-day", envIntOr("MAX_IP_SUBMISSIONS_PER_DAY", store.DefaultMaxSubmissionsPerIPPerDay), "Max submissions per IP per video per 24h (0 disables)")
	adminToken := fs.String("admin-token", envOr("ADMIN_TOKEN", ""), "Optional bearer token enabling /api/admin/* moderation endpoints")
	staticDir := fs.String("static-dir", defaultStaticDir(), "Optional directory containing index.html and privacy.html")
	logFormat := fs.String("log-format", envOr("LOG_FORMAT", "text"), "Log format: text or json")
	if err := fs.Parse(args); err != nil {
		return err
	}

	var handler slog.Handler
	if strings.EqualFold(*logFormat, "json") {
		handler = slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo})
	} else {
		handler = slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo})
	}
	logger := slog.New(handler)

	st, err := store.Open(*dbPath, *salt)
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer st.Close()
	st.SetLimits(*maxSegPerVideo, *maxIPSubPerDay)

	stats, err := st.Stats(context.Background())
	if err != nil {
		return fmt.Errorf("read initial stats: %w", err)
	}

	api := httpapi.New(st, httpapi.Config{
		NodeName:               *nodeName,
		Version:                version,
		RateLimitPerMin:        *rateLimit,
		WriteRateLimitPer15Min: *writeRateLimit,
		ViewRateLimitPer15Min:  *viewRateLimit,
		ExportRateLimitPerMin:  *exportRateLimit,
		MaxSegmentsPerRequest:  *maxSegPerReq,
		TrustProxy:             *trustProxy,
		ReadOnly:               *readOnly,
		AdminToken:             *adminToken,
		StaticDir:              *staticDir,
		Logger:                 logger,
	})
	defer api.Close()

	httpServer := &http.Server{
		Addr:              *addr,
		Handler:           api,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("bili-cleaner Go node listening",
			"addr", "http://"+*addr,
			"db", *dbPath,
			"trustProxy", *trustProxy,
			"readOnly", *readOnly,
			"videos", stats.Videos,
			"activeSegments", stats.ActiveSegments,
			"totalSegments", stats.Segments,
		)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	sigCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	select {
	case err := <-errCh:
		return err
	case <-sigCtx.Done():
		logger.Info("shutting down gracefully")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := httpServer.Shutdown(shutdownCtx); err != nil {
			return fmt.Errorf("graceful shutdown: %w", err)
		}
		logger.Info("server stopped cleanly")
		return nil
	}
}

func runImport(args []string) error {
	fs := flag.NewFlagSet("import", flag.ContinueOnError)
	dbPath := fs.String("db", envOr("LG_DB_PATH", filepath.Join("server", "data", "laughing-ghost.sqlite")), "Target SQLite database path")
	snapshot := fs.String("snapshot", "archive:2026-11-22", "Snapshot label recorded in segment source/meta")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return errors.New("usage: bili-cleaner-node import [-db path] [-snapshot label] <database.zip|sponsorTimes.csv>")
	}
	srcPath := fs.Arg(0)

	st, err := store.Open(*dbPath, envOr("LG_VOTER_SALT", "laughing-ghost-salt"))
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer st.Close()

	res, err := st.ImportArchive(context.Background(), srcPath, *snapshot)
	if err != nil {
		return err
	}
	fmt.Printf(
		"Imported %d rows (skipped %d) into %s in %.2fs\nDB totals -> videos: %d, total segments: %d, active segments: %d\nArchive SHA-256: %s\n",
		res.Inserted, res.Skipped, *dbPath, res.Elapsed.Seconds(),
		res.Videos, res.TotalSegments, res.ActiveSegments, res.ArchiveSHA256,
	)
	return nil
}

func runShards(args []string) error {
	fs := flag.NewFlagSet("shards", flag.ContinueOnError)
	dbPath := fs.String("db", envOr("LG_DB_PATH", filepath.Join("server", "data", "laughing-ghost.sqlite")), "Source SQLite database path")
	outDir := fs.String("out", filepath.Join("cloudflare", "public", "shards"), "Output directory for 00.json..ff.json and manifest.json")
	if err := fs.Parse(args); err != nil {
		return err
	}

	st, err := store.Open(*dbPath, envOr("LG_VOTER_SALT", "laughing-ghost-salt"))
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer st.Close()

	res, err := st.BuildShards(context.Background(), *outDir)
	if err != nil {
		return err
	}
	fmt.Printf(
		"Built %d shards in %.2fs -> %s\nVideos: %d | Active segments: %d\nTotal size: %.2f MiB | Max shard: %.1f KiB\n",
		res.Shards, res.Elapsed.Seconds(), *outDir,
		res.Videos, res.ActiveSegments,
		float64(res.TotalBytes)/(1024*1024), float64(res.MaxShardBytes)/1024,
	)
	return nil
}

func runBan(args []string) error {
	fs := flag.NewFlagSet("ban", flag.ContinueOnError)
	dbPath := fs.String("db", envOr("LG_DB_PATH", filepath.Join("server", "data", "laughing-ghost.sqlite")), "SQLite database path")
	salt := fs.String("salt", envOr("LG_VOTER_SALT", "laughing-ghost-salt"), "Voter/IP hash salt")
	ip := fs.String("ip", "", "IP address to shadow-ban")
	userID := fs.String("user", "", "UserID to shadow-ban")
	reason := fs.String("reason", "abuse", "Reason recorded with ban")
	hideExisting := fs.Bool("hide-existing", true, "Hide community segments previously upvoted by banned IP")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*ip) == "" && strings.TrimSpace(*userID) == "" {
		return errors.New("usage: bili-cleaner-node ban [-db path] [-ip addr] [-user id] [-reason text] [-hide-existing=true]")
	}
	st, err := store.Open(*dbPath, *salt)
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer st.Close()

	if err := st.ShadowBan(context.Background(), *ip, *userID, *reason, *hideExisting); err != nil {
		return err
	}
	fmt.Println("Shadow-ban recorded.")
	return nil
}

func runUnban(args []string) error {
	fs := flag.NewFlagSet("unban", flag.ContinueOnError)
	dbPath := fs.String("db", envOr("LG_DB_PATH", filepath.Join("server", "data", "laughing-ghost.sqlite")), "SQLite database path")
	salt := fs.String("salt", envOr("LG_VOTER_SALT", "laughing-ghost-salt"), "Voter/IP hash salt")
	ip := fs.String("ip", "", "IP address to unban")
	userID := fs.String("user", "", "UserID to unban")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*ip) == "" && strings.TrimSpace(*userID) == "" {
		return errors.New("usage: bili-cleaner-node unban [-db path] [-ip addr] [-user id]")
	}
	st, err := store.Open(*dbPath, *salt)
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer st.Close()

	if err := st.Unban(context.Background(), *ip, *userID); err != nil {
		return err
	}
	fmt.Println("Shadow-ban removed.")
	return nil
}

func runLock(args []string) error {
	fs := flag.NewFlagSet("lock", flag.ContinueOnError)
	dbPath := fs.String("db", envOr("LG_DB_PATH", filepath.Join("server", "data", "laughing-ghost.sqlite")), "SQLite database path")
	unlock := fs.Bool("unlock", false, "Unlock the segment instead of locking it")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return errors.New("usage: bili-cleaner-node lock [-db path] [-unlock] <segmentID>")
	}
	segID := fs.Arg(0)

	st, err := store.Open(*dbPath, envOr("LG_VOTER_SALT", "laughing-ghost-salt"))
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer st.Close()

	locked := !*unlock
	if err := st.SetSegmentLocked(context.Background(), segID, locked); err != nil {
		return err
	}
	if locked {
		fmt.Printf("Locked segment %s\n", segID)
	} else {
		fmt.Printf("Unlocked segment %s\n", segID)
	}
	return nil
}
