// Package fx loads the euro foreign exchange reference rate of the European Central Bank and converts amounts between
// EUR and USD. The rate is "for information purposes only" (ECB); converted amounts are always marked as such by the
// callers. Load never fails: without network it answers from the disk cache or from a built-in dated rate.
package fx

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/moveinfra/costmap/internal/model"
)

// ECBURL is the daily reference rate file published by the European Central Bank on working days.
const ECBURL = "https://www.ecb.europa.eu/stats/eurofxref/eurofxref-daily.xml"

// Sources reported in Rates.Source.
const (
	SourceECB     = "ECB reference rate"
	SourceCached  = "ECB reference rate (cached)"
	SourceBuiltIn = "ECB reference rate (built in)"
)

const (
	// builtInRate is the ECB reference rate of builtInDate, read from ECBURL when this file was written. It is used
	// only when there is neither network nor a cached rate.
	builtInRate = 1.0957
	builtInDate = "2026-11-27"

	cacheFile    = "fx-ecb.json"
	refreshAfter = 6 * time.Hour // a cached rate younger than this is used without asking the ECB again
	staleDays    = 7             // a rate dated more than this many days ago is stale
	maxBody      = 1 << 20
	dateLayout   = "2006-01-02"
	minRate      = 0.2 // sanity bounds for USD per EUR; anything outside is treated as a broken answer
	maxRate      = 5.0
)

// Rates is the EUR/USD rate in use.
type Rates struct {
	USDPerEUR float64 // US dollars for one euro
	Date      string  // date of the rate, YYYY-MM-DD
	Stale     bool    // the rate is older than 7 days, or it could not be refreshed and comes from a fallback
	Source    string  // one of the Source constants
}

// Loader loads the rate. The zero value asks the ECB, uses no cache and the system clock; Load fills in CacheDir.
// Tests set URL, Client and Now.
type Loader struct {
	URL      string           // default ECBURL
	Client   *http.Client     // default: a client with a 10 second timeout
	Now      func() time.Time // default time.Now
	CacheDir string           // directory of the cache file; empty disables the cache
}

// Load returns the ECB daily reference rate. It reads the cache in cacheDir first and asks the ECB only when the
// cached rate was fetched more than six hours ago. When the ECB cannot be reached it falls back to the cached rate
// and then to a built-in dated rate, both with Stale set. It never fails.
func Load(ctx context.Context, cacheDir string) Rates {
	return Loader{CacheDir: cacheDir}.Load(ctx)
}

type cached struct {
	USDPerEUR float64 `json:"usd_per_eur"`
	Date      string  `json:"date"`
	Fetched   string  `json:"fetched"` // RFC 3339
}

// Load is Load with the loader's settings.
func (l Loader) Load(ctx context.Context) Rates {
	if ctx == nil {
		ctx = context.Background()
	}
	now := time.Now
	if l.Now != nil {
		now = l.Now
	}
	t := now().UTC()

	c, haveCache := l.readCache()
	if haveCache {
		if fetched, err := time.Parse(time.RFC3339, c.Fetched); err == nil {
			if age := t.Sub(fetched); age >= 0 && age < refreshAfter {
				return Rates{USDPerEUR: c.USDPerEUR, Date: c.Date, Stale: olderThan(c.Date, t, staleDays), Source: SourceCached}
			}
		}
	}

	rate, date, err := l.fetch(ctx)
	if err == nil {
		l.writeCache(cached{USDPerEUR: rate, Date: date, Fetched: t.Format(time.RFC3339)})
		return Rates{USDPerEUR: rate, Date: date, Stale: olderThan(date, t, staleDays), Source: SourceECB}
	}
	if haveCache {
		return Rates{USDPerEUR: c.USDPerEUR, Date: c.Date, Stale: true, Source: SourceCached}
	}
	return Rates{USDPerEUR: builtInRate, Date: builtInDate, Stale: true, Source: SourceBuiltIn}
}

// olderThan reports whether the calendar date is more than days days before now (UTC).
func olderThan(date string, now time.Time, days int) bool {
	d, err := time.Parse(dateLayout, date)
	if err != nil {
		return true
	}
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	return today.Sub(d) > time.Duration(days)*24*time.Hour
}

func validRate(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= minRate && v <= maxRate
}

type envelope struct {
	Days []struct {
		Time  string `xml:"time,attr"`
		Rates []struct {
			Currency string `xml:"currency,attr"`
			Rate     string `xml:"rate,attr"`
		} `xml:"Cube"`
	} `xml:"Cube>Cube"`
}

