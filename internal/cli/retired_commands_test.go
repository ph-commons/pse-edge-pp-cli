// Copyright 2026 Nestor G Pestelos Jr and contributors. Licensed under Apache-2.0. See LICENSE.
package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRetiredCommandsRejectBeforeIO(t *testing.T) {
	t.Setenv("PSE_EDGE_NO_LEARN", "true")
	home := t.TempDir()
	t.Setenv("PSE_EDGE_HOME", home)
	dbPath := filepath.Join(home, "archive.db")
	for _, args := range [][]string{
		{"import"},
		{"import", "disclosures", "--input", "-"},
		{"import", "--help"},
		{"workflow", "archive", "--help"},
		{"import", "prices", "--input", filepath.Join(home, "missing.jsonl"), "--batch-size", "10", "--dry-run", "--json"},
		{"workflow", "archive", "--db", dbPath, "--full", "--json"},
	} {
		root := newRootCmd(&rootFlags{})
		root.SetOut(&bytes.Buffer{})
		root.SetErr(&bytes.Buffer{})
		root.SetArgs(args)
		err := root.Execute()
		if err == nil || ExitCode(err) != 2 || !strings.Contains(err.Error(), "retired") {
			t.Errorf("%v: got %v, want retirement usage error", args, err)
		}
	}
	if _, err := os.Stat(dbPath); !os.IsNotExist(err) {
		t.Fatalf("retired archive touched database: %v", err)
	}
	entries, err := os.ReadDir(home)
	if err != nil || len(entries) != 0 {
		t.Fatalf("retired commands created local state: %v, %v", entries, err)
	}
}

func TestRetiredCommandsPreserveExistingData(t *testing.T) {
	t.Setenv("PSE_EDGE_NO_LEARN", "true")
	home := t.TempDir()
	t.Setenv("PSE_EDGE_HOME", home)
	path := filepath.Join(home, "existing.db")
	before := []byte("existing local data must not be opened or changed")
	if err := os.WriteFile(path, before, 0600); err != nil {
		t.Fatal(err)
	}
	root := newRootCmd(&rootFlags{})
	root.SetOut(&bytes.Buffer{})
	root.SetErr(&bytes.Buffer{})
	root.SetArgs([]string{"workflow", "archive", "--full", "--db", path})
	if err := root.Execute(); err == nil || ExitCode(err) != 2 {
		t.Fatalf("archive = %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("existing data changed: %v", err)
	}
}

func TestRetiredCommandsNotAdvertised(t *testing.T) {
	t.Setenv("PSE_EDGE_NO_LEARN", "true")
	t.Setenv("PSE_EDGE_HOME", t.TempDir())
	commands := collectAgentCommands(newRootCmd(&rootFlags{}))
	foundRaw := false
	foundStatus := false
	for _, cmd := range commands {
		if cmd.Name == "import" {
			t.Error("import remains in agent discovery")
		}
		if cmd.Name == "companies" {
			foundRaw = true
		}
		if cmd.Name == "workflow" {
			for _, sub := range cmd.Subcommands {
				if sub.Name == "archive" {
					t.Error("archive remains in agent discovery")
				}
				if sub.Name == "status" {
					foundStatus = true
				}
			}
		}
	}
	if !foundRaw || !foundStatus {
		t.Fatal("working API discovery or workflow status removed")
	}
	for _, args := range [][]string{{"--help"}, {"workflow", "--help"}, {"api", "--json"}, {"api", "companies", "--json"}} {
		root := newRootCmd(&rootFlags{})
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetErr(&bytes.Buffer{})
		root.SetArgs(args)
		if err := root.Execute(); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		if strings.Contains(out.String(), `"import"`) || strings.Contains(out.String(), "Import data") || strings.Contains(out.String(), "Sync all resources") {
			t.Fatalf("%v advertises retirement: %s", args, out.String())
		}
	}
	root := newRootCmd(&rootFlags{})
	root.SetOut(&bytes.Buffer{})
	root.SetErr(&bytes.Buffer{})
	root.SetArgs([]string{"api", "import", "--json"})
	if err := root.Execute(); err == nil {
		t.Fatal("api import still accepted")
	}
}
