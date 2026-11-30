package fx

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moveinfra/costmap/internal/model"
)

const sampleXML = `<?xml version="1.0" encoding="UTF-8"?>
<gesmes:Envelope xmlns:gesmes="http://www.gesmes.org/xml/2002-08-01" xmlns="http://www.ecb.int/vocabulary/2002-08-01/eurofxref">
	<gesmes:subject>Reference rates</gesmes:subject>
	<gesmes:Sender>
		<gesmes:name>European Central Bank</gesmes:name>
	</gesmes:Sender>
	<Cube>
		<Cube time='2026-11-27'>
			<Cube currency='JPY' rate='174.81'/>
			<Cube currency='USD' rate='1.0850'/>
			<Cube currency='GBP' rate='0.83504'/>
		</Cube>
	</Cube>
</gesmes:Envelope>`

func TestParse(t *testing.T) {
	tests := []struct {
		name     string
		in       string
		wantRate float64
		wantDate string
		wantErr  bool
	}{
		{"sample", sampleXML, 1.0850, "2026-11-27", false},
		{"no usd", strings.Replace(sampleXML, "USD", "XXX", 1), 0, "", true},
		{"bad rate", strings.Replace(sampleXML, "1.0850", "abc", 1), 0, "", true},
		{"zero rate", strings.Replace(sampleXML, "1.0850", "0", 1), 0, "", true},
		{"negative rate", strings.Replace(sampleXML, "1.0850", "-1.1", 1), 0, "", true},
		{"absurd rate", strings.Replace(sampleXML, "1.0850", "1085.0", 1), 0, "", true},
		{"bad date", strings.Replace(sampleXML, "2026-11-27", "yesterday", 1), 0, "", true},
		{"not xml", "<html><body>Service unavailable", 0, "", true},
		{"empty", "", 0, "", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rate, date, err := Parse(strings.NewReader(tc.in))
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if rate != tc.wantRate || date != tc.wantDate {
				t.Fatalf("got %v %q, want %v %q", rate, date, tc.wantRate, tc.wantDate)
			}
		})
	}
}

func at(s string) func() time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return func() time.Time { return t }
}

