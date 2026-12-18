package provider

import (
	"strings"
	"testing"
)

func TestAzureQuotaExceeded(t *testing.T) {
	demand := azureQuotaDemand{usage: 10, requested: 16, limit: 20}
	if !azureQuotaExceeded(demand) {
		t.Fatal("expected demand to exceed quota")
	}
	demand.limit = 30
	if azureQuotaExceeded(demand) {
		t.Fatal("expected demand to fit quota")
	}
}

func TestBuildAzureQuotaDemandsRequired(t *testing.T) {
	usage := azureQuotaUsage{
		entries: map[string]azureUsageEntry{
			"standardDSv3Family":           {current: 0, limit: 100},
			"cores":                        {current: 0, limit: 100},
			"VirtualNetworks":              {current: 1, limit: 50},
			"StandardSkuPublicIpAddresses": {current: 0, limit: 10},
			"StandardSkuLoadBalancers":     {current: 0, limit: 10},
			"StorageAccounts":              {current: 2, limit: 250},
			"ManagedClusterCount":          {current: 0, limit: 100},
		},
		postgres: map[string]azureUsageEntry{
			"standardDDSv3Family": {current: 0, limit: 64},
		},
	}
	demands := buildAzureQuotaDemands(usage, false)

	required := map[string]float64{}
	warnings := map[string]float64{}
	for _, d := range demands {
		if d.severity == severityRequired {
			required[d.name] = d.requested
		} else {
			warnings[d.name] = d.requested
		}
	}

	expectRequired := map[string]float64{
		"Standard DSv3 Family vCPUs":        azureMgmtDSv3vCPUs,
		"Total regional vCPUs":              azureMgmtDSv3vCPUs,
		"Virtual networks":                  azureMgmtVNets,
		"Standard public IP addresses":      azureSelfHostPublicIPs,
		"Standard load balancers":           azureSelfHostLBs,
		"Storage accounts":                  1,
		"AKS managed clusters":              1,
		"PostgreSQL Flexible Server vCores": azurePostgresHAvCores,
	}
	for name, want := range expectRequired {
		if got, ok := required[name]; !ok {
			t.Errorf("missing required %q", name)
		} else if got != want {
			t.Errorf("%q requested=%v want %v", name, got, want)
		}
	}
	for name := range required {
		if strings.Contains(name, "headroom") {
			t.Errorf("headroom should not be a required demand: %q", name)
		}
	}
	for name := range warnings {
		if strings.Contains(name, "headroom") {
			t.Errorf("headroom should not be displayed as a warning: %q", name)
		}
	}

	if warnings["Virtual networks (incl. core-infra)"] != azureCoreInfraVNets {
		t.Fatalf("core-infra VNet warning = %v", warnings["Virtual networks (incl. core-infra)"])
	}
}

func TestBuildAzureQuotaDemandsCloudSkipsPostgresAndLowersLB(t *testing.T) {
	usage := azureQuotaUsage{entries: map[string]azureUsageEntry{
		"StandardSkuPublicIpAddresses": {limit: 10},
		"StandardSkuLoadBalancers":     {limit: 10},
		"standardDSv3Family":           {limit: 100},
		"cores":                        {limit: 100},
		"VirtualNetworks":              {limit: 50},
		"StorageAccounts":              {limit: 250},
		"ManagedClusterCount":          {limit: 100},
	}}
	demands := buildAzureQuotaDemands(usage, true)
	for _, d := range demands {
		if strings.Contains(d.name, "PostgreSQL") {
			t.Fatalf("cloud mode should skip postgres, got %q", d.name)
		}
		if d.name == "Standard public IP addresses" && d.requested != azureCloudPublicIPs {
			t.Fatalf("cloud public IPs requested=%v", d.requested)
		}
		if d.name == "Standard load balancers" && d.requested != azureCloudLBs {
			t.Fatalf("cloud LBs requested=%v", d.requested)
		}
	}
}

func TestBuildAzureQuotaDemandsSkipsStorageWhenAccountExists(t *testing.T) {
	usage := azureQuotaUsage{
		storageAccountExists: true,
		entries:              map[string]azureUsageEntry{"StorageAccounts": {limit: 250}},
	}
	for _, d := range buildAzureQuotaDemands(usage, true) {
		if d.name == "Storage accounts" && d.requested != 0 {
			t.Fatalf("expected storage requested=0, got %v", d.requested)
		}
	}
}

func TestFindAzureUsage(t *testing.T) {
	entries := map[string]azureUsageEntry{
		"StandardSkuPublicIpAddresses": {current: 1, limit: 10, localized: "Public IPs"},
	}
	got, ok := findAzureUsage(entries, "IPv4StandardSkuPublicIpAddresses", "StandardSkuPublicIpAddresses")
	if !ok || got.limit != 10 {
		t.Fatalf("lookup failed: ok=%v got=%v", ok, got)
	}
}

func TestAzureQuotaResults(t *testing.T) {
	rows := azureQuotaResults([]azureQuotaDemand{
		{name: "vCPUs", requested: 12, usage: 8, limit: 20},
		{name: "Networks", requested: 1},
		{name: "Additional networks", requested: 3, usage: 4, limit: 5, severity: severityWarning},
	}, "eastus")
	if len(rows) != 3 || rows[0].Failed() || !rows[1].Unknown || !rows[1].Blocked() || !rows[2].Failed() || rows[2].Blocked() || !strings.Contains(rows[2].Issue, azureQuotaURL) {
		t.Fatalf("incorrect Azure quota results: %+v", rows)
	}
}
