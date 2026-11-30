package miscc

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"

	"github.com/moveinfra/costmap/internal/aws/collect"
	"github.com/moveinfra/costmap/internal/aws/price"
	"github.com/moveinfra/costmap/internal/model"
)

// ecsAPI is the part of the ECS client this collector uses. DescribeTaskDefinition is deliberately absent: task
// definitions can hold secrets in container environment variables (aws-inventory.md section 9).
type ecsAPI interface {
	ecs.ListClustersAPIClient
	ecs.ListServicesAPIClient
	ecs.ListTasksAPIClient
	DescribeClusters(ctx context.Context, in *ecs.DescribeClustersInput, optFns ...func(*ecs.Options)) (*ecs.DescribeClustersOutput, error)
	DescribeServices(ctx context.Context, in *ecs.DescribeServicesInput, optFns ...func(*ecs.Options)) (*ecs.DescribeServicesOutput, error)
	DescribeTasks(ctx context.Context, in *ecs.DescribeTasksInput, optFns ...func(*ecs.Options)) (*ecs.DescribeTasksOutput, error)
}

var newECS = func(cfg awssdk.Config) ecsAPI { return ecs.NewFromConfig(cfg) }

func init() {
	collect.Register(collect.Collector{
		Name: "ecs",
		Run: func(ctx context.Context, e *collect.Env) ([]model.Resource, error) {
			return runECS(ctx, e, newECS(e.Cfg))
		},
	})
}

const (
	ecsClusterNote = "No charge for the cluster itself. Fargate tasks are priced on their services; EC2 capacity is " +
		"listed and priced under EC2 instances."
	ecsEC2Note = "No charge for the service itself. Its tasks run on EC2 instances, which are listed and priced under " +
		"EC2 instances and are not counted again here."
	ecsEC2TaskNote = "No charge for the task itself. It runs on an EC2 instance, which is listed and priced under EC2 instances."
	ecsIdleNote    = "No tasks are running now, so nothing is billed for this service at the moment."
	// Fargate on-demand capacity as it appears in a task.
	capFargate     = "FARGATE"
	capFargateSpot = "FARGATE_SPOT"
	// Attribute that carries the CPU architecture of a task. The notes mark the name as not verified, so a task
	// without it is not priced instead of being assumed to be x86.
	attrArch = "ecs.cpu-architecture"
)

// ecsTask is what the collector keeps of a task. It is filled at the SDK boundary; Overrides and Containers, which
// can carry environment variables, are never read.
type ecsTask struct {
	arn, group, status string
	launch             ecstypes.LaunchType
	capacityProvider   string
	cpu, memory        string
	platformFamily     string
	arch               string
	ephemeralGiB       int32
	zone               string
}

func newECSTask(t *ecstypes.Task) ecsTask {
	out := ecsTask{
		arn: str(t.TaskArn), group: str(t.Group), status: str(t.LastStatus),
		launch: t.LaunchType, capacityProvider: str(t.CapacityProviderName),
		cpu: str(t.Cpu), memory: str(t.Memory), platformFamily: str(t.PlatformFamily),
		zone: str(t.AvailabilityZone),
	}
	if t.EphemeralStorage != nil {
		out.ephemeralGiB = t.EphemeralStorage.SizeInGiB
	}
	for _, a := range t.Attributes {
		if str(a.Name) == attrArch {
			out.arch = str(a.Value)
		}
	}
	return out
}

// onEC2 reports whether the task runs on EC2 capacity of the account.
func (t ecsTask) onEC2() bool { return t.launch == ecstypes.LaunchTypeEc2 }

// onFargate reports whether the task runs on on-demand Fargate capacity. A task started through a capacity provider
// strategy may come without a launch type; then the capacity provider name decides.
func (t ecsTask) onFargate() bool {
	switch t.launch {
	case ecstypes.LaunchTypeFargate:
		return t.capacityProvider == "" || t.capacityProvider == capFargate
	case "":
		return t.capacityProvider == capFargate
	}
	return false
}

// fargatePrices caches the four Fargate lookups of a region.
type fargatePrices struct {
	cpu, mem map[string]*priceResult
}

// fargateQuery returns the verified filter sets 72 to 75 of aws-pricing.md. arch is "x86" or "arm".
func fargateQuery(region, arch, what string) price.Query {
	infix := ""
	if arch == "arm" {
		infix = "ARM-"
	}
	usage := "Fargate-" + infix + "GB-Hours"
	if what == "cpu" {
		usage = "Fargate-" + infix + "vCPU-Hours:perCPU"
	}
	return price.Query{ServiceCode: "AmazonECS", Region: region, Contains: map[string]string{"usagetype": usage}, UsageType: usage}
}