func server(t *testing.T, status int, body string, hits *int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(hits, 1)
		if r.Method != http.MethodGet {
			t.Errorf("method %s, want GET", r.Method)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestLoadFetchesAndCaches(t *testing.T) {
	var hits int32
	srv := server(t, 200, sampleXML, &hits)
	dir := filepath.Join(t.TempDir(), "cache")
	l := Loader{URL: srv.URL, Client: srv.Client(), CacheDir: dir, Now: at("2026-11-29T10:00:00Z")}

	got := l.Load(context.Background())
	want := Rates{USDPerEUR: 1.0850, Date: "2026-11-27", Stale: false, Source: SourceECB}
	if got != want {
		t.Fatalf("first load = %+v, want %+v", got, want)
	}
	fi, err := os.Stat(filepath.Join(dir, cacheFile))
	if err != nil {
		t.Fatalf("cache file: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("cache file mode %v, want 0600", fi.Mode().Perm())
	}
	if di, _ := os.Stat(dir); di.Mode().Perm() != 0o700 {
		t.Errorf("cache dir mode %v, want 0700", di.Mode().Perm())
	}

	// Within six hours the cache answers without a request.
	l.Now = at("2026-11-29T15:00:00Z")
	got = l.Load(context.Background())
	want.Source = SourceCached
	if got != want {
		t.Fatalf("cached load = %+v, want %+v", got, want)
	}
	if n := atomic.LoadInt32(&hits); n != 1 {
		t.Fatalf("requests = %d, want 1", n)
	}

	// Later it asks again.
	l.Now = at("2026-11-29T17:00:00Z")
	if got = l.Load(context.Background()); got.Source != SourceECB {
		t.Fatalf("refresh source = %q", got.Source)
	}
	if n := atomic.LoadInt32(&hits); n != 2 {
		t.Fatalf("requests = %d, want 2", n)
	}
}

func TestLoadFallbacks(t *testing.T) {
	var hits int32
	good := server(t, 200, sampleXML, &hits)
	bad := server(t, 503, "down", &hits)
	garbage := server(t, 200, "<html>hello</html>", &hits)

	t.Run("built-in when nothing else", func(t *testing.T) {
		for _, srv := range []*httptest.Server{bad, garbage} {
			got := Loader{URL: srv.URL, Client: srv.Client(), CacheDir: t.TempDir(), Now: at("2026-11-29T10:00:00Z")}.Load(context.Background())
			want := Rates{USDPerEUR: builtInRate, Date: builtInDate, Stale: true, Source: SourceBuiltIn}
			if got != want {
				t.Fatalf("got %+v, want %+v", got, want)
			}
		}
	})

	t.Run("built-in without cache dir", func(t *testing.T) {
		got := Loader{URL: bad.URL, Client: bad.Client(), Now: at("2026-11-29T10:00:00Z")}.Load(context.Background())
		if got.Source != SourceBuiltIn || !got.Stale {
			t.Fatalf("got %+v", got)
		}
	})

	t.Run("cached rate when the fetch fails", func(t *testing.T) {
		dir := t.TempDir()
		Loader{URL: good.URL, Client: good.Client(), CacheDir: dir, Now: at("2026-11-28T10:00:00Z")}.Load(context.Background())
		got := Loader{URL: bad.URL, Client: bad.Client(), CacheDir: dir, Now: at("2026-11-29T10:00:00Z")}.Load(context.Background())
		want := Rates{USDPerEUR: 1.0850, Date: "2026-11-27", Stale: true, Source: SourceCached}
		if got != want {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	})

	t.Run("unreachable server", func(t *testing.T) {
		srv := httptest.NewServer(http.NotFoundHandler())
		url := srv.URL
		srv.Close()
		got := Loader{URL: url, CacheDir: t.TempDir(), Now: at("2026-11-29T10:00:00Z")}.Load(context.Background())
		if got.Source != SourceBuiltIn || !got.Stale || got.USDPerEUR != builtInRate {
			t.Fatalf("got %+v", got)
		}
	})

	t.Run("broken cache file is ignored", func(t *testing.T) {
		for _, content := range []string{"not json", `{"usd_per_eur":0,"date":"2026-11-27","fetched":"2026-11-29T09:00:00Z"}`, `{"usd_per_eur":1.1,"date":"x","fetched":"2026-11-29T09:00:00Z"}`} {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, cacheFile), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			got := Loader{URL: bad.URL, Client: bad.Client(), CacheDir: dir, Now: at("2026-11-29T10:00:00Z")}.Load(context.Background())
			if got.Source != SourceBuiltIn {
				t.Fatalf("content %q: got %+v", content, got)
			}
		}
	})

	t.Run("cancelled context", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		got := Loader{URL: good.URL, Client: good.Client(), CacheDir: t.TempDir(), Now: at("2026-11-29T10:00:00Z")}.Load(ctx)
		if got.Source != SourceBuiltIn || !got.Stale {
			t.Fatalf("got %+v", got)
		}
	})
}

func TestStaleAfterSevenDays(t *testing.T) {
	var hits int32
	srv := server(t, 200, sampleXML, &hits) // rate dated 2026-11-27
	tests := []struct {
		now   string
		stale bool
	}{
		{"2026-11-27T16:30:00Z", false},
		{"2026-12-04T23:59:00Z", false}, // 7 days
		{"2026-12-05T00:00:00Z", true},  // 8 days
		{"2027-01-10T00:00:00Z", true},
	}
	for _, tc := range tests {
		got := Loader{URL: srv.URL, Client: srv.Client(), CacheDir: t.TempDir(), Now: at(tc.now)}.Load(context.Background())
		if got.Stale != tc.stale || got.Source != SourceECB {
			t.Errorf("now %s: got %+v, want stale %v", tc.now, got, tc.stale)
		}
	}

	// A fresh cache entry holding an old rate is stale too.
	dir := t.TempDir()
	Loader{URL: srv.URL, Client: srv.Client(), CacheDir: dir, Now: at("2026-12-10T10:00:00Z")}.Load(context.Background())
	got := Loader{URL: srv.URL, Client: srv.Client(), CacheDir: dir, Now: at("2026-12-10T11:00:00Z")}.Load(context.Background())
	if got.Source != SourceCached || !got.Stale {
		t.Fatalf("got %+v", got)
	}
}

func TestBuiltInRateIsUsable(t *testing.T) {
	if !validRate(builtInRate) {
		t.Fatal("built-in rate out of bounds")
	}
	if _, err := time.Parse(dateLayout, builtInDate); err != nil {
		t.Fatal(err)
	}
}

func TestConvert(t *testing.T) {
	r := Rates{USDPerEUR: 1.0850}
	tests := []struct {
		name     string
		rates    Rates
		m        model.Micros
		from, to string
		want     model.Micros
		ok       bool
	}{
		{"same currency", r, 123, "USD", "USD", 123, true},
		{"same currency without a rate", Rates{}, 123, "EUR", "EUR", 123, true},
		{"same unknown currency", r, 5, "GBP", "GBP", 5, true},
		{"case and spaces", r, 1_000_000, " eur", "usd ", 1_085_000, true},
		{"eur to usd", r, 1_000_000, "EUR", "USD", 1_085_000, true},
		{"usd to eur", r, 1_085_000, "USD", "EUR", 1_000_000, true},
		{"usd to eur rounds down", r, 1_000_000, "USD", "EUR", 921_659, true}, // 921658.986...
		{"eur to usd rounds half up", r, 10, "EUR", "USD", 11, true},          // 10.85
		{"eur to usd half away from zero", Rates{USDPerEUR: 1.5}, 1, "EUR", "USD", 2, true},
		{"negative half away from zero", Rates{USDPerEUR: 1.5}, -1, "EUR", "USD", -2, true},
		{"just below half", Rates{USDPerEUR: 1.25}, 1, "EUR", "USD", 1, true},
		{"usd to eur half", Rates{USDPerEUR: 2}, 1, "USD", "EUR", 1, true},
		{"usd to eur negative half", Rates{USDPerEUR: 2}, -1, "USD", "EUR", -1, true},
		{"zero", r, 0, "EUR", "USD", 0, true},
		{"large amount stays exact", r, 9_000_000_000_000_001, "EUR", "USD", 9_765_000_000_000_001, true}, // ...001.085
		{"unknown pair", r, 1, "EUR", "GBP", 0, false},
		{"unknown source", r, 1, "GBP", "USD", 0, false},
		{"empty currency", r, 1, "", "USD", 0, false},
		{"no rate", Rates{}, 1, "EUR", "USD", 0, false},
		{"NaN rate", Rates{USDPerEUR: math.NaN()}, 1, "EUR", "USD", 0, false},
		{"overflow", Rates{USDPerEUR: 4}, math.MaxInt64, "EUR", "USD", 0, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := tc.rates.Convert(tc.m, tc.from, tc.to)
			if got != tc.want || ok != tc.ok {
				t.Fatalf("Convert(%d, %s, %s) = %d, %v; want %d, %v", tc.m, tc.from, tc.to, got, ok, tc.want, tc.ok)
			}
		})
	}
}
