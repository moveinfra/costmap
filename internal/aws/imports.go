package aws

// The collector packages register themselves with collect.Register from their init functions. Importing them here
// is what makes collect.Collectors() return them.
import (
	_ "github.com/moveinfra/costmap/internal/aws/collect/datac"
	_ "github.com/moveinfra/costmap/internal/aws/collect/ec2c"
	_ "github.com/moveinfra/costmap/internal/aws/collect/miscc"
	_ "github.com/moveinfra/costmap/internal/aws/collect/netc"
)