// Parse reads the ECB reference rate XML and returns the USD rate of the first day in it and that day's date.
func Parse(r io.Reader) (usdPerEUR float64, date string, err error) {
	var env envelope
	if err := xml.NewDecoder(io.LimitReader(r, maxBody)).Decode(&env); err != nil {
		return 0, "", fmt.Errorf("fx: read ECB rates: %w", err)
	}
	for _, day := range env.Days {
		for _, c := range day.Rates {
			if c.Currency != "USD" {
				continue
			}
			v, perr := strconv.ParseFloat(strings.TrimSpace(c.Rate), 64)
			if perr != nil || !validRate(v) {
				return 0, "", fmt.Errorf("fx: ECB rates: unusable USD rate %q", c.Rate)
			}
			if _, perr := time.Parse(dateLayout, day.Time); perr != nil {
				return 0, "", fmt.Errorf("fx: ECB rates: unusable date %q", day.Time)
			}
			return v, day.Time, nil
		}
	}
	return 0, "", errors.New("fx: ECB rates: no USD rate in the file")
}

func (l Loader) fetch(ctx context.Context) (float64, string, error) {
	url := l.URL
	if url == "" {
		url = ECBURL
	}
	client := l.Client
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, "", fmt.Errorf("fx: build request: %w", err)
	}
	req.Header.Set("User-Agent", "costmap")
	resp, err := client.Do(req)
	if err != nil {
		return 0, "", fmt.Errorf("fx: fetch ECB rates: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, "", fmt.Errorf("fx: fetch ECB rates: status %d", resp.StatusCode)
	}
	return Parse(resp.Body)
}

func (l Loader) readCache() (cached, bool) {
	if l.CacheDir == "" {
		return cached{}, false
	}
	b, err := os.ReadFile(filepath.Join(l.CacheDir, cacheFile))
	if err != nil {
		return cached{}, false
	}
	var c cached
	if err := json.Unmarshal(b, &c); err != nil || !validRate(c.USDPerEUR) {
		return cached{}, false
	}
	if _, err := time.Parse(dateLayout, c.Date); err != nil {
		return cached{}, false
	}
	return c, true
}

// writeCache stores the rate. A cache that cannot be written is not an error: the next run asks the ECB again.
func (l Loader) writeCache(c cached) {
	if l.CacheDir == "" {
		return
	}
	if err := os.MkdirAll(l.CacheDir, 0o700); err != nil {
		return
	}
	b, err := json.Marshal(c)
	if err != nil {
		return
	}
	tmp, err := os.CreateTemp(l.CacheDir, cacheFile+".*")
	if err != nil {
		return
	}
	name := tmp.Name()
	_, werr := tmp.Write(b)
	cerr := tmp.Close()
	if werr != nil || cerr != nil || os.Chmod(name, 0o600) != nil {
		os.Remove(name)
		return
	}
	if err := os.Rename(name, filepath.Join(l.CacheDir, cacheFile)); err != nil {
		os.Remove(name)
	}
}

// Convert converts an amount between EUR and USD, rounding half away from zero to a whole micro-unit. The same
// currency on both sides returns the input unchanged. ok is false for any other pair, for a rate that is not set and
// for a result that does not fit.
func (r Rates) Convert(m model.Micros, from, to string) (model.Micros, bool) {
	from = strings.ToUpper(strings.TrimSpace(from))
	to = strings.ToUpper(strings.TrimSpace(to))
	if from == to {
		return m, true
	}
	if !validRate(r.USDPerEUR) {
		return 0, false
	}
	// The exact decimal form of the rate keeps the arithmetic in integers.
	rate, ok := new(big.Rat).SetString(strconv.FormatFloat(r.USDPerEUR, 'f', -1, 64))
	if !ok || rate.Sign() <= 0 {
		return 0, false
	}
	num, den := new(big.Int), new(big.Int)
	switch {
	case from == "EUR" && to == "USD":
		num.Mul(big.NewInt(int64(m)), rate.Num())
		den.Set(rate.Denom())
	case from == "USD" && to == "EUR":
		num.Mul(big.NewInt(int64(m)), rate.Denom())
		den.Set(rate.Num())
	default:
		return 0, false
	}
	q := roundHalfAway(num, den)
	if !q.IsInt64() {
		return 0, false
	}
	return model.Micros(q.Int64()), true
}

// roundHalfAway returns num/den rounded half away from zero. den must be positive.
func roundHalfAway(num, den *big.Int) *big.Int {
	neg := num.Sign() < 0
	a := new(big.Int).Abs(num)
	a.Mul(a, big.NewInt(2)).Add(a, den)
	a.Quo(a, new(big.Int).Mul(den, big.NewInt(2)))
	if neg {
		a.Neg(a)
	}
	return a
}
