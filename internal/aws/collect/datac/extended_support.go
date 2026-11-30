package datac

import (
	"context"
	"strconv"
	"strings"

	"github.com/moveinfra/costmap/internal/aws/price"
)

const (
	// lifecycleDisabled is the EngineLifecycleSupport value of a database that is opted out of RDS Extended Support:
	// AWS upgrades it at the end of standard support instead of charging the surcharge.
	lifecycleDisabled = "open-source-rds-extended-support-disabled"

	// extSupportCaveat names the surcharge on the instance-hours lines of the engines that can have it.
	extSupportCaveat = "RDS Extended Support surcharge (per vCPU-hour) once the engine major version is past its end of standard support"
)

// extSupportEngines maps the API engines that can be in RDS Extended Support to the price list databaseEngine.
var extSupportEngines = map[string]string{
	"postgres":          "PostgreSQL",
	"mysql":             "MySQL",
	"aurora-postgresql": "Aurora PostgreSQL",
	"aurora-mysql":      "Aurora MySQL",
}

// extSupportMajor returns the engineMajorVersion value of the price list for an engine version: the first number for
// PostgreSQL 10 and later ("13.15" -> "13"), the first two numbers otherwise ("8.0.35" -> "8.0",
// "5.7.mysql_aurora.2.11.2" -> "5.7", "9.6.24" -> "9.6"). It returns "" when the version cannot be read.
func extSupportMajor(engine, version string) string {
	parts := strings.Split(strings.TrimSpace(version), ".")
	n := 2
	if engine == "postgres" || engine == "aurora-postgresql" {
		if v, err := strconv.Atoi(parts[0]); err == nil && v >= 10 {
			n = 1
		}
	}
	if len(parts) < n {
		return ""
	}
	for _, p := range parts[:n] {
		if _, err := strconv.Atoi(p); err != nil {
			return ""
		}
	}
	return strings.Join(parts[:n], ".")
}

// extendedSupport decides what the RDS Extended Support surcharge means for a provisioned database of the given
// engine, engine version and EngineLifecycleSupport value.
//
// The surcharge is billed per vCPU-hour from the day after the end of standard support of the major version, at a
// rate that depends on the year. The Describe calls this collector uses report neither that date nor the year, so
// the surcharge is never priced here. Instead:
//   - reason is set when the price list has a surcharge product for the major version and the database is not opted
//     out: the instance hours alone could be less than half of the list cost, so the caller shows "not priced";
//   - caveat is set when the price list has no such product today: the caller names the surcharge in the note of the
//     instance-hours line;
//   - both are empty for engines without Extended Support and for databases that are opted out.
//
// Verified in the price list on 2026-11-29: the products carry databaseEngine, engineMajorVersion ("13", "8.0",
// "5.7" also for Aurora MySQL 2) and usage types "ExtendedSupport:Yr1-Yr2:<engine><major>" and
// "ExtendedSupport:Yr3:..." in vCPU-hour; Aurora Serverless v2 has its own "ASv2-ExtendedSupport:..." products.
func (s *scope) extendedSupport(ctx context.Context, engine, version, lifecycle string) (caveat, reason string) {
	name, ok := extSupportEngines[engine]
	if !ok || lifecycle == lifecycleDisabled {
		return "", ""
	}
	const tail = " it is not priced instead of shown too low."
	major := extSupportMajor(engine, version)
	if major == "" {
		return "", "The API did not report a readable engine version, so CostMap cannot tell whether the RDS Extended " +
			"Support surcharge applies;" + tail
	}
	p, err := s.rawLookup(ctx, price.Query{ServiceCode: rdsService, Filters: map[string]string{
		"databaseEngine": name, "engineMajorVersion": major,
	}, UsageType: "ExtendedSupport:Yr1-Yr2:*"})
	switch {
	case err == nil:
		rate := ""
		if p.USD > 0 && p.Unit != "" {
			rate = " (" + usd(p.USD) + " per " + p.Unit + " in years 1 and 2, on top of the instance hours)"
		}
		return "", "The price list has an RDS Extended Support surcharge for " + name + " " + major + rate +
			" and this database is not opted out of Extended Support. CostMap cannot read whether the surcharge has " +
			"started or which year applies, so" + tail
	case errorsIsNoPrice(err):
		return extSupportCaveat, ""
	}
	return "", "CostMap could not check the price list for an RDS Extended Support surcharge for " + name + " " + major +
		" (" + errText(err) + ");" + tail
}
