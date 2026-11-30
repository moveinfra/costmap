package price

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// diskCache stores one JSON file per query under <dir>/aws-prices/<service code>/<hash of the key>.json. Prices are
// public and the same for every account, so the files are shared between accounts and hold no account data.
// A nil *diskCache does nothing.
type diskCache struct {
	dir string
}

// cacheFile is the content of one cache file.
type cacheFile struct {
	Key       string    `json:"key"` // the canonical query, checked on read
	FetchedAt time.Time `json:"fetched_at"`
	Source    string    `json:"source"`
	outcome
}

func newDiskCache(cacheDir string) *diskCache {
	if strings.TrimSpace(cacheDir) == "" {
		return nil
	}
	return &diskCache{dir: filepath.Join(cacheDir, "aws-prices")}
}

func (d *diskCache) path(service, key string) string {
	return filepath.Join(d.dir, safeName(service), keyHash(key)+".json")
}

// safeName keeps a service code usable as a directory name whatever the caller passed.
func safeName(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "_"
	}
	if b.Len() > 64 {
		return b.String()[:64]
	}
	return b.String()
}

// read returns the stored answer for key. A missing, damaged or foreign file is "not cached".
func (d *diskCache) read(service, key string) (outcome, time.Time, bool) {
	if d == nil {
		return outcome{}, time.Time{}, false
	}
	b, err := os.ReadFile(d.path(service, key))
	if err != nil {
		return outcome{}, time.Time{}, false
	}
	var f cacheFile
	if err := json.Unmarshal(b, &f); err != nil || f.Key != key || f.FetchedAt.IsZero() {
		return outcome{}, time.Time{}, false
	}
	switch f.Status {
	case statusPrice:
		if len(f.Price.Tiers) == 0 || f.Price.SKU == "" || f.Price.Unit == "" {
			return outcome{}, time.Time{}, false
		}
	case statusNone, statusAmbiguous:
		f.Price = Price{}
	default:
		return outcome{}, time.Time{}, false
	}
	return f.outcome, f.FetchedAt, true
}

// write stores the answer atomically: a temporary file in the same directory, then a rename, so a concurrent
// reader (this process or another one) sees the old file or the new one, never half of one.
func (d *diskCache) write(service, key string, out outcome, at time.Time) error {
	if d == nil {
		return nil
	}
	path := d.path(service, key)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(cacheFile{Key: key, FetchedAt: at.UTC(), Source: "query-api", outcome: out}, "", " ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(b)
	cerr := tmp.Close()
	if werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Chmod(tmp.Name(), 0o600)
	}
	if werr == nil {
		werr = os.Rename(tmp.Name(), path)
	}
	if werr != nil {
		_ = os.Remove(tmp.Name())
	}
	return werr
}
