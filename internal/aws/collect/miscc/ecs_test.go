package miscc

import (
	"context"
	"strings"
	"testing"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"

	"github.com/moveinfra/costmap/internal/model"
)

const (
	ecsClusterArn = "arn:aws:ecs:eu-central-1:123456789012:cluster/main"
	ecsSecret     = "OVERRIDE-ENV-DO-NOT-STORE"
)

type fakeECS struct {
	services     []ecstypes.Service
	tasks        []ecstypes.Task
	listTasksErr error
	describeN    []int // sizes of the DescribeServices batches
	tasksInput   *ecs.ListTasksInput
}

var _ ecsAPI = (*fakeECS)(nil)

func (f *fakeECS) ListClusters(context.Context, *ecs.ListClustersInput, ...func(*ecs.Options)) (*ecs.ListClustersOutput, error) {
	return &ecs.ListClustersOutput{ClusterArns: []string{ecsClusterArn}}, nil
}

func (f *fakeECS) DescribeClusters(context.Context, *ecs.DescribeClustersInput, ...func(*ecs.Options)) (*ecs.DescribeClustersOutput, error) {
	return &ecs.DescribeClustersOutput{Clusters: []ecstypes.Cluster{{
		ClusterArn: awssdk.String(ecsClusterArn), ClusterName: awssdk.String("main"), Status: awssdk.String("ACTIVE"),
		RunningTasksCount: int32(len(f.tasks)), ActiveServicesCount: int32(len(f.services)),
		Tags: []ecstypes.Tag{{Key: awssdk.String("Project"), Value: awssdk.String("shop")}, {Key: awssdk.String("k"), Value: awssdk.String("TAG-DO-NOT-STORE")}},
	}}}, nil
}

func (f *fakeECS) ListServices(context.Context, *ecs.ListServicesInput, ...func(*ecs.Options)) (*ecs.ListServicesOutput, error) {
	out := &ecs.ListServicesOutput{}
	for _, s := range f.services {
		out.ServiceArns = append(out.ServiceArns, *s.ServiceArn)
	}
	return out, nil
}

func (f *fakeECS) DescribeServices(_ context.Context, in *ecs.DescribeServicesInput, _ ...func(*ecs.Options)) (*ecs.DescribeServicesOutput, error) {
	f.describeN = append(f.describeN, len(in.Services))
	out := &ecs.DescribeServicesOutput{}
	for _, arn := range in.Services {
		for _, s := range f.services {
			if *s.ServiceArn == arn {
				out.Services = append(out.Services, s)
			}
		}
	}
	return out, nil
}

func (f *fakeECS) ListTasks(_ context.Context, in *ecs.ListTasksInput, _ ...func(*ecs.Options)) (*ecs.ListTasksOutput, error) {
	f.tasksInput = in
	if f.listTasksErr != nil {
		return nil, f.listTasksErr
	}
	out := &ecs.ListTasksOutput{}
	for _, t := range f.tasks {
		out.TaskArns = append(out.TaskArns, *t.TaskArn)
	}
	return out, nil
}

func (f *fakeECS) DescribeTasks(context.Context, *ecs.DescribeTasksInput, ...func(*ecs.Options)) (*ecs.DescribeTasksOutput, error) {
	return &ecs.DescribeTasksOutput{Tasks: f.tasks}, nil
}

func ecsService(name string, desired int32, launch ecstypes.LaunchType) ecstypes.Service {
	return ecstypes.Service{
		ServiceName: awssdk.String(name), ServiceArn: awssdk.String("arn:aws:ecs:eu-central-1:123456789012:service/main/" + name),
		Status: awssdk.String("ACTIVE"), DesiredCount: desired, RunningCount: desired, LaunchType: launch,
		TaskDefinition: awssdk.String("arn:aws:ecs:eu-central-1:123456789012:task-definition/" + name + ":7"),
		RoleArn:        awssdk.String("arn:aws:iam::123456789012:role/ROLE-DO-NOT-STORE"),
		Events:         []ecstypes.ServiceEvent{{Message: awssdk.String("EVENT-DO-NOT-STORE")}},
	}
}

