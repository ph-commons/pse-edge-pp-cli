// Copyright 2026 Nestor G Pestelos Jr and contributors. Licensed under Apache-2.0. See LICENSE.
// Hand-authored porcelain: dual-source EOD quote (PSE Edge stockData.do +
// phisix fast path) with as-of/stale discipline and cross-source
// divergence detection. Registered via the registerNovelCommand hook.

// pp:data-source live

package cli

import (
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ph-commons/pse-edge-pp-cli/internal/client"
	"github.com/ph-commons/pse-edge-pp-cli/internal/psecal"
	"github.com/ph-commons/pse-edge-pp-cli/internal/pseedge"
	"github.com/spf13/cobra"
)

// phisixStockURL is the community phisix mirror (unknown-operator redeploy;
// optional fast path only — edge is first-party and wins on conflict).
const phisixStockURL = "https://phisix-api3.appspot.com/stocks/%s.json"

// quoteRow is one per-symbol quote. Nullable numerics are pointers so a
// closed session serves explicit nulls, never zeros.
type quoteRow struct {
	Symbol               string            `json:"symbol"`
	Name                 string            `json:"name"`
	Close                *float64          `json:"close"`
	Change               *float64          `json:"change"`
	ChangePct            *float64          `json:"change_pct"`
	Open                 *float64          `json:"open"`
	High                 *float64          `json:"high"`
	Low                  *float64          `json:"low"`
	PrevClose            *float64          `json:"prev_close"`
	Volume               *float64          `json:"volume"`
	Value                *float64          `json:"value"`
	MarketCap            *float64          `json:"market_cap"`
	AsOf                 string            `json:"as_of"`
	SessionLastCompleted string            `json:"session_last_completed"`
	SourceAsOf           map[string]string `json:"source_as_of"`
	FieldSources         map[string]string `json:"field_sources"`
	Stale                bool              `json:"stale"`
	Source               string            `json:"source"`
	Divergence           bool              `json:"divergence"`
	Note                 string            `json:"note,omitempty"`
}

// phisixResponse is the phisix stocks/{SYM}.json shape. as_of is a
// synthetic midnight stamp and deliberately ignored for dating.
type phisixResponse struct {
	Stocks []struct {
		Name  string `json:"name"`
		Price struct {
			Amount *float64 `json:"amount"`
		} `json:"price"`
		Volume *float64 `json:"volume"`
		Symbol string   `json:"symbol"`
	} `json:"stocks"`
}

func init() {
	registerNovelCommand(func(root *cobra.Command, flags *rootFlags) {
		root.AddCommand(newQuoteCmd(flags))
	})
}

func newQuoteCmd(flags *rootFlags) *cobra.Command {
	var dbPath string

	cmd := &cobra.Command{
		Use:   "quote <symbol> [symbol...]",
		Short: "Dual-source EOD quote per ticker: close/change/volume with as-of date, staleness, and edge-vs-phisix divergence flag",
		Long: `Use this command for the latest end-of-day quote of one or more tickers.
Do NOT use it for ranged history ('history') or window performance ('drift').

Two sources are consulted per symbol and merged:

  edge    companyPage/stockData.do — first-party; preferred for OHLC,
          value traded, and market cap (and for close on conflict)
  phisix  phisix-api3.appspot.com — community fast path for
          close/percent-change/volume

Either source may fail alone (the row's source field says which answered);
both failing is a hard typed error. When both serve a close and they differ
by more than 0.01, divergence:true is set, a warning goes to stderr, and
the edge close wins. EDGE is preferred for every numeric field it provides.
field_sources identifies each returned numeric field's source. source_as_of
contains source snapshot dates (not individual trade dates); phisix is undated.
as_of is the common known snapshot date of the returned numeric fields, or
an empty string if any field is undated. session_last_completed is only the
calendar expectation. Unknown or unexpected dates and pre-close quotes are
stale; a page date alone does not prove a completed end-of-day trade.
A blank edge change cell on a non-trading day is served as explicit
nulls with a "closed-session" note, never zeros. A direction-only change
cell keeps the edge leg and serves null change/change_pct; a numeric
change_pct is never emitted beside a null change.`,
		Example: `  pse-edge-pp-cli quote AT --json
  pse-edge-pp-cli quote AT GTCAP HTI --json --select symbol,close`,
		Annotations: map[string]string{"mcp:read-only": "true"},
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return cmd.Help()
			}
			if dryRunOK(flags) {
				return nil
			}
			c, err := flags.newClient()
			if err != nil {
				return err
			}
			c.NoCache = true
			if dbPath == "" {
				dbPath = defaultDBPath("pse-edge-pp-cli")
			}

			state := psecal.SessionState(time.Now())
			// Dedup while preserving caller order.
			syms := make([]string, 0, len(args))
			seen := map[string]bool{}
			for _, arg := range args {
				sym := strings.ToUpper(strings.TrimSpace(arg))
				if sym == "" || seen[sym] {
					continue
				}
				seen[sym] = true
				syms = append(syms, sym)
			}
			// Parallelize multi-ticker quotes (each symbol still dual-sources
			// edge+phisix concurrently inside fetchQuote). Cap workers so a
			// long list cannot open unbounded connections to EDGE.
			const maxQuoteWorkers = 6
			type result struct {
				row *quoteRow
				err error
			}
			results := make([]result, len(syms))
			sem := make(chan struct{}, maxQuoteWorkers)
			var wg sync.WaitGroup
			for i, sym := range syms {
				wg.Add(1)
				go func(i int, sym string) {
					defer wg.Done()
					sem <- struct{}{}
					defer func() { <-sem }()
					row, err := fetchQuote(cmd, flags, c, dbPath, sym, state)
					results[i] = result{row: row, err: err}
				}(i, sym)
			}
			wg.Wait()
			rows := make([]quoteRow, 0, len(syms))
			for _, r := range results {
				if r.err != nil {
					return r.err
				}
				rows = append(rows, *r.row)
			}
			return printJSONFiltered(cmd.OutOrStdout(), rows, flags)
		},
	}
	cmd.Flags().StringVar(&dbPath, "db", "", "SQLite database file path for symbol resolution (default: resolved data directory data.db)")
	return cmd
}