func (f *fargatePrices) get(ctx context.Context, e *collect.Env, arch, what string) (price.Price, error) {
	if f.cpu == nil {
		f.cpu, f.mem = map[string]*priceResult{}, map[string]*priceResult{}
	}
	m := f.mem
	if what == "cpu" {
		m = f.cpu
	}
	if m[arch] == nil {
		m[arch] = &priceResult{}
	}
	return m[arch].get(ctx, e, fargateQuery(e.Region, arch, what), unitsHour)
}

// runECS lists clusters, services and running tasks of one region and prices Fargate tasks from their size.
func runECS(ctx context.Context, e *collect.Env, api ecsAPI) ([]model.Resource, error) {
	var arns []string
	lp := ecs.NewListClustersPaginator(api, &ecs.ListClustersInput{MaxResults: awssdk.Int32(100)})
	for lp.HasMorePages() {
		page, err := lp.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("list ECS clusters: %w", err)
		}
		arns = append(arns, page.ClusterArns...)
	}
	if len(arns) == 0 {
		return nil, nil
	}

	var out []model.Resource
	prices := &fargatePrices{}
	for _, batch := range chunks(arns, 100) {
		d, err := api.DescribeClusters(ctx, &ecs.DescribeClustersInput{Clusters: batch, Include: []ecstypes.ClusterField{ecstypes.ClusterFieldTags}})
		if err != nil {
			return nil, fmt.Errorf("describe ECS clusters: %w", err)
		}
		for i := range d.Clusters {
			c := &d.Clusters[i]
			clusterArn := str(c.ClusterArn)
			if clusterArn == "" {
				continue
			}
			clusterName := str(c.ClusterName)
			out = append(out, model.Resource{
				ID: clusterArn, Provider: providerID, Category: model.Containers,
				Kind: "aws.ecs.cluster", KindLabel: "ECS clusters",
				Name: clusterName, Region: e.Region, State: str(c.Status),
				Attrs: map[string]string{
					"running_tasks":       itoa(int64(c.RunningTasksCount)),
					"active_services":     itoa(int64(c.ActiveServicesCount)),
					"container_instances": itoa(int64(c.RegisteredContainerInstancesCount)),
				},
				Tags:  ecsTags(c.Tags),
				Lines: []model.CostLine{collect.FreeLine("ECS cluster", ecsClusterNote)},
			})

			tasks, tasksErr := ecsTasks(ctx, api, clusterArn)
			if tasksErr != nil {
				if ctx.Err() != nil {
					return nil, fmt.Errorf("list ECS tasks: %w", tasksErr)
				}
				itemGap(e, "ecs", "Could not read the running tasks of one ECS cluster; its services are not priced", tasksErr)
			}
			services, err := ecsServices(ctx, api, clusterArn)
			if err != nil {
				if ctx.Err() != nil {
					return nil, fmt.Errorf("list ECS services: %w", err)
				}
				itemGap(e, "ecs", "Could not read all services of one ECS cluster", err)
			}

			byGroup := map[string][]ecsTask{}
			var groups []string
			for _, t := range tasks {
				if _, ok := byGroup[t.group]; !ok {
					groups = append(groups, t.group)
				}
				byGroup[t.group] = append(byGroup[t.group], t)
			}
			claimed := map[string]bool{}
			for i := range services {
				s := &services[i]
				group := "service:" + str(s.ServiceName)
				claimed[group] = true
				r, ok := ecsServiceResource(e, s, clusterArn, clusterName)
				if !ok {
					claimed[group] = false
					continue
				}
				switch own := byGroup[group]; {
				case tasksErr != nil:
					r.NotPricedReason = "Could not read the running tasks of this cluster, so the service is not priced."
				case len(own) == 0:
					r.Lines = []model.CostLine{collect.FreeLine("Tasks", ecsIdleNote)}
				default:
					r.Attrs["tasks_seen"] = itoa(int64(len(own)))
					r.Lines, r.NotPricedReason = ecsPriceTasks(ctx, e, prices, own, ecsEC2Note)
					if len(r.Lines) > 0 && int(s.DesiredCount) != len(own) {
						note := fmt.Sprintf("Priced from the tasks running now (%d); the desired count is %d.", len(own), s.DesiredCount)
						r.Lines[0].Note = strings.TrimSpace(note + " " + r.Lines[0].Note)
					}
				}
				out = append(out, r)
			}
			// Tasks that belong to no listed service (run-task, scheduled tasks, a service that is being deleted).
			for _, g := range groups {
				if claimed[g] {
					continue
				}
				for _, t := range byGroup[g] {
					if t.arn == "" {
						continue
					}
					r := model.Resource{
						ID: t.arn, Provider: providerID, Category: model.Containers,
						Kind: "aws.ecs.task", KindLabel: "ECS standalone tasks",
						Name: t.group, ShortID: lastSegment(t.arn, "/"), Region: e.Region, Zone: t.zone, State: t.status,
						Type: ecsLaunchLabel(t), AttachedTo: []string{clusterArn},
						Attrs: map[string]string{"cluster": clusterName},
					}
					setAttr(r.Attrs, "cpu_units", t.cpu)
					setAttr(r.Attrs, "memory_mib", t.memory)
					r.Lines, r.NotPricedReason = ecsPriceTasks(ctx, e, prices, []ecsTask{t}, ecsEC2TaskNote)
					out = append(out, r)
				}
			}
		}
	}
	return out, nil
}