var ecsTaskSeq int

// ecsTaskOf builds a running task as DescribeTasks returns it, including the fields that must be dropped.
func ecsTaskOf(group string, launch ecstypes.LaunchType, cpu, mem, arch string) ecstypes.Task {
	ecsTaskSeq++
	t := ecstypes.Task{
		TaskArn: awssdk.String("arn:aws:ecs:eu-central-1:123456789012:task/main/task" + itoa(int64(ecsTaskSeq))),
		Group:   awssdk.String(group), LaunchType: launch, LastStatus: awssdk.String("RUNNING"),
		Cpu: awssdk.String(cpu), Memory: awssdk.String(mem),
		Overrides: &ecstypes.TaskOverride{ContainerOverrides: []ecstypes.ContainerOverride{{
			Environment: []ecstypes.KeyValuePair{{Name: awssdk.String("TOKEN"), Value: awssdk.String(ecsSecret)}},
			Command:     []string{"--password=" + ecsSecret},
		}}},
		Containers: []ecstypes.Container{{Name: awssdk.String("CONTAINER-DO-NOT-STORE"), Image: awssdk.String("registry.example/IMAGE-DO-NOT-STORE")}},
	}
	if launch == ecstypes.LaunchTypeFargate {
		t.PlatformFamily = awssdk.String("Linux")
	}
	if arch != "" {
		t.Attributes = []ecstypes.Attribute{{Name: awssdk.String("ecs.cpu-architecture"), Value: awssdk.String(arch)}}
	}
	return t
}

func runECSFixture(t *testing.T, f *fakeECS) ([]model.Resource, *testEnv) {
	t.Helper()
	te := newTestEnv(t)
	rs, err := runECS(context.Background(), te.env, f)
	if err != nil {
		t.Fatal(err)
	}
	checkInvariants(t, rs)
	mustNotContain(t, rs, "DO-NOT-STORE", "TOKEN", "--password")
	return rs, te
}

