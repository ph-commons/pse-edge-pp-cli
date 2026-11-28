// Copyright 2026 Nestor G Pestelos Jr and contributors. Licensed under Apache-2.0. See LICENSE.

package cli

import (
	"context"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ph-commons/pse-edge-pp-cli/internal/client"
	"github.com/ph-commons/pse-edge-pp-cli/internal/config"
	"github.com/ph-commons/pse-edge-pp-cli/internal/psecal"
	"github.com/ph-commons/pse-edge-pp-cli/internal/store"
	"github.com/spf13/cobra"
)

type quoteTransport func(*http.Request) (*http.Response, error)

func (f quoteTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func quoteFixture(t *testing.T, stamp, volume, mirror string, state psecal.State) *quoteRow {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "data.db")
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.EnsurePSEEdgeTables(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertPSECompanies(context.Background(), []store.PSECompanyRow{{CmpyID: 34, SecurityID: 320, Symbol: "AT"}}); err != nil {
		t.Fatal(err)
	}
	db.Close()
	body := `<span>As of ` + stamp + `</span><table><tr><th>Last Traded Price</th><td>12.74</td></tr><tr><th>Change(% Change)</th><td>up 0.54 (4.43%)</td></tr><tr><th>Volume</th><td>` + volume + `</td></tr></table>`
	if stamp == "fail" {
		body = "fail"
	}
	c := client.New(&config.Config{}, 0, 0)
	c.NoCache = true
	c.HTTPClient.Transport = quoteTransport(func(r *http.Request) (*http.Response, error) {
		text := body
		if r.URL.Host == "phisix-api3.appspot.com" {
			text = mirror
		}
		if text == "fail" {
			return &http.Response{StatusCode: 404, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("not found")), Request: r}, nil
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(text)), Request: r}, nil
	})
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	cmd.SetErr(io.Discard)
	row, err := fetchQuote(cmd, &rootFlags{}, c, dbPath, "AT", state)
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func TestQuoteDoesNotInventDate(t *testing.T) {
	state := psecal.State{LastCompleted: "2026-07-27", TradingDay: true, Phase: "post-close"}
	for _, tc := range []struct{ name, stamp, want string }{
		{"old", "Jul 24, 2026 02:50 PM", "2026-07-24"},
		{"unknown", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := quoteFixture(t, tc.stamp, "100", "fail", state)
			if row.AsOf != tc.want || !row.Stale {
				t.Fatalf("as_of=%q stale=%v; want %q, true", row.AsOf, row.Stale, tc.want)
			}
		})
	}
}

func TestQuoteFieldProvenance(t *testing.T) {
	mirror := `{"as_of":"2026-07-27T00:00:00+08:00","stocks":[{"symbol":"AT","price":{"amount":13},"volume":999,"percentChange":4}]}`
	state := psecal.State{LastCompleted: "2026-07-27", TradingDay: true, Phase: "post-close"}
	for _, tc := range []struct {
		name, volume, wantDate, wantVolumeSource string
		stale                                    bool
		volumeValue                              float64
	}{
		{"edge_all_fields", "100", "2026-07-27", "edge", false, 100},
		{"undated_mirror_volume", "", "", "phisix", true, 999},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := quoteFixture(t, "Jul 27, 2026 04:01 PM", tc.volume, mirror, state)
			if row.AsOf != tc.wantDate || row.Stale != tc.stale {
				t.Fatalf("date=%q stale=%v", row.AsOf, row.Stale)
			}
			if row.Volume == nil || *row.Volume != tc.volumeValue || row.FieldSources["volume"] != tc.wantVolumeSource || row.FieldSources["close"] != "edge" {
				t.Fatalf("wrong field selection: %+v", row)
			}
			if !row.Divergence || row.Source != "edge+phisix" || row.SourceAsOf["phisix"] != "" || row.SessionLastCompleted != state.LastCompleted {
				t.Fatalf("wrong provenance: %+v", row)
			}
		})
	}
}

func TestQuoteProvisionalAndClosedSession(t *testing.T) {
	for _, tc := range []struct {
		name  string
		state psecal.State
	}{
		{"pre_close", psecal.State{LastCompleted: "2026-07-24", TradingDay: true, Phase: "open"}},
		{"closed_unknown", psecal.State{LastCompleted: "2026-07-24"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := quoteFixture(t, "", "100", "fail", tc.state)
			if !row.Stale || row.AsOf != "" || !strings.Contains(row.Note, "unknown") {
				t.Fatalf("wrong freshness: %+v", row)
			}
			if !tc.state.TradingDay && !strings.Contains(row.Note, "closed-session") {
				t.Fatal(row.Note)
			}
		})
	}
}

func TestQuoteMirrorOnlyAndSparse(t *testing.T) {
	state := psecal.State{LastCompleted: "2026-07-27", TradingDay: true, Phase: "post-close"}
	row := quoteFixture(t, "fail", "", `{"stocks":[{"symbol":"AT","price":{"amount":12.74}}]}`, state)
	if row.Source != "phisix" || row.AsOf != "" || !row.Stale || row.Volume != nil || row.ChangePct != nil || len(row.FieldSources) != 1 || row.FieldSources["close"] != "phisix" {
		t.Fatalf("wrong sparse mirror: %+v", row)
	}
	row = quoteFixture(t, "Jul 27, 2026 04:01 PM", "100", `{"stocks":[{"symbol":"OTHER","price":{"amount":99},"volume":999}]}`, state)
	if row.Source != "edge" || row.Divergence || row.AsOf != state.LastCompleted {
		t.Fatalf("accepted wrong symbol: %+v", row)
	}
}

func TestQuoteDatedPreCloseRemainsProvisional(t *testing.T) {
	state := psecal.State{LastCompleted: "2026-07-24", TradingDay: true, Phase: "open"}
	row := quoteFixture(t, "Jul 24, 2026 04:01 PM", "100", "fail", state)
	if row.AsOf != state.LastCompleted || !row.Stale {
		t.Fatalf("provisional date: %+v", row)
	}
}