// ecsTasks returns the tasks of a cluster whose desired status is RUNNING.
func ecsTasks(ctx context.Context, api ecsAPI, cluster string) ([]ecsTask, error) {
	var arns []string
	p := ecs.NewListTasksPaginator(api, &ecs.ListTasksInput{
		Cluster: awssdk.String(cluster), MaxResults: awssdk.Int32(100), DesiredStatus: ecstypes.DesiredStatusRunning,
	})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		arns = append(arns, page.TaskArns...)
	}
	var out []ecsTask
	for _, batch := range chunks(arns, 100) {
		d, err := api.DescribeTasks(ctx, &ecs.DescribeTasksInput{Cluster: awssdk.String(cluster), Tasks: batch})
		if err != nil {
			return nil, err
		}
		for i := range d.Tasks {
			out = append(out, newECSTask(&d.Tasks[i]))
		}
	}
	return out, nil
}

// ecsServices returns the services of a cluster. On an error it returns what it has so far together with the error.
func ecsServices(ctx context.Context, api ecsAPI, cluster string) ([]ecstypes.Service, error) {
	var arns []string
	p := ecs.NewListServicesPaginator(api, &ecs.ListServicesInput{Cluster: awssdk.String(cluster), MaxResults: awssdk.Int32(100)})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		arns = append(arns, page.ServiceArns...)
	}
	var out []ecstypes.Service
	for _, batch := range chunks(arns, 10) {
		d, err := api.DescribeServices(ctx, &ecs.DescribeServicesInput{
			Cluster: awssdk.String(cluster), Services: batch, Include: []ecstypes.ServiceField{ecstypes.ServiceFieldTags},
		})
		if err != nil {
			return out, err
		}
		out = append(out, d.Services...)
	}
	return out, nil
}

// ecsServiceResource copies the cost-relevant facts of a service. Events, deployments, network configuration, load
// balancers and role are never read.
func ecsServiceResource(e *collect.Env, s *ecstypes.Service, clusterArn, clusterName string) (model.Resource, bool) {
	id := str(s.ServiceArn)
	if id == "" {
		return model.Resource{}, false
	}
	attrs := map[string]string{
		"cluster":       clusterName,
		"desired_count": itoa(int64(s.DesiredCount)),
		"running_count": itoa(int64(s.RunningCount)),
	}
	setAttr(attrs, "launch_type", string(s.LaunchType))
	var caps []string
	for _, c := range s.CapacityProviderStrategy {
		if n := str(c.CapacityProvider); n != "" {
			caps = append(caps, n)
		}
	}
	setAttr(attrs, "capacity_providers", strings.Join(caps, ", "))
	// Only the family:revision name of the task definition is kept; the definition itself is never fetched.
	setAttr(attrs, "task_definition", lastSegment(str(s.TaskDefinition), "/"))
	typ := string(s.LaunchType)
	if typ == "" {
		typ = strings.Join(caps, ", ")
	}
	return model.Resource{
		ID: id, Provider: providerID, Category: model.Containers,
		Kind: "aws.ecs.service", KindLabel: "ECS services",
		Name: str(s.ServiceName), Region: e.Region, State: str(s.Status), Type: typ,
		Attrs: attrs, Tags: ecsTags(s.Tags), AttachedTo: []string{clusterArn}, Created: timePtr(s.CreatedAt),
	}, true
}

func ecsTags(tags []ecstypes.Tag) map[string]string {
	m := map[string]string{}
	for _, t := range tags {
		if t.Key != nil && t.Value != nil {
			m[*t.Key] = *t.Value
		}
	}
	return tagsFromMap(m)
}

func ecsLaunchLabel(t ecsTask) string {
	if t.capacityProvider != "" {
		return t.capacityProvider
	}
	return string(t.launch)
}