func TestECSFargateServicePricedFromRunningTasks(t *testing.T) {
	spot := ecsTaskOf("service:spot", ecstypes.LaunchTypeFargate, "256", "512", "x86_64")
	spot.CapacityProviderName = awssdk.String("FARGATE_SPOT")
	windows := ecsTaskOf("service:win", ecstypes.LaunchTypeFargate, "1024", "2048", "x86_64")
	windows.PlatformFamily = awssdk.String("Windows_Server_2022_Core")
	bigDisk := ecsTaskOf("service:disk", ecstypes.LaunchTypeFargate, "1 vCPU", "2 GB", "x86_64")
	bigDisk.EphemeralStorage = &ecstypes.EphemeralStorage{SizeInGiB: 100}
	bigDisk.CapacityProviderName = awssdk.String("FARGATE")
	bigDisk.LaunchType = "" // started through a capacity provider strategy
	bigDisk.PlatformFamily = awssdk.String("LINUX")
	f := &fakeECS{
		services: []ecstypes.Service{
			ecsService("web", 2, ecstypes.LaunchTypeFargate),
			ecsService("arm", 1, ecstypes.LaunchTypeFargate),
			ecsService("mixed", 2, ecstypes.LaunchTypeFargate),
			ecsService("scaling", 3, ecstypes.LaunchTypeFargate),
			ecsService("spot", 1, ""),
			ecsService("win", 1, ecstypes.LaunchTypeFargate),
			ecsService("noarch", 1, ecstypes.LaunchTypeFargate),
			ecsService("disk", 1, ""),
			ecsService("idle", 0, ecstypes.LaunchTypeFargate),
			ecsService("onec2", 2, ecstypes.LaunchTypeEc2),
			ecsService("managed", 1, ecstypes.LaunchTypeManagedInstances),
			ecsService("badsize", 1, ecstypes.LaunchTypeFargate),
		},
		tasks: []ecstypes.Task{
			ecsTaskOf("service:web", ecstypes.LaunchTypeFargate, "256", "512", "x86_64"),
			ecsTaskOf("service:web", ecstypes.LaunchTypeFargate, "256", "512", "x86_64"),
			ecsTaskOf("service:arm", ecstypes.LaunchTypeFargate, "1024", "2048", "arm64"),
			ecsTaskOf("service:mixed", ecstypes.LaunchTypeFargate, "512", "1024", "x86_64"),
			ecsTaskOf("service:mixed", ecstypes.LaunchTypeFargate, "512", "1024", "arm64"),
			ecsTaskOf("service:scaling", ecstypes.LaunchTypeFargate, "2048", "4096", "x86_64"),
			spot, windows,
			ecsTaskOf("service:noarch", ecstypes.LaunchTypeFargate, "256", "512", ""),
			bigDisk,
			ecsTaskOf("service:onec2", ecstypes.LaunchTypeEc2, "256", "512", "x86_64"),
			ecsTaskOf("service:onec2", ecstypes.LaunchTypeEc2, "", "", ""),
			ecsTaskOf("service:managed", ecstypes.LaunchTypeManagedInstances, "256", "512", "x86_64"),
			ecsTaskOf("service:badsize", ecstypes.LaunchTypeFargate, "lots", "512", "x86_64"),
			ecsTaskOf("family:nightly-job", ecstypes.LaunchTypeFargate, "4096", "8192", "x86_64"),
			ecsTaskOf("family:agent", ecstypes.LaunchTypeEc2, "128", "256", ""),
			ecsTaskOf("service:deleted-service", ecstypes.LaunchTypeFargate, "256", "1024", "arm64"),
		},
	}
	rs, te := runECSFixture(t, f)
	svc := func(n string) model.Resource { return byName(t, rs, "aws.ecs.service", n) }

	// Two tasks of 256 CPU units and 512 MiB, x86, eu-central-1:
	// vCPU 0.5 x $0.04656/h x 730 h = $16.9944; memory 1 GB x $0.00511/h x 730 h = $3.7303; total $20.7247.
	web := svc("web")
	if len(web.Lines) != 2 || web.Lines[0].Amount != 16_994_400 || web.Lines[1].Amount != 3_730_300 || monthly(t, web) != 20_724_700 {
		t.Fatalf("web: %+v", web.Lines)
	}
	if l := web.Lines[0]; l.Component != "Fargate vCPU (x86)" || l.Quantity != 0.5 || l.Unit != "vCPU" || l.Hours != 730 ||
		l.Formula != "0.5 x $0.04656/h x 730 h" || l.Note != "" || l.Source == "" {
		t.Errorf("vCPU line: %+v", l)
	}
	if l := web.Lines[1]; l.Component != "Fargate memory (x86)" || l.Quantity != 1 || l.Unit != "GB" {
		t.Errorf("memory line: %+v", l)
	}
	if web.AttachedTo[0] != ecsClusterArn || web.Attrs["task_definition"] != "web:7" || web.Attrs["desired_count"] != "2" ||
		web.Attrs["tasks_seen"] != "2" || web.Category != model.Containers {
		t.Errorf("web: %+v", web)
	}

	// One ARM task of 1 vCPU and 2 GB: 1 x $0.03725 x 730 = $27.1925; 2 x $0.00409 x 730 = $5.9714.
	arm := svc("arm")
	if len(arm.Lines) != 2 || arm.Lines[0].Amount != 27_192_500 || arm.Lines[1].Amount != 5_971_400 || arm.Lines[0].Component != "Fargate vCPU (arm)" {
		t.Errorf("arm: %+v", arm.Lines)
	}

	// One x86 and one ARM task of 0.5 vCPU and 1 GB each:
	// x86 0.5 x 0.04656 x 730 = 16.9944, 1 x 0.00511 x 730 = 3.7303; ARM 0.5 x 0.03725 x 730 = 13.59625, 1 x 0.00409 x 730 = 2.9857.
	mixed := svc("mixed")
	if len(mixed.Lines) != 4 || monthly(t, mixed) != 16_994_400+3_730_300+13_596_250+2_985_700 {
		t.Errorf("mixed: %+v", mixed.Lines)
	}

	// Desired 3 but one task running: priced from what runs (2 vCPU, 4 GB) and said so.
	// 2 x 0.04656 x 730 = 67.9776; 4 x 0.00511 x 730 = 14.9212.
	sc := svc("scaling")
	if monthly(t, sc) != 67_977_600+14_921_200 || !strings.Contains(sc.Lines[0].Note, "tasks running now (1)") || !strings.Contains(sc.Lines[0].Note, "desired count is 3") {
		t.Errorf("scaling: %+v", sc.Lines)
	}

	// "1 vCPU" and "2 GB" spelled as strings, on-demand FARGATE capacity provider, 100 GiB ephemeral storage:
	// 1 x 0.04656 x 730 = 33.9888; 2 x 0.00511 x 730 = 7.4606. The storage is named as left out, not priced.
	disk := svc("disk")
	if monthly(t, disk) != 33_988_800+7_460_600 || !strings.Contains(disk.Lines[0].Note, "100 GiB") || !strings.Contains(disk.Lines[0].Note, "not included") {
		t.Errorf("disk: %+v", disk.Lines)
	}

	for name, want := range map[string]string{
		"spot": "Fargate Spot", "win": "Windows_Server_2022_Core", "noarch": "CPU architecture",
		"managed": "MANAGED_INSTANCES", "badsize": "CPU and memory size",
	} {
		r := svc(name)
		if len(r.Lines) != 0 || !strings.Contains(r.NotPricedReason, want) {
			t.Errorf("%s: want not priced mentioning %q, got lines %+v reason %q", name, want, r.Lines, r.NotPricedReason)
		}
	}

	idle := svc("idle")
	if _, _, ok := idle.Monthly(); ok || len(idle.Lines) != 1 || idle.Lines[0].Basis != model.BasisFree || !strings.Contains(idle.Lines[0].Note, "No tasks are running") {
		t.Errorf("idle: %+v", idle)
	}
	onec2 := svc("onec2")
	if _, _, ok := onec2.Monthly(); ok || len(onec2.Lines) != 1 || onec2.Lines[0].Basis != model.BasisFree || !strings.Contains(onec2.Lines[0].Note, "EC2 instances") {
		t.Errorf("EC2-backed service must have no own cost: %+v", onec2)
	}

	cluster := byID(t, rs, ecsClusterArn)
	if _, _, ok := cluster.Monthly(); ok || cluster.Lines[0].Basis != model.BasisFree || cluster.Tags["Project"] != "shop" || len(cluster.Tags) != 1 {
		t.Errorf("cluster: %+v", cluster)
	}

	// Tasks outside any listed service are not dropped. 4 vCPU, 8 GB: 4 x 0.04656 x 730 = 135.9552; 8 x 0.00511 x 730 = 29.8424.
	job := byName(t, rs, "aws.ecs.task", "family:nightly-job")
	if monthly(t, job) != 135_955_200+29_842_400 || job.AttachedTo[0] != ecsClusterArn || !strings.HasPrefix(job.ID, "arn:aws:ecs:") {
		t.Errorf("standalone task: %+v", job)
	}
	if agent := byName(t, rs, "aws.ecs.task", "family:agent"); len(agent.Lines) != 1 || agent.Lines[0].Basis != model.BasisFree {
		t.Errorf("standalone EC2 task: %+v", agent)
	}
	// 0.25 vCPU ARM, 1 GB: 0.25 x 0.03725 x 730 = 6.798125; 1 x 0.00409 x 730 = 2.9857.
	if orphan := byName(t, rs, "aws.ecs.task", "service:deleted-service"); monthly(t, orphan) != 6_798_125+2_985_700 {
		t.Errorf("task of an unlisted service: %+v", orphan.Lines)
	}

	if len(rs) != 1+12+3 {
		t.Errorf("got %d resources, want 16", len(rs))
	}
	// 12 services are described 10 at a time.
	if len(f.describeN) != 2 || f.describeN[0] != 10 || f.describeN[1] != 2 {
		t.Errorf("DescribeServices batches: %v", f.describeN)
	}
	if f.tasksInput.DesiredStatus != ecstypes.DesiredStatusRunning {
		t.Errorf("ListTasks desired status %q", f.tasksInput.DesiredStatus)
	}
	if n := te.price.count("AmazonECS"); n != 4 {
		t.Errorf("each of the four Fargate prices must be looked up once, got %d lookups", n)
	}
	if len(te.gaps) != 0 {
		t.Errorf("unexpected gaps: %+v", te.gaps)
	}
}