// fetchQuote resolves one symbol and merges the edge and phisix answers.
func fetchQuote(cmd *cobra.Command, flags *rootFlags, c *client.Client, dbPath, sym string, state psecal.State) (*quoteRow, error) {
	rc, err := resolvePSECompany(cmd.Context(), cmd, flags, dbPath, sym)
	if err != nil {
		return nil, err
	}

	row := &quoteRow{
		Symbol:               rc.Symbol,
		Name:                 rc.Name,
		SessionLastCompleted: state.LastCompleted,
		SourceAsOf:           map[string]string{},
		FieldSources:         map[string]string{},
		// Provisional before the close gate on a trading day.
		Stale: liveFetchStale(state),
	}

	// Each parallel leg gets private response metadata; the HTTP transport and
	// rate limiter remain shared. Never race on Client.lastContentType.
	var (
		snap      *pseedge.Snapshot
		edgeErr   error
		phisix    *phisixResponse
		phisixErr error
		mcap      *float64
		srcWG     sync.WaitGroup
	)
	srcWG.Add(2)
	go func() {
		defer srcWG.Done()
		reqCtx, cancel := boundCtx(cmd.Context(), flags)
		edgeClient := *c
		data, err := edgeClient.Get(reqCtx, stockDataPath, map[string]string{
			"cmpy_id":     strconv.Itoa(rc.CmpyID),
			"security_id": strconv.Itoa(rc.SecurityID),
		})
		cancel()
		if err != nil {
			edgeErr = err
			return
		}
		if s, err := pseedge.ParseStockData(string(data)); err != nil {
			edgeErr = err
		} else {
			snap = s
			mcap = pseedge.ParseMarketCap(string(data))
		}
	}()
	go func() {
		defer srcWG.Done()
		reqCtx, cancel := boundCtx(cmd.Context(), flags)
		mirrorClient := *c
		data, err := mirrorClient.Get(reqCtx, fmt.Sprintf(phisixStockURL, url.PathEscape(rc.Symbol)), nil)
		cancel()
		if err != nil {
			phisixErr = err
			return
		}
		var p phisixResponse
		if err := json.Unmarshal(data, &p); err != nil || len(p.Stocks) == 0 {
			phisixErr = fmt.Errorf("phisix %s: response has no stocks entry", rc.Symbol)
		} else {
			for i, stock := range p.Stocks {
				if strings.EqualFold(stock.Symbol, rc.Symbol) && stock.Price.Amount != nil {
					p.Stocks = p.Stocks[i : i+1]
					phisix = &p
					break
				}
			}
			if phisix == nil {
				phisixErr = fmt.Errorf("phisix %s: response has no matching priced stock", rc.Symbol)
			}
		}
	}()
	srcWG.Wait()

	if snap == nil && phisix == nil {
		return nil, apiErr(fmt.Errorf("quote %s: both sources failed — edge: %v; phisix: %v", rc.Symbol, edgeErr, phisixErr))
	}

	switch {
	case snap != nil && phisix != nil:
		row.Source = "edge+phisix"
	case snap != nil:
		row.Source = "edge"
		fmt.Fprintf(cmd.ErrOrStderr(), "warning: quote %s: phisix source failed (%v); serving edge only\n", rc.Symbol, phisixErr)
	default:
		row.Source = "phisix"
		fmt.Fprintf(cmd.ErrOrStderr(), "warning: quote %s: edge source failed (%v); serving phisix only\n", rc.Symbol, edgeErr)
	}

	// Only non-null returned numerics take part in provenance and dating.
	set := func(field string, target **float64, value *float64, source string) {
		if value != nil {
			*target = value
			row.FieldSources[field] = source
		}
	}
	if phisix != nil {
		row.SourceAsOf["phisix"] = "" // Mirror's synthetic stamp is not a snapshot date.
		s := phisix.Stocks[0]
		if row.Name == "" {
			row.Name = pseedge.CleanText(s.Name)
		}
		set("close", &row.Close, s.Price.Amount, "phisix")
		set("volume", &row.Volume, s.Volume, "phisix")
	}
	if snap != nil {
		row.SourceAsOf["edge"], _ = parseEdgeAsOfDate(snap.AsOf)
		if snap.Name != "" {
			row.Name = snap.Name
		}
		set("open", &row.Open, snap.Open, "edge")
		set("high", &row.High, snap.High, "edge")
		set("low", &row.Low, snap.Low, "edge")
		set("prev_close", &row.PrevClose, snap.PrevClose, "edge")
		set("value", &row.Value, snap.Value, "edge")
		set("market_cap", &row.MarketCap, mcap, "edge")
		set("volume", &row.Volume, snap.Volume, "edge")
		if snap.LastTradedPrice != nil {
			if row.Close != nil && math.Abs(*row.Close-*snap.LastTradedPrice) > 0.01 {
				row.Divergence = true
				fmt.Fprintf(cmd.ErrOrStderr(), "warning: quote %s: edge close %.4f vs phisix close %.4f diverge by more than 0.01; preferring edge\n", rc.Symbol, *snap.LastTradedPrice, *row.Close)
			}
			set("close", &row.Close, snap.LastTradedPrice, "edge")
		}
		set("change", &row.Change, snap.Change, "edge")
		set("change_pct", &row.ChangePct, snap.PctChange, "edge")
		if snap.Change == nil && snap.PctChange == nil && !snap.ChangeMagnitudeMissing {
			row.Note = "closed-session"
		}
	}
	enforceChangePair(row)
	if row.ChangePct == nil {
		delete(row.FieldSources, "change_pct")
	}
	if !state.TradingDay && row.Note == "" {
		row.Note = "closed-session"
	}

	unknown := len(row.FieldSources) == 0
	for _, source := range row.FieldSources {
		date := row.SourceAsOf[source]
		if date == "" {
			unknown = true
		}
		if row.AsOf == "" {
			row.AsOf = date
		} else if date != row.AsOf {
			unknown = true
		}
	}
	reason := ""
	if unknown {
		row.AsOf = ""
		row.Stale = true
		reason = "snapshot date unknown for one or more returned fields"
	} else if row.AsOf != state.LastCompleted {
		row.Stale = true
		reason = "source snapshot date " + row.AsOf + " differs from last completed session"
	}
	if reason != "" {
		if row.Note != "" {
			row.Note += "; "
		}
		row.Note += reason
	}

	return row, nil
}

// enforceChangePair keeps the change/change_pct pair consistent: a numeric
// change_pct is never served beside a null change, so a consumer can tell
// "unchanged" (both present) from "unknown" (both null) without inspecting
// the source field (issue #52).
func enforceChangePair(row *quoteRow) {
	if row.Change == nil {
		row.ChangePct = nil
	}
}

// parseEdgeAsOfDate extracts the calendar date from a stockData.do "As of"
// stamp like "Jul 27, 2026 02:50 PM".
func parseEdgeAsOfDate(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false
	}
	parts := strings.SplitN(raw, " ", 4)
	if len(parts) < 3 {
		return "", false
	}
	if t, err := time.Parse("Jan 2, 2006", strings.Join(parts[:3], " ")); err == nil {
		return t.Format("2006-01-02"), true
	}
	return "", false
}