// ecsPriceTasks prices a set of running tasks that belong together. It returns either lines or the reason why the
// set is not priced; one task that cannot be priced leaves the whole set without a price, so a total is never
// silently too low. Tasks on EC2 give a free line with ec2Note.
func ecsPriceTasks(ctx context.Context, e *collect.Env, prices *fargatePrices, tasks []ecsTask, ec2Note string) ([]model.CostLine, string) {
	ec2 := 0
	for _, t := range tasks {
		if t.onEC2() {
			ec2++
		}
	}
	if ec2 == len(tasks) {
		return []model.CostLine{collect.FreeLine("Tasks on EC2", ec2Note)}, ""
	}
	if ec2 > 0 {
		return nil, "Tasks run on a mix of EC2 and other capacity; CostMap does not price this mix."
	}

	type size struct{ vcpu, gb float64 }
	total := map[string]*size{}
	maxEphemeral := int32(0)
	for _, t := range tasks {
		switch {
		case t.capacityProvider == capFargateSpot:
			return nil, "Fargate Spot is not in the AWS price list, so it is not priced."
		case !t.onFargate():
			return nil, fmt.Sprintf("Launch type %s is not priced yet.", ecsLaunchLabel(t))
		case !strings.EqualFold(t.platformFamily, "linux"):
			if t.platformFamily == "" {
				return nil, "AWS did not report the operating system of the Fargate tasks, so they are not priced."
			}
			return nil, fmt.Sprintf("Fargate on %s is not priced yet.", t.platformFamily)
		}
		arch := ""
		switch strings.ToLower(t.arch) {
		case "x86_64":
			arch = "x86"
		case "arm64":
			arch = "arm"
		default:
			return nil, "AWS did not report the CPU architecture of the Fargate tasks; x86 and ARM have different prices, so they are not priced."
		}
		vcpu, ok1 := parseTaskCPU(t.cpu)
		gb, ok2 := parseTaskMemoryGB(t.memory)
		if !ok1 || !ok2 {
			return nil, "AWS did not report a usable CPU and memory size for the Fargate tasks, so they are not priced."
		}
		if total[arch] == nil {
			total[arch] = &size{}
		}
		total[arch].vcpu += vcpu
		total[arch].gb += gb
		if t.ephemeralGiB > maxEphemeral {
			maxEphemeral = t.ephemeralGiB
		}
	}

	var lines []model.CostLine
	for _, arch := range []string{"x86", "arm"} {
		s := total[arch]
		if s == nil {
			continue
		}
		pc, err := prices.get(ctx, e, arch, "cpu")
		if err != nil {
			return nil, collect.NotPriced("Fargate vCPU ("+arch+")", err)
		}
		pm, err := prices.get(ctx, e, arch, "mem")
		if err != nil {
			return nil, collect.NotPriced("Fargate memory ("+arch+")", err)
		}
		lines = append(lines,
			collect.HourlyLine("Fargate vCPU ("+arch+")", s.vcpu, "vCPU", pc),
			collect.HourlyLine("Fargate memory ("+arch+")", s.gb, "GB", pm),
		)
	}
	// 20 GiB is the default size of the ephemeral storage of a Fargate task. Whether exactly that amount is free is
	// not verified, so nothing is priced or promised here: the line only says what is left out.
	if maxEphemeral > 20 && len(lines) > 0 {
		lines[0].Note = fmt.Sprintf("Tasks have up to %d GiB of ephemeral storage; any charge for it is not included.", maxEphemeral)
	}
	return lines, ""
}

// parseTaskCPU reads the task-level cpu value: an integer of CPU units (1024 = 1 vCPU) or a string such as "1 vCPU".
func parseTaskCPU(s string) (float64, bool) {
	s = strings.TrimSpace(s)
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		if n <= 0 {
			return 0, false
		}
		return float64(n) / 1024, true
	}
	low := strings.ToLower(s)
	if strings.HasSuffix(low, "vcpu") {
		v, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(low, "vcpu")), 64)
		if err == nil && v > 0 {
			return v, true
		}
	}
	return 0, false
}

// parseTaskMemoryGB reads the task-level memory value: an integer of MiB (1024 = 1 GB) or a string such as "1 GB".
func parseTaskMemoryGB(s string) (float64, bool) {
	s = strings.TrimSpace(s)
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		if n <= 0 {
			return 0, false
		}
		return float64(n) / 1024, true
	}
	low := strings.ToLower(s)
	if strings.HasSuffix(low, "gb") {
		v, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(low, "gb")), 64)
		if err == nil && v > 0 {
			return v, true
		}
	}
	return 0, false
}
