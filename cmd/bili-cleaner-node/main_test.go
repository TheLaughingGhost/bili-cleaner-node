package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCLISubcommands(t *testing.T) {
	if err := run([]string{"version"}); err != nil {
		t.Fatalf("run(version) failed: %v", err)
	}
	if err := run([]string{"help"}); err != nil {
		t.Fatalf("run(help) failed: %v", err)
	}
	if err := run([]string{"unknown-cmd"}); err == nil {
		t.Fatalf("expected error for unknown subcommand")
	}

	tmpDir := t.TempDir()
	csvPath := filepath.Join(tmpDir, "sponsorTimes.csv")
	dbPath := filepath.Join(tmpDir, "cli.sqlite")
	shardsDir := filepath.Join(tmpDir, "shards")

	csvContent := "videoID,startTime,endTime,votes,locked,incorrectVotes,UUID,userID,timeSubmitted,views,category,actionType,service,videoDuration,hidden,reputation,shadowHidden,hashedVideoID,userAgent,description,cid\n" +
		"BV19PBwYaEoB,10,35,3,0,0,cli-uuid-1,u1,1730000000000,7,sponsor,skip,Bilibili,200,0,0,0,,ext,ad,123\n"
	if err := os.WriteFile(csvPath, []byte(csvContent), 0o644); err != nil {
		t.Fatalf("write csv: %v", err)
	}

	if err := run([]string{"import", "-db", dbPath, "-snapshot", "archive:cli-test", csvPath}); err != nil {
		t.Fatalf("run(import) failed: %v", err)
	}
	if err := run([]string{"shards", "-db", dbPath, "-out", shardsDir}); err != nil {
		t.Fatalf("run(shards) failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(shardsDir, "manifest.json")); err != nil {
		t.Fatalf("expected manifest.json: %v", err)
	}
	if _, err := os.Stat(filepath.Join(shardsDir, "49.json")); err != nil {
		t.Fatalf("expected 49.json shard: %v", err)
	}

	// Test moderation CLI commands: lock, unlock, ban, unban
	if err := run([]string{"lock", "-db", dbPath, "cli-uuid-1"}); err != nil {
		t.Fatalf("run(lock) failed: %v", err)
	}
	if err := run([]string{"lock", "-db", dbPath, "-unlock", "cli-uuid-1"}); err != nil {
		t.Fatalf("run(unlock) failed: %v", err)
	}
	if err := run([]string{"ban", "-db", dbPath, "-ip", "203.0.113.99", "-user", "vandal1", "-reason", "test"}); err != nil {
		t.Fatalf("run(ban) failed: %v", err)
	}
	if err := run([]string{"unban", "-db", dbPath, "-ip", "203.0.113.99", "-user", "vandal1"}); err != nil {
		t.Fatalf("run(unban) failed: %v", err)
	}
}
