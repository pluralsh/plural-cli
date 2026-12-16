package gcp

import (
	"strings"
	"testing"

	cloudquotaspb "cloud.google.com/go/cloudquotas/apiv1/cloudquotaspb"
)

func TestGCPQuotaExceeded(t *testing.T) {
	demand := gcpQuotaDemand{usage: 10, requested: 12, limit: 20}
	if !gcpQuotaExceeded(demand) {
		t.Fatal("expected demand to exceed quota")
	}
	demand.limit = 30
	if gcpQuotaExceeded(demand) {
		t.Fatal("expected demand to fit quota")
	}
	demand.limit = 0
	if gcpQuotaExceeded(demand) {
		t.Fatal("missing limit should not count as exceeded")
	}
}

func TestBuildGCPQuotaDemandsRequired(t *testing.T) {
	usage := gcpQuotaUsage{
		zones:          3,
		n2CPUsLimit:    72,
		networksLimit:  5,
		inUseAddrLimit: 8,
		disksLimitGiB:  2048,
		sqlCPUsLimit:   10,
	}

	required := map[string]gcpQuotaDemand{}
	warnings := map[string]gcpQuotaDemand{}
	for _, d := range buildGCPQuotaDemands(usage, false) {
		switch d.severity {
		case severityRequired:
			required[d.name] = d
		case severityWarning:
			warnings[d.name] = d
		}
	}

	expectRequired := map[string]float64{
		"N2 CPUs":                      12, // 3 zones × 4
		"VPC networks":                 1,
		"In-use external IP addresses": 5, // 3 nodes + Cloud SQL + Traefik
		"Persistent disk (GiB)":        300,
		"Cloud SQL CPUs":               8,
	}
	for name, want := range expectRequired {
		got, ok := required[name]
		if !ok {
			t.Errorf("missing required demand %q", name)
			continue
		}
		if got.requested != want {
			t.Errorf("%q requested=%v, want %v", name, got.requested, want)
		}
		if got.limit <= 0 {
			t.Errorf("%q should carry the resolved limit", name)
		}
	}

	expectWarnings := map[string]float64{
		"N2 CPUs (blue/green headroom)":   24,
		"VPC networks (incl. core-infra)": 3,
	}
	for name, want := range expectWarnings {
		got, ok := warnings[name]
		if !ok {
			t.Errorf("missing warning demand %q", name)
			continue
		}
		if got.requested != want {
			t.Errorf("warning %q requested=%v, want %v", name, got.requested, want)
		}
	}
}

func TestBuildGCPQuotaDemandsSQLUnresolvedIsWarning(t *testing.T) {
	usage := gcpQuotaUsage{
		zones:          3,
		n2CPUsLimit:    72,
		networksLimit:  5,
		inUseAddrLimit: 8,
		disksLimitGiB:  2048,
		sqlCPUsLimit:   0, // Cloud Quotas API unavailable
	}
	for _, d := range buildGCPQuotaDemands(usage, false) {
		if d.name != "Cloud SQL CPUs" {
			continue
		}
		if d.severity != severityWarning {
			t.Fatalf("unresolved SQL limit severity=%v, want warning", d.severity)
		}
		return
	}
	t.Fatal("missing Cloud SQL CPUs demand")
}

func TestBuildGCPQuotaDemandsCloudSkipsSQLAndLowersIPs(t *testing.T) {
	usage := gcpQuotaUsage{zones: 3, n2CPUsLimit: 72, networksLimit: 5, inUseAddrLimit: 8, disksLimitGiB: 2048}
	for _, d := range buildGCPQuotaDemands(usage, true) {
		if strings.Contains(d.name, "Cloud SQL") {
			t.Errorf("cloud mode should skip %q", d.name)
		}
		if d.name == "In-use external IP addresses" && d.requested != 3 {
			t.Errorf("cloud in-use addresses requested=%v, want 3", d.requested)
		}
	}
}

