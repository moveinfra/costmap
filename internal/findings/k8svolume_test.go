package findings

import (
	"testing"

	"github.com/moveinfra/costmap/internal/model"
)

// TestKubernetesVolumeNames: volumes made by Kubernetes are recognised by tag or name; others are not.
func TestKubernetesVolumeNames(t *testing.T) {
	for _, c := range []struct {
		r    model.Resource
		want bool
	}{
		{model.Resource{Tags: map[string]string{"Name": "prod-us-west-2-dynamic-pvc-0f1e2d3c-1111-2222-3333-444455556666"}}, true},
		{model.Resource{Tags: map[string]string{"kubernetes.io/created-for/pvc/name": "data"}}, true},
		{model.Resource{Tags: map[string]string{"ebs.csi.aws.com/cluster": "true"}}, true},
		{model.Resource{Name: "pvc-0f1e2d3c-1111-2222-3333-444455556666"}, true},
		{model.Resource{Tags: map[string]string{"Name": "db-data"}}, false},
	} {
		if got := kubernetesVolume(&c.r); got != c.want {
			t.Errorf("kubernetesVolume(%v) = %v, want %v", c.r.Tags, got, c.want)
		}
	}
}
