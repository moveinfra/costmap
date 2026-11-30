// Package viewtest holds a hand-built pair of scans for the tests of view and render: an AWS-like account in USD
// and an UpCloud-like account in EUR, with attached disks and addresses, a not-priced resource, gaps, an upper
// bound, a usage line, findings and billed amounts. All identifiers are placeholders.
package viewtest

import (
	"time"

	"github.com/moveinfra/costmap/internal/fx"
	"github.com/moveinfra/costmap/internal/model"
)

// Rates is the fixed rate the tests convert with.
var Rates = fx.Rates{USDPerEUR: 1.0850, Date: "2026-11-27", Source: fx.SourceECB}

const awsARN = "arn:aws:ec2:eu-central-1:123456789012:"

// Resource ids used by the tests.
const (
	InstanceID   = awsARN + "instance/i-0aaaaaaaaaaaa1111"
	VolumeID     = awsARN + "volume/vol-0aaaaaaaaaaaaa1f3"
	LooseVolume  = awsARN + "volume/vol-0bbbbbbbbbbbb77b0"
	AddressID    = awsARN + "elastic-ip/eipalloc-0cccccccccccc0001"
	SnapshotID   = awsARN + "snapshot/snap-0ddddddddddddd001"
	TrafficID    = "aws.traffic/eu-central-1/internet-out"
	EndpointID   = "arn:aws:sagemaker:eu-central-1:123456789012:endpoint/demo-ep"
	VPCID        = awsARN + "vpc/vpc-0eeeeeeeeeeeee001"
	ServerID     = "00aaaaaa-0000-4000-8000-000000000001"
	ServerDiskID = "01bbbbbb-0000-4000-8000-000000000002"
	ServerIPID   = "upcloud.ip/198.51.100.20"
	ExtraDiskID  = "01cccccc-0000-4000-8000-000000000003"
	GoneServerID = "00dddddd-0000-4000-8000-000000000004"
)

func usd(component string, qty float64, unit string, price, hours float64, amount model.Micros, formula string) model.CostLine {
	return model.CostLine{Component: component, Quantity: qty, Unit: unit, UnitPrice: price, Hours: hours, Amount: amount,
		Currency: "USD", Basis: model.BasisList, Formula: formula, Source: "test fixture", PriceDate: "2026-11-20"}
}

func eur(component string, qty float64, unit string, price, hours float64, amount model.Micros, formula string) model.CostLine {
	l := usd(component, qty, unit, price, hours, amount, formula)
	l.Currency = "EUR"
	return l
}