func TestBuildGCPQuotaDemandsPublicIPShortfall(t *testing.T) {
	usage := gcpQuotaUsage{
		zones:          3,
		n2CPUsLimit:    72,
		networksLimit:  5,
		inUseAddresses: 4,
		inUseAddrLimit: 8,
		disksLimitGiB:  2048,
		sqlCPUsLimit:   10,
	}
	var ips gcpQuotaDemand
	for _, d := range buildGCPQuotaDemands(usage, false) {
		if d.name == "In-use external IP addresses" {
			ips = d
		}
	}
	// need 5, have 8-4=4 available → short
	if !gcpQuotaExceeded(ips) {
		t.Fatalf("expected public IP shortfall: %+v", ips)
	}
}

func TestCPUsFromSQLTier(t *testing.T) {
	if got := cpusFromSQLTier("db-custom-4-8192"); got != 4 {
		t.Fatalf("custom tier = %v, want 4", got)
	}
	if got := cpusFromSQLTier("db-n1-standard-2"); got != 2 {
		t.Fatalf("standard tier = %v, want 2", got)
	}
	if got := cpusFromSQLTier("unknown"); got != 0 {
		t.Fatalf("unknown tier = %v, want 0", got)
	}
}

func TestCountRegionZones(t *testing.T) {
	if got := countRegionZones([]string{
		"https://www.googleapis.com/compute/v1/projects/p/zones/us-central1-a",
		"https://www.googleapis.com/compute/v1/projects/p/zones/us-central1-b",
		"https://www.googleapis.com/compute/v1/projects/p/zones/us-central1-c",
		"",
	}); got != 3 {
		t.Fatalf("zones = %d, want 3", got)
	}
}

func TestQuotaValueForRegion(t *testing.T) {
	info := &cloudquotaspb.QuotaInfo{
		DimensionsInfos: []*cloudquotaspb.DimensionsInfo{
			{
				Dimensions:          map[string]string{"region": "europe-west1"},
				Details:             &cloudquotaspb.QuotaDetails{Value: 20},
				ApplicableLocations: []string{"europe-west1"},
			},
			{
				Dimensions:          map[string]string{"region": "us-central1"},
				Details:             &cloudquotaspb.QuotaDetails{Value: 8},
				ApplicableLocations: []string{"us-central1"},
			},
		},
	}
	if got := quotaValueForRegion(info, "us-central1"); got != 8 {
		t.Fatalf("got %v, want 8", got)
	}
}

func TestFormatGCPQuotaMessage(t *testing.T) {
	msg := formatGCPQuotaMessage(gcpQuotaDemand{
		name:      "In-use external IP addresses",
		metric:    quotaMetricInUseAddrs,
		usage:     4,
		requested: 5,
		limit:     8,
		guidance:  "raise before apply",
	}, "us-central1", "my-project")
	if !strings.Contains(msg, "need 5") || !strings.Contains(msg, "have 4 available") {
		t.Fatalf("expected need/available wording: %s", msg)
	}
	if !strings.Contains(msg, "project=my-project") || !strings.Contains(msg, "location=us-central1") {
		t.Fatalf("expected console deep link: %s", msg)
	}
}

func TestGCPQuotaResults(t *testing.T) {
	rows := gcpQuotaResults([]gcpQuotaDemand{
		{name: "CPUs", metric: "CPUS", usage: 8, requested: 12, limit: 16},
		{name: "Cloud SQL CPUs", metric: "sqladmin.googleapis.com/cpus", requested: 8, severity: severityWarning, guidance: "enable Cloud Quotas"},
	}, "europe-west1", "example-project")
	if len(rows) != 2 || !rows[0].Blocked() || !strings.Contains(rows[0].URL, "project=example-project") || !strings.Contains(rows[0].Issue, rows[0].URL) {
		t.Fatalf("incorrect GCP quota results: %+v", rows)
	}
	if !rows[1].Unknown || rows[1].Blocked() || !strings.Contains(rows[1].Issue, rows[1].Guidance) {
		t.Fatalf("unavailable optional SQL quota should be advisory: %+v", rows[1])
	}
}
