package aws

import (
	awssdk "github.com/aws/aws-sdk-go-v2/aws"

	"github.com/moveinfra/costmap/internal/aws/price"
)

// defaultPricer builds the scan's price source. It is the only place that depends on price.New.
func defaultPricer(cfg awssdk.Config, cacheDir string, refresh bool) price.Pricer {
	return price.New(cfg, cacheDir, refresh)
}