// AWS returns the AWS-like scan (USD).
func AWS() *model.Scan {
	usage := model.CostLine{Component: "Data transfer out to the internet", Quantity: 13000, Unit: "GB", UnitPrice: 0.09,
		Amount: 1_170_000_000, Currency: "USD", Basis: model.BasisUsage, Formula: "13000 GB x $0.09/GB",
		Source: "test fixture", PriceDate: "2026-11-20", Window: "last 30 days"}
	snap := usd("Snapshot storage", 500, "GB-month", 0.05, 0, 25_000_000, "500 GB x $0.05")
	snap.UpperBound = true
	snap.Note = "Snapshots are incremental; the stored size is at most the volume size."
	iops := usd("Extra IOPS", 1000, "IOPS-month", 0.005, 0, 5_000_000, "1000 x $0.005")
	free := model.CostLine{Component: "VPC", Quantity: 1, Unit: "VPC", Currency: "USD", Basis: model.BasisFree, Source: "test fixture"}

	return &model.Scan{
		AccountID: "acc-aws", AccountName: "prod-aws", Provider: "aws", CloudID: "123456789012", Currency: "USD",
		Started:  time.Date(2026, 11, 29, 21, 38, 0, 0, time.UTC),
		Finished: time.Date(2026, 11, 29, 21, 40, 0, 0, time.UTC),
		Resources: []model.Resource{
			{ID: InstanceID, Provider: "aws", Category: model.Compute, Kind: "aws.ec2.instance", KindLabel: "EC2 instances",
				Name: "production-1", ShortID: "i-…1111", Region: "eu-central-1", Zone: "eu-central-1a", State: "running",
				Type: "t3.medium", Addresses: []string{"203.0.113.10", "10.0.0.10"},
				Lines: []model.CostLine{usd("Instance hours", 1, "instance", 0.0456, 730, 33_288_000, "1 x $0.0456/h x 730 h")},
				Findings: []model.Finding{{Code: "ec2.idle", Badge: "idle", Title: "No measured activity in 14 days.",
					Evidence: "CPU average 3.1%, maximum 9% over 14 days", Saving: 33_288_000, Currency: "USD",
					SavingKind: model.SavingUpper, RuleSource: "costmap"}}},
			{ID: VolumeID, Provider: "aws", Category: model.Storage, Kind: "aws.ec2.volume", KindLabel: "EBS volumes",
				ShortID: "vol-…a1f3", Region: "eu-central-1", Zone: "eu-central-1a", State: "in-use", Type: "gp3 100 GiB",
				AttachedTo: []string{InstanceID},
				Lines: []model.CostLine{
					usd("Storage", 100, "GB-month", 0.0952, 0, 9_520_000, "100 GB x $0.0952"),
					iops,
				}},
			{ID: LooseVolume, Provider: "aws", Category: model.Storage, Kind: "aws.ec2.volume", KindLabel: "EBS volumes",
				ShortID: "vol-…77b0", Region: "eu-central-1", Zone: "eu-central-1a", State: "available", Type: "gp3 500 GiB",
				Lines: []model.CostLine{usd("Storage", 500, "GB-month", 0.0952, 0, 47_600_000, "500 GB x $0.0952")},
				Findings: []model.Finding{
					{Code: "ebs.unattached", Badge: "unattached", Title: "The volume is not attached to an instance.",
						Evidence: "State available", Saving: 47_600_000, Currency: "USD", SavingKind: model.SavingExact, RuleSource: "costmap"},
					{Code: "ebs.old", Badge: "old", Title: "Created more than a year ago.", Evidence: "Created 2025-01-10",
						Saving: 40_000_000, Currency: "USD", SavingKind: model.SavingEstimate, RuleSource: "costmap"},
				}},
			{ID: SnapshotID, Provider: "aws", Category: model.Storage, Kind: "aws.ec2.snapshot", KindLabel: "EBS snapshots",
				ShortID: "snap-…d001", Region: "eu-central-1", State: "completed", Type: "500 GiB",
				Lines: []model.CostLine{snap}},
			{ID: AddressID, Provider: "aws", Category: model.Network, Kind: "aws.ec2.address", KindLabel: "Public IPv4 addresses",
				ShortID: "eipalloc-…0001", Region: "eu-central-1", State: "associated", Addresses: []string{"203.0.113.10"},
				AttachedTo: []string{InstanceID},
				Lines:      []model.CostLine{usd("Public IPv4 address", 1, "address", 0.005, 730, 3_650_000, "1 x $0.005/h x 730 h")}},
			{ID: TrafficID, Provider: "aws", Category: model.Network, Kind: "aws.traffic", KindLabel: "Traffic",
				Name: "internet out", Region: "eu-central-1", Lines: []model.CostLine{usage}},
			{ID: VPCID, Provider: "aws", Category: model.Network, Kind: "aws.ec2.vpc", KindLabel: "VPCs",
				Name: "main", ShortID: "vpc-…e001", Region: "eu-central-1", State: "available", Lines: []model.CostLine{free}},
			{ID: EndpointID, Provider: "aws", Category: model.Other, Kind: "aws.sagemaker.endpoint", KindLabel: "SageMaker endpoints",
				Name: "demo-ep", Region: "eu-central-1", State: "InService",
				NotPricedReason: "Usage-based; CostMap does not price it yet."},
		},
		Gaps: []model.Gap{
			{Scope: "ap-south-1 / ec2", Status: model.GapDenied, Message: "ec2:DescribeInstances"},
			{Scope: "eu-north-1 / lambda", Status: model.GapSkipped, Message: "region not selected"},
		},
		Notes:         []string{"Reserved Instances exist: list prices overstate compute."},
		HoursPerMonth: "730",
		PriceDate:     "2026-11-20",
	}
}

