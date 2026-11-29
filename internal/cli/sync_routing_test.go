// Copyright 2026 Nestor G Pestelos Jr and contributors. Licensed under Apache-2.0. See LICENSE.
package cli

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func TestSyncDefaultRouting(t *testing.T) {
	for _, args := range [][]string{
		{"sync"}, {"sync", "--json"}, {"sync", "--agent"}, {"sync", "--no-learn"},
		{"sync", "--timeout", "2s", "--no-cache"}, {"sync", "--db", "custom.db", "--since", "7d", "--json"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			t.Setenv("PSE_EDGE_HOME", t.TempDir())
			t.Setenv("PSE_EDGE_NO_LEARN", "true")
			var flags rootFlags
			root := newRootCmd(&flags)
			cmd, _, _ := root.Find([]string{"sync"})
			market, _, _ := root.Find([]string{"sync", "market"})
			called := false
			market.RunE = func(live *cobra.Command, _ []string) error {
				called = true
				if live != cmd || live.Context().Value("routing") != "present" {
					t.Fatal("execution context lost")
				}
				db, _ := market.Flags().GetString("db")
				since, _ := market.Flags().GetString("since")
				if strings.Contains(strings.Join(args, " "), "custom.db") {
					if db != "custom.db" || since != "7d" {
						t.Fatalf("forwarded db=%q since=%q", db, since)
					}
				} else if db != "" || since != "30d" {
					t.Fatalf("defaults changed: db=%q since=%q", db, since)
				}
				fmt.Fprintln(live.OutOrStdout(), "market handler ran")
				return nil
			}
			var out bytes.Buffer
			root.SetOut(&out)
			root.SetErr(&bytes.Buffer{})
			root.SetArgs(args)
			if err := root.ExecuteContext(context.WithValue(context.Background(), "routing", "present")); err != nil {
				t.Fatal(err)
			}
			if !called || !strings.Contains(out.String(), "market handler ran") {
				t.Fatal("default market sync was skipped")
			}
		})
	}
}

func TestSyncExplicitResourcesKeepGenericPath(t *testing.T) {
	t.Setenv("PSE_EDGE_HOME", t.TempDir())
	t.Setenv("PSE_EDGE_NO_LEARN", "true")
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests++; fmt.Fprint(w, `[]`) }))
	defer srv.Close()
	t.Setenv("PSE_EDGE_BASE_URL", srv.URL)
	root := newRootCmd(&rootFlags{})
	market, _, _ := root.Find([]string{"sync", "market"})
	market.RunE = func(*cobra.Command, []string) error { t.Fatal("explicit resources reached market"); return nil }
	root.SetOut(&bytes.Buffer{})
	root.SetErr(&bytes.Buffer{})
	root.SetArgs([]string{"sync", "--resources", "companies", "--full", "--concurrency", "1", "--db", filepath.Join(t.TempDir(), "generic.db"), "--json"})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	if requests == 0 {
		t.Fatal("generic resource sync not executed")
	}
}

func TestSyncProfileRoutingAndPrecedence(t *testing.T) {
	for _, override := range []bool{false, true} {
		t.Run(fmt.Sprint(override), func(t *testing.T) {
			t.Setenv("PSE_EDGE_HOME", t.TempDir())
			t.Setenv("PSE_EDGE_NO_LEARN", "true")
			profile := Profile{Name: "market", Values: map[string]string{"db": "profile.db", "since": "7d"}}
			if err := saveProfileStore(&profileStore{Profiles: map[string]Profile{"market": profile}}); err != nil {
				t.Fatal(err)
			}
			root := newRootCmd(&rootFlags{})
			market, _, _ := root.Find([]string{"sync", "market"})
			called := false
			market.RunE = func(*cobra.Command, []string) error {
				called = true
				db, _ := market.Flags().GetString("db")
				since, _ := market.Flags().GetString("since")
				wantDB, wantSince := "profile.db", "7d"
				if override {
					wantDB, wantSince = "override.db", "3d"
				}
				if db != wantDB || since != wantSince {
					t.Fatalf("db=%q since=%q", db, since)
				}
				return nil
			}
			args := []string{"sync", "--profile", "market", "--json"}
			if override {
				args = append(args, "--db", "override.db", "--since", "3d")
			}
			root.SetOut(&bytes.Buffer{})
			root.SetErr(&bytes.Buffer{})
			root.SetArgs(args)
			if err := root.Execute(); err != nil {
				t.Fatal(err)
			}
			if !called {
				t.Fatal("profile prevented market routing")
			}
		})
	}
}

func TestSyncProfileResourcesKeepGenericPath(t *testing.T) {
	t.Setenv("PSE_EDGE_HOME", t.TempDir())
	t.Setenv("PSE_EDGE_NO_LEARN", "true")
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests++; fmt.Fprint(w, `[]`) }))
	defer srv.Close()
	t.Setenv("PSE_EDGE_BASE_URL", srv.URL)
	db := filepath.Join(t.TempDir(), "profile-generic.db")
	profile := Profile{Name: "generic", Values: map[string]string{"resources": "companies", "db": db}}
	if err := saveProfileStore(&profileStore{Profiles: map[string]Profile{"generic": profile}}); err != nil {
		t.Fatal(err)
	}
	root := newRootCmd(&rootFlags{})
	market, _, _ := root.Find([]string{"sync", "market"})
	market.RunE = func(*cobra.Command, []string) error { t.Fatal("profile resources reached market"); return nil }
	root.SetOut(&bytes.Buffer{})
	root.SetErr(&bytes.Buffer{})
	root.SetArgs([]string{"sync", "--profile", "generic", "--json"})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	if requests == 0 {
		t.Fatal("profile resource not synced")
	}
}

func TestSyncRejectsInvalidMarketOptionsBeforeIO(t *testing.T) {
	for _, args := range [][]string{{"--resources", ""}, {"--full"}, {"--concurrency", "2"}, {"--max-pages", "1"}, {"--no-prune"}, {"--latest-only"}, {"--strict"}, {"--param", "x=y"}, {"--resource-param", "companies:x=y"}, {"--global-param", "x=y"}, {"--since", "invalid"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("PSE_EDGE_HOME", home)
			t.Setenv("PSE_EDGE_NO_LEARN", "true")
			root := newRootCmd(&rootFlags{})
			root.SetOut(&bytes.Buffer{})
			root.SetErr(&bytes.Buffer{})
			root.SetArgs(append([]string{"sync", "--json"}, args...))
			err := root.Execute()
			if err == nil || ExitCode(err) != 2 {
				t.Fatalf("expected usage error, got %v", err)
			}
			if _, err := os.Stat(filepath.Join(home, "data")); !os.IsNotExist(err) {
				t.Fatalf("unexpected store I/O: %v", err)
			}
		})
	}
}