func TestECSTasksUnreadable(t *testing.T) {
	f := &fakeECS{
		services:     []ecstypes.Service{ecsService("web", 2, ecstypes.LaunchTypeFargate), ecsService("idle", 0, ecstypes.LaunchTypeFargate)},
		listTasksErr: errDenied,
	}
	rs, te := runECSFixture(t, f)
	for _, n := range []string{"web", "idle"} {
		// Without the task list even a service with desired count 0 is not called free.
		if r := byName(t, rs, "aws.ecs.service", n); len(r.Lines) != 0 || !strings.Contains(r.NotPricedReason, "running tasks") {
			t.Errorf("%s: %+v", n, r)
		}
	}
	if !hasGap(te.gaps, "eu-central-1 / ecs", model.GapDenied) || len(te.price.queries) != 0 {
		t.Errorf("gaps %+v queries %d", te.gaps, len(te.price.queries))
	}
}

func TestECSFargatePriceMissing(t *testing.T) {
	te := newTestEnv(t)
	delete(te.price.prices, queryKey(qFargateMem))
	f := &fakeECS{
		services: []ecstypes.Service{ecsService("web", 1, ecstypes.LaunchTypeFargate)},
		tasks:    []ecstypes.Task{ecsTaskOf("service:web", ecstypes.LaunchTypeFargate, "256", "512", "x86_64")},
	}
	rs, err := runECS(context.Background(), te.env, f)
	if err != nil {
		t.Fatal(err)
	}
	checkInvariants(t, rs)
	// A vCPU line without the memory line would understate the service.
	if r := byName(t, rs, "aws.ecs.service", "web"); len(r.Lines) != 0 || r.NotPricedReason != "No list price found for Fargate memory (x86)." {
		t.Errorf("web: %+v", r)
	}
}