// UpCloud returns the UpCloud-like scan (EUR) with billed amounts and an entry that is billed but deleted.
func UpCloud() *model.Scan {
	included := model.CostLine{Component: "Storage included in the plan", Quantity: 80, Unit: "GB", Currency: "EUR",
		Basis: model.BasisIncluded, Source: "test fixture", Note: "Covered by the plan of web-1."}
	return &model.Scan{
		AccountID: "acc-up", AccountName: "up-main", Provider: "upcloud", CloudID: "example-user", Currency: "EUR",
		Started:  time.Date(2026, 11, 29, 20, 0, 0, 0, time.UTC),
		Finished: time.Date(2026, 11, 29, 20, 1, 0, 0, time.UTC),
		Resources: []model.Resource{
			{ID: ServerID, Provider: "upcloud", Category: model.Compute, Kind: "upcloud.server", KindLabel: "Servers",
				Name: "web-1", ShortID: "00aaaaaa", Region: "de-fra1", Zone: "de-fra1", State: "started", Type: "2xCPU-4GB",
				Addresses: []string{"198.51.100.20"},
				Lines:     []model.CostLine{eur("Server plan", 1, "server", 0.0357, 672, 23_990_400, "1 x €0.0357/h x 672 h")},
				Billed:    &model.Billed{Amount: 21_500_000, Currency: "EUR", Hours: 690, Period: "2026-11"}},
			{ID: ServerDiskID, Provider: "upcloud", Category: model.Storage, Kind: "upcloud.storage", KindLabel: "Storage devices",
				Name: "web-1-disk", ShortID: "01bbbbbb", Region: "de-fra1", Zone: "de-fra1", State: "online", Type: "maxiops 80 GB",
				AttachedTo: []string{ServerID}, Lines: []model.CostLine{included}},
			{ID: ExtraDiskID, Provider: "upcloud", Category: model.Storage, Kind: "upcloud.storage", KindLabel: "Storage devices",
				Name: "data", ShortID: "01cccccc", Region: "de-fra1", Zone: "de-fra1", State: "online", Type: "maxiops 100 GB",
				AttachedTo: []string{ServerID},
				Lines:      []model.CostLine{eur("Storage", 100, "GB", 0.00031, 720, 22_320_000, "100 GB x €0.00031/h x 720 h")},
				Billed:     &model.Billed{Amount: 20_000_000, Currency: "EUR", Period: "2026-11"}},
			{ID: ServerIPID, Provider: "upcloud", Category: model.Network, Kind: "upcloud.ip", KindLabel: "IP addresses",
				Name: "198.51.100.20", Region: "de-fra1", Zone: "de-fra1", State: "attached", Type: "IPv4",
				Addresses: []string{"198.51.100.20"}, AttachedTo: []string{ServerID},
				Lines: []model.CostLine{eur("Public IPv4 address", 1, "address", 0.00417, 720, 3_002_400, "1 x €0.00417/h x 720 h")}},
		},
		HoursPerMonth: "672 for server plans, 720 otherwise",
		PriceDate:     "2026-11-25",
		BilledPeriod:  "2026-11",
		Unseen: []model.Resource{
			{ID: GoneServerID, Provider: "upcloud", Category: model.Compute, Kind: "upcloud.server", KindLabel: "Servers",
				Name: "old-worker", ShortID: "00dddddd", Region: "de-fra1", State: "deleted",
				Billed: &model.Billed{Amount: 3_200_000, Currency: "EUR", Hours: 96, Period: "2026-11"}},
		},
	}
}

// Scans returns both accounts.
func Scans() []*model.Scan { return []*model.Scan{AWS(), UpCloud()} }
