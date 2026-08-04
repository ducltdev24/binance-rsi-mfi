// Package report renders scan results as a table, JSON or CSV.
package report

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/ducltdev24/binance-rsi-mfi/internal/scanner"
)

// Format is an output encoding.
type Format string

const (
	Table Format = "table"
	JSON  Format = "json"
	CSV   Format = "csv"
)

// ParseFormat maps a CLI value to a Format.
func ParseFormat(s string) (Format, error) {
	switch Format(s) {
	case Table, JSON, CSV:
		return Format(s), nil
	default:
		return "", fmt.Errorf("unknown format %q (want table, json or csv)", s)
	}
}

// Meta is the scan context shown in the table header.
type Meta struct {
	Intervals  []string
	Thresholds scanner.Thresholds
	RSIPeriod  int
	MFIPeriod  int
	Smoothing  string
	Scanned    int
	StartedAt  time.Time
	Elapsed    time.Duration
}

// Render writes results in the requested format.
func Render(w io.Writer, format Format, results []scanner.Result, meta Meta) error {
	switch format {
	case JSON:
		return renderJSON(w, results, meta)
	case CSV:
		return renderCSV(w, results, meta)
	default:
		return renderTable(w, results, meta)
	}
}

func renderJSON(w io.Writer, results []scanner.Result, meta Meta) error {
	payload := struct {
		GeneratedAt time.Time          `json:"generated_at"`
		Intervals   []string           `json:"intervals"`
		Thresholds  scanner.Thresholds `json:"thresholds"`
		RSIPeriod   int                `json:"rsi_period"`
		MFIPeriod   int                `json:"mfi_period"`
		Smoothing   string             `json:"smoothing"`
		Scanned     int                `json:"pairs_scanned"`
		Matched     int                `json:"pairs_matched"`
		ElapsedMS   int64              `json:"elapsed_ms"`
		Results     []scanner.Result   `json:"results"`
	}{
		GeneratedAt: meta.StartedAt,
		Intervals:   meta.Intervals,
		Thresholds:  meta.Thresholds,
		RSIPeriod:   meta.RSIPeriod,
		MFIPeriod:   meta.MFIPeriod,
		Smoothing:   meta.Smoothing,
		Scanned:     meta.Scanned,
		Matched:     len(results),
		ElapsedMS:   meta.Elapsed.Milliseconds(),
		Results:     results,
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(payload)
}

func renderCSV(w io.Writer, results []scanner.Result, meta Meta) error {
	cw := csv.NewWriter(w)
	header := []string{"symbol", "base", "category", "market_cap", "market_cap_rank", "tier", "listed_at", "age", "price", "change_24h_pct", "quote_volume_24h", "bias", "confirmations", "score"}
	for _, iv := range meta.Intervals {
		header = append(header, iv+"_rsi", iv+"_mfi", iv+"_signal")
	}
	if err := cw.Write(header); err != nil {
		return err
	}

	for _, r := range results {
		row := []string{
			r.Symbol,
			r.Base,
			r.Category.String(),
			strconv.FormatFloat(r.MarketCap, 'f', 0, 64),
			strconv.Itoa(r.MarketCapRank),
			r.Tier.String(),
			formatDate(r.ListedAt),
			r.Age.String(),
			strconv.FormatFloat(r.Price, 'f', -1, 64),
			strconv.FormatFloat(r.ChangePct, 'f', 2, 64),
			strconv.FormatFloat(r.QuoteVolume, 'f', 0, 64),
			string(r.Bias),
			strconv.Itoa(r.Confirmations),
			strconv.Itoa(r.Score),
		}
		byInterval := make(map[string]scanner.IntervalResult, len(r.Intervals))
		for _, iv := range r.Intervals {
			byInterval[iv.Interval] = iv
		}
		for _, name := range meta.Intervals {
			iv, ok := byInterval[name]
			if !ok || iv.Err != "" {
				status := "error"
				if ok && iv.Insufficient {
					status = "insufficient_data"
				}
				row = append(row, "", "", status)
				continue
			}
			row = append(row,
				strconv.FormatFloat(iv.RSI, 'f', 2, 64),
				strconv.FormatFloat(iv.MFI, 'f', 2, 64),
				iv.Signal.Label,
			)
		}
		if err := cw.Write(row); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

func renderTable(w io.Writer, results []scanner.Result, meta Meta) error {
	fmt.Fprintf(w, "Binance %s scan  |  RSI(%d,%s) %.0f/%.0f  MFI(%d) %.0f/%.0f  |  intervals: %s\n",
		meta.StartedAt.Format("2006-01-02 15:04:05"),
		meta.RSIPeriod, meta.Smoothing, meta.Thresholds.RSILow, meta.Thresholds.RSIHigh,
		meta.MFIPeriod, meta.Thresholds.MFILow, meta.Thresholds.MFIHigh,
		strings.Join(meta.Intervals, ", "))
	fmt.Fprintf(w, "%d pair(s) scanned in %s, %d matched\n\n", meta.Scanned, meta.Elapsed.Round(time.Millisecond), len(results))

	if len(results) == 0 {
		fmt.Fprintln(w, "No pair matched the current filters.")
		return nil
	}

	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	head := []string{"#", "PAIR", "SECTOR", "MCAP", "TIER", "LISTED", "AGE", "PRICE", "24H%", "VOL24H", "BIAS", "HITS"}
	for _, iv := range meta.Intervals {
		head = append(head, iv+" RSI/MFI")
	}
	fmt.Fprintln(tw, strings.Join(head, "\t"))
	fmt.Fprintln(tw, strings.Repeat("-\t", len(head)))

	for i, r := range results {
		row := []string{
			strconv.Itoa(i + 1),
			r.Symbol,
			r.Category.String(),
			formatMarketCap(r.MarketCap),
			r.Tier.String(),
			formatDate(r.ListedAt),
			r.Age.String(),
			formatPrice(r.Price),
			fmt.Sprintf("%+.2f", r.ChangePct),
			formatVolume(r.QuoteVolume),
			string(r.Bias),
			fmt.Sprintf("%d/%d", r.Confirmations, len(meta.Intervals)),
		}
		byInterval := make(map[string]scanner.IntervalResult, len(r.Intervals))
		for _, iv := range r.Intervals {
			byInterval[iv.Interval] = iv
		}
		for _, name := range meta.Intervals {
			row = append(row, formatCell(byInterval[name]))
		}
		fmt.Fprintln(tw, strings.Join(row, "\t"))
	}
	if err := tw.Flush(); err != nil {
		return err
	}

	fmt.Fprintln(w, "\nLegend: value is RSI/MFI on that interval.")
	fmt.Fprintln(w, "  L  = oversold (long bias)      L! = RSI and MFI both oversold")
	fmt.Fprintln(w, "  S  = overbought (short bias)   S! = RSI and MFI both overbought")
	fmt.Fprintln(w, "  n/a = pair too newly listed for that interval")
	fmt.Fprintln(w, "  err = candles could not be fetched")
	fmt.Fprintln(w, "\nThis is indicator output, not trading advice.")
	return nil
}

func formatCell(iv scanner.IntervalResult) string {
	switch {
	case iv.Insufficient:
		return "n/a"
	case iv.Interval == "" || iv.Err != "":
		return "err"
	}
	mark := ""
	switch iv.Signal.Direction {
	case scanner.Long:
		mark = " L"
	case scanner.Short:
		mark = " S"
	}
	if mark != "" && iv.Signal.Strength >= 2 {
		mark += "!"
	}
	return fmt.Sprintf("%.1f/%.1f%s", iv.RSI, iv.MFI, mark)
}

func formatPrice(p float64) string {
	switch {
	case p >= 1000:
		return strconv.FormatFloat(p, 'f', 2, 64)
	case p >= 1:
		return strconv.FormatFloat(p, 'f', 4, 64)
	case p >= 0.01:
		return strconv.FormatFloat(p, 'f', 5, 64)
	default:
		return strconv.FormatFloat(p, 'f', 8, 64)
	}
}

func formatDate(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.UTC().Format("2006-01-02")
}

func formatMarketCap(v float64) string {
	if v <= 0 {
		return "-"
	}
	if v >= 1e12 {
		return fmt.Sprintf("%.2fT", v/1e12)
	}
	return formatVolume(v)
}

func formatVolume(v float64) string {
	switch {
	case v >= 1e9:
		return fmt.Sprintf("%.2fB", v/1e9)
	case v >= 1e6:
		return fmt.Sprintf("%.1fM", v/1e6)
	case v >= 1e3:
		return fmt.Sprintf("%.1fK", v/1e3)
	default:
		return strconv.FormatFloat(v, 'f', 0, 64)
	}
}
