package server

import (
	"context"
	"testing"
	"time"

	"github.com/moveinfra/costmap/internal/fx"
)

// A request the browser gave up must not leave the fallback rate behind for the next ones.
func TestRatesOutliveTheRequest(t *testing.T) {
	s := &Server{d: Deps{
		Now: func() time.Time { return testNow },
		Rates: func(ctx context.Context) fx.Rates {
			if ctx.Err() != nil {
				return fx.Rates{USDPerEUR: 1, Source: "fallback"}
			}
			return fx.Rates{USDPerEUR: 1.25, Source: "test"}
		},
	}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s.currentRates(ctx)
	if got := s.currentRates(context.Background()); got.Source != "test" {
		t.Errorf("rates %+v, want the loaded ones", got)
	}
}
