package tests

import (
	"database/sql"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"gemrelay/internal/config"
	"gemrelay/internal/storage"
)

func TestAccountAuthUserMigration(t *testing.T) {
	if args := flag.Args(); len(args) == 1 {
		config.Startup().DBPath = args[0]
		var index int
		if err := storage.DB().QueryRow("SELECT authuser FROM accounts WHERE id=1").Scan(&index); err != nil {
			t.Fatal(err)
		}
		if index != 0 {
			t.Fatalf("legacy account index = %d, want 0", index)
		}
		return
	}

	path := filepath.Join(t.TempDir(), "legacy.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE accounts (
		id INTEGER PRIMARY KEY, label TEXT NOT NULL DEFAULT '', cookie TEXT NOT NULL,
		status TEXT NOT NULL DEFAULT 'enabled', note TEXT NOT NULL DEFAULT '',
		created_at INTEGER NOT NULL DEFAULT 0, last_used_at INTEGER NOT NULL DEFAULT 0,
		last_ok_at INTEGER NOT NULL DEFAULT 0, last_error TEXT NOT NULL DEFAULT '',
		fail_count INTEGER NOT NULL DEFAULT 0, proxy_id INTEGER NOT NULL DEFAULT 0);
		INSERT INTO accounts(id, cookie) VALUES(1, 'SAPISID=legacy')`)
	closeErr := db.Close()
	if err != nil {
		t.Fatal(err)
	}
	if closeErr != nil {
		t.Fatal(closeErr)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// 两次独立启动验证旧库升级及迁移后的重复打开。
	for range 2 {
		out, err := exec.Command(exe, "-test.run=^TestAccountAuthUserMigration$", "--", path).CombinedOutput()
		if err != nil {
			t.Fatalf("legacy database startup failed: %v\n%s", err, out)
		}
	}
}
