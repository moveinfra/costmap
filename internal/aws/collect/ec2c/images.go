package ec2c

import (
	"context"
	"fmt"
	"strings"
	"time"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/model"
)

const imageNote = "A machine image has no charge of its own. An EBS-backed image costs what its snapshots cost; they are listed under EBS snapshots."

// listImages returns the machine images owned by the account as resources, and for every snapshot id the ids of the
// images that use it (sorted).
func listImages(ctx context.Context, e *collect.Env, client api) ([]model.Resource, map[string][]string, error) {
	pager := ec2.NewDescribeImagesPaginator(client, &ec2.DescribeImagesInput{
		Owners:     []string{"self"},
		MaxResults: awssdk.Int32(pageImages),
		// Without this a disabled image is left out, and its snapshots look unused.
		IncludeDisabled: awssdk.Bool(true),
	})
	var out []model.Resource
	users := map[string]map[string]bool{}
	seen := map[string]bool{}
	for pager.HasMorePages() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return nil, nil, fmt.Errorf("ec2 DescribeImages: %w", err)
		}
		for _, img := range page.Images {
			id := awssdk.ToString(img.ImageId)
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			snaps := map[string]bool{}
			for _, b := range img.BlockDeviceMappings {
				if b.Ebs == nil {
					continue
				}
				if sid := awssdk.ToString(b.Ebs.SnapshotId); sid != "" {
					snaps[sid] = true
					if users[sid] == nil {
						users[sid] = map[string]bool{}
					}
					users[sid][id] = true
				}
			}
			out = append(out, imageResource(e, img, sortedKeys(snaps)))
		}
	}
	usedBy := make(map[string][]string, len(users))
	for sid, set := range users {
		usedBy[sid] = sortedKeys(set)
	}
	return out, usedBy, nil
}

// imageResource maps one SDK image to a resource with a single free line.
func imageResource(e *collect.Env, img types.Image, snapshotIDs []string) model.Resource {
	id := awssdk.ToString(img.ImageId)
	tags := keepTags(img.Tags)
	name := tags["Name"]
	if name == "" {
		name = awssdk.ToString(img.Name)
	}
	r := model.Resource{
		ID:        imageARN(e, id),
		Provider:  "aws",
		Category:  model.Storage,
		Kind:      kindImage,
		KindLabel: "Machine images (AMIs)",
		Name:      name,
		ShortID:   id,
		Region:    e.Region,
		State:     string(img.State),
		Type:      string(img.RootDeviceType),
		Tags:      tags,
		Attrs:     map[string]string{},
		Lines:     []model.CostLine{collect.FreeLine("Machine image", imageNote)},
	}
	setAttr(r.Attrs, "image_name", awssdk.ToString(img.Name))
	setAttr(r.Attrs, "snapshots", strings.Join(snapshotIDs, ", "))
	setAttr(r.Attrs, "architecture", string(img.Architecture))
	setAttr(r.Attrs, "last_launched", awssdk.ToString(img.LastLaunchedTime))
	if img.Public != nil {
		r.Attrs["public"] = fmt.Sprintf("%t", *img.Public)
	}
	if img.RootDeviceType == types.DeviceTypeInstanceStore {
		r.Lines[0].Note = "A machine image has no charge of its own. This image is instance-store backed: its files are in S3 and are billed there."
	}
	// CreationDate is an ISO 8601 string in this API.
	if t, err := time.Parse(time.RFC3339, awssdk.ToString(img.CreationDate)); err == nil {
		r.Created = &t
	}
	return r
}
