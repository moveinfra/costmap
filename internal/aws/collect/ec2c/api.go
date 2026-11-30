// Package ec2c holds the collectors for EC2 instances, EBS volumes, EBS snapshots and machine images. They only call
// DescribeInstances, DescribeVolumes, DescribeSnapshots and DescribeImages, always paginated with MaxResults set.
// Prices come from Env.Price and utilisation from Env.Metrics; nothing here talks to the pricing or CloudWatch APIs
// directly. See docs/research/aws-inventory.md section 3.1 and docs/research/aws-pricing.md sections 5.1 to 5.3
// and 5.20.
package ec2c

import (
	"context"
	"strings"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"

	"github.com/moveinfra/costmap/internal/aws/collect"
)

// api is the part of the EC2 client the collectors use. The SDK client satisfies it; tests use a fake.
type api interface {
	DescribeInstances(ctx context.Context, in *ec2.DescribeInstancesInput, opts ...func(*ec2.Options)) (*ec2.DescribeInstancesOutput, error)
	DescribeVolumes(ctx context.Context, in *ec2.DescribeVolumesInput, opts ...func(*ec2.Options)) (*ec2.DescribeVolumesOutput, error)
	DescribeSnapshots(ctx context.Context, in *ec2.DescribeSnapshotsInput, opts ...func(*ec2.Options)) (*ec2.DescribeSnapshotsOutput, error)
	DescribeImages(ctx context.Context, in *ec2.DescribeImagesInput, opts ...func(*ec2.Options)) (*ec2.DescribeImagesOutput, error)
}

// newAPI builds the EC2 client for a region. Tests replace it.
var newAPI = func(e *collect.Env) api { return ec2.NewFromConfig(e.Cfg) }

// Page sizes. The EC2 API accepts 5 to 1000 for instances and snapshots, 5 to 500 for volumes and up to 1000 for
// images; setting MaxResults also moves the calls to the larger throttling bucket.
const (
	pageInstances int32 = 500
	pageVolumes   int32 = 500
	pageSnapshots int32 = 1000
	pageImages    int32 = 500
)

const (
	kindInstance = "aws.ec2.instance"
	kindVolume   = "aws.ebs.volume"
	kindSnapshot = "aws.ebs.snapshot"
	kindImage    = "aws.ec2.ami"
)

// keepTags reduces EC2 tags to the Name and grouping tags. Every other tag is dropped here, at the SDK boundary.
func keepTags(tags []types.Tag) map[string]string {
	return collect.KeepTags(func(key string) (string, bool) {
		for _, t := range tags {
			if awssdk.ToString(t.Key) == key {
				return awssdk.ToString(t.Value), true
			}
		}
		return "", false
	})
}

// regionalZone reports whether zone is an ordinary Availability Zone of region ("eu-central-1a"). Local Zones and
// Wavelength Zones have longer names ("us-west-2-lax-1a") and their own prices, which CostMap does not look up.
func regionalZone(region, zone string) bool {
	if zone == "" {
		return true // unknown zone: assume the region's own price list applies
	}
	return strings.HasPrefix(zone, region) && len(zone) == len(region)+1
}

// setAttr stores a non-empty attribute.
func setAttr(m map[string]string, k, v string) {
	if v != "" {
		m[k] = v
	}
}

// joinNotes joins the non-empty notes with a space.
func joinNotes(notes ...string) string {
	var out []string
	for _, n := range notes {
		if n != "" {
			out = append(out, n)
		}
	}
	return strings.Join(out, " ")
}
