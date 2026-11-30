package upcloud

import (
	"encoding/json"
	"math"
	"testing"
)

func TestStatParsers(t *testing.T) {
	type res struct {
		v  float64
		ok bool
	}
	check := func(name, in string, got res, want res) {
		t.Helper()
		if got.ok != want.ok || math.Abs(got.v-want.v) > 1e-9 {
			t.Errorf("%s(%q) = %v, %v; want %v, %v", name, in, got.v, got.ok, want.v, want.ok)
		}
	}
	for in, want := range map[string]res{
		"0 %": {0, true}, "37 %": {37, true}, "12.5 %": {12.5, true}, "100%": {100, true}, " 3 % ": {3, true},
		"": {}, "%": {}, "3": {}, "3 percent": {}, "8.6 hours": {}, "-3 %": {}, "1,5 %": {}, "NaN %": {}, "1e3 %": {},
	} {
		v, ok := statPercent(in)
		check("statPercent", in, res{v, ok}, want)
	}
	for in, want := range map[string]res{
		"1.2 GiB": {1.2 * (1 << 30), true}, "512 B": {512, true}, "37 GiB": {37 * (1 << 30), true}, "1.5 MiB": {1.5 * (1 << 20), true},
		"2 KiB": {2048, true}, "1 TiB": {1 << 40, true}, "3 GB": {3e9, true}, "0 B": {0, true},
		"4.7 kbps": {}, "15 KiBps": {}, "1.2": {}, "1.2 gib": {}, "1 234 B": {}, "1,2 GiB": {}, "GiB": {}, "1.2.3 GiB": {},
	} {
		v, ok := statBytes(in)
		check("statBytes", in, res{v, ok}, want)
	}
	for in, want := range map[string]res{
		"8.6 hours": {8.6, true}, "16 minutes": {16.0 / 60, true}, "1 hour": {1, true}, "90 seconds": {0.025, true}, "2 days": {48, true},
		"8.6": {}, "8.6 h": {}, "0 %": {}, "3 weeks": {},
	} {
		v, ok := statHours(in)
		check("statHours", in, res{v, ok}, want)
	}
}

func TestStatFixtures(t *testing.T) {
	var cpu, net statAnswer
	if err := json.Unmarshal(fixture(t, "server_stats_cpu_monthly.json"), &cpu); err != nil {
		t.Fatal(err)
	}
	v, ok := cpu.variable("CPU usage %")
	if !ok || v.Average != "0 %" || v.Total != "8.6 hours" {
		t.Errorf("cpu: %+v", v)
	}
	if err := json.Unmarshal(fixture(t, "server_stats_network_bytes_public_monthly.json"), &net); err != nil {
		t.Fatal(err)
	}
	if out, ok := net.variable("Out"); !ok || out.Total != "1.2 GiB" {
		t.Errorf("net out: %+v", out)
	}
	if _, ok := net.variable("Sideways"); ok {
		t.Error("unknown series found")
	}
}

func TestCPUAverageFromHours(t *testing.T) {
	// The real answer of a small web server: "0 %" average and maximum, 8.6 hours of CPU in 30 days on 1 core.
	got, ok := cpuAverage(8.6, 30*24, 1)
	if !ok || got != 1.19 {
		t.Fatalf("cpuAverage = %v, %v; want 1.19", got, ok)
	}
	if got, _ := cpuAverage(48, 24, 2); got != 100 {
		t.Errorf("capped: got %v", got)
	}
	if _, ok := cpuAverage(1, 0, 1); ok {
		t.Error("zero period accepted")
	}
	for plan, want := range map[string]int{"1xCPU-1GB": 1, "4xCPU-8GB": 4, "DEV-1xCPU-1GB": 1, "custom": 0} {
		if got := serverCores(&server{Plan: plan}); got != want {
			t.Errorf("serverCores(%q) = %d, want %d", plan, got, want)
		}
	}
}