func TestParseTaskSize(t *testing.T) {
	for _, c := range []struct {
		in   string
		want float64
		ok   bool
	}{
		{"256", 0.25, true}, {"1024", 1, true}, {"16384", 16, true}, {" 512 ", 0.5, true},
		{"1 vCPU", 1, true}, {"0.5 vcpu", 0.5, true}, {"2vCPU", 2, true},
		{"", 0, false}, {"0", 0, false}, {"-1024", 0, false}, {"abc", 0, false}, {"vcpu", 0, false}, {"1 GB", 0, false},
	} {
		if got, ok := parseTaskCPU(c.in); got != c.want || ok != c.ok {
			t.Errorf("cpu %q: got (%v, %v), want (%v, %v)", c.in, got, ok, c.want, c.ok)
		}
	}
	for _, c := range []struct {
		in   string
		want float64
		ok   bool
	}{
		{"512", 0.5, true}, {"2048", 2, true}, {"30720", 30, true},
		{"1GB", 1, true}, {"8 gb", 8, true}, {"0.5 GB", 0.5, true},
		{"", 0, false}, {"0", 0, false}, {"GB", 0, false}, {"1 vCPU", 0, false}, {"-2 GB", 0, false},
	} {
		if got, ok := parseTaskMemoryGB(c.in); got != c.want || ok != c.ok {
			t.Errorf("memory %q: got (%v, %v), want (%v, %v)", c.in, got, ok, c.want, c.ok)
		}
	}
}
