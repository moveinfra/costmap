package render

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"testing"

	"github.com/moveinfra/costmap/internal/view"
	"github.com/moveinfra/costmap/internal/view/viewtest"
)

var update = flag.Bool("update", false, "rewrite the golden files")

func fixtureTree(currency string) *view.Tree {
	return view.Build(viewtest.Scans(), view.Options{Currency: currency, Rates: viewtest.Rates})
}

func renderTree(t *view.Tree, opt Options) string {
	var b bytes.Buffer
	Tree(&b, t, opt)
	return b.String()
}

func golden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden file (run with -update to create it): %v", err)
	}
	if got != string(want) {
		t.Errorf("%s differs from the golden file.\n--- got ---\n%s\n--- want ---\n%s", name, got, want)
	}
}

func TestTreeGolden(t *testing.T) {
	tests := []struct {
		file string
		cur  string
		opt  Options
	}{
		{"tree_80_usd.golden", "USD", Options{Width: 80}},
		{"tree_120_usd.golden", "USD", Options{Width: 120}},
		{"tree_80_eur_free.golden", "EUR", Options{Width: 80, ShowFree: true}},
		{"tree_120_depth3.golden", "USD", Options{Width: 160, Depth: 3}},
		{"tree_piped.golden", "USD", Options{Width: 0}},
	}
	for _, tc := range tests {
		t.Run(tc.file, func(t *testing.T) {
			golden(t, tc.file, renderTree(fixtureTree(tc.cur), tc.opt))
		})
	}
}
