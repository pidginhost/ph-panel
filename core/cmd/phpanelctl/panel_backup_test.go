package main

import (
	"strings"
	"testing"
)

func TestRunRestorePanelDB_RejectsExtraArgsBeforeConfig(t *testing.T) {
	err := runRestorePanelDB([]string{"--snapshot", "abc123def", "unexpected"})
	if err == nil {
		t.Fatal("restore-panel-db with extra args must error")
	}
	if !strings.Contains(err.Error(), "no positional arguments") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestRunRestorePanelDB_RejectsBlankSnapshotBeforePrompt(t *testing.T) {
	err := runRestorePanelDB([]string{"--snapshot", " "})
	if err == nil {
		t.Fatal("restore-panel-db with blank snapshot must error")
	}
	if !strings.Contains(err.Error(), "--snapshot") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestRunListPanelDBBackups_RejectsExtraArgsBeforeConfig(t *testing.T) {
	err := runListPanelDBBackups([]string{"unexpected"})
	if err == nil {
		t.Fatal("list-panel-db-backups with extra args must error")
	}
	if !strings.Contains(err.Error(), "no positional arguments") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestRunVerifyPanelDB_RejectsExtraArgsBeforeConfig(t *testing.T) {
	err := runVerifyPanelDB([]string{"unexpected"})
	if err == nil {
		t.Fatal("verify-panel-db-backup with extra args must error")
	}
	if !strings.Contains(err.Error(), "no positional arguments") {
		t.Fatalf("unexpected error: %v", err)
	}
}
