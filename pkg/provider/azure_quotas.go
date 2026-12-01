package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/arm"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/runtime"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/compute/armcompute"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/network/armnetwork"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/storage/armstorage"
	"github.com/samber/lo"

	"github.com/pluralsh/plural-cli/pkg/utils"
)

// Azure bootstrap mgmt cluster defaults (pluralsh/bootstrap terraform/clouds/azure):
// system pool 2× Standard_D2s_v3 + user pool 3× Standard_D4s_v3 = 16 DSv3 vCPUs.
const (
	azureMgmtDSv3vCPUs     = 16
	azureMgmtMaxDSv3vCPUs  = 84  // system 4 + user max 20×4
	azureMgmtUpgradeDSv3   = 164 // blue/green overlap worst case
	azurePostgresHAvCores  = 8   // GP_Standard_D4s_v3 primary + zone-redundant standby
	azureMgmtVNets         = 1
	azureCoreInfraVNets    = 3 // mgmt + dev + prod
	azureCloudPublicIPs    = 1 // AKS outbound
	azureSelfHostPublicIPs = 2 // outbound + Traefik
	azureCloudLBs          = 1
	azureSelfHostLBs       = 2
)

type azureQuotaDemand struct {
	name       string
	usageNames []string // Azure usage name.value candidates
	usage      float64
	requested  float64
	limit      float64
	localized  string
	severity   quotaSeverity
	guidance   string
}

func azureQuotaExceeded(demand azureQuotaDemand) bool {
	if demand.limit <= 0 {
		return false
	}
	return demand.usage+demand.requested > demand.limit
}

func (az *AzureProvider) testQuotaAvailability() error {
	ctx := context.Background()
	subscriptionID := utils.ToString(az.Context()["SubscriptionId"])
	if subscriptionID == "" {
		return fmt.Errorf("azure subscription id is missing from provider context")
	}

	cred, err := azidentity.NewDefaultAzureCredential(nil)
	if err != nil {
		return fmt.Errorf("unable to create azure credential: %w", err)
	}

	usage, err := collectAzureQuotaUsage(ctx, cred, subscriptionID, az.Region(), utils.ToString(az.Context()["StorageAccount"]), cloudFlag)
	if err != nil {
		return fmt.Errorf("unable to verify Azure quota usage: %w", err)
	}

	demands := buildAzureQuotaDemands(usage, cloudFlag)
	var failures, warnings []string
	for _, demand := range demands {
		if demand.limit <= 0 {
			msg := fmt.Sprintf("%s: could not resolve usage/limit for names %v", demand.name, demand.usageNames)
			if demand.severity == severityRequired {
				failures = append(failures, msg)
			} else {
				warnings = append(warnings, msg)
			}
			continue
		}
		if !azureQuotaExceeded(demand) {
			continue
		}
		msg := formatAzureQuotaMessage(demand, az.Region())
		if demand.severity == severityRequired {
			failures = append(failures, msg)
		} else {
			warnings = append(warnings, msg)
		}
	}

	if len(warnings) > 0 {
		utils.Warn("\nQuota warnings for upcoming core-infra (non-blocking — raise before approving that stack):\n")
		for _, warning := range warnings {
			utils.Warn("- %s\n", warning)
		}
	}

	if len(failures) > 0 {
		return fmt.Errorf("one or more Azure quota limits need attention:\n- %s", strings.Join(failures, "\n- "))
	}
	return nil
}

func formatAzureQuotaMessage(demand azureQuotaDemand, region string) string {
	available := demand.limit - demand.usage
	msg := fmt.Sprintf(
		"%s: need %s, have %s available (limit %s, used %s) — %s",
		demand.name,
		formatQuotaNumber(demand.requested),
		formatQuotaNumber(available),
		formatQuotaNumber(demand.limit),
		formatQuotaNumber(demand.usage),
		lo.Ternary(demand.localized != "", demand.localized, strings.Join(demand.usageNames, "/")),
	)
	if demand.guidance != "" {
		msg += "; " + demand.guidance
	}
	msg += fmt.Sprintf("\n    https://portal.azure.com/#view/Microsoft_Azure_Capacity/QuotaMenuBlade/~/myQuotas (region %s)", region)
	return msg
}

type azureUsageEntry struct {
	current   float64
	limit     float64
	localized string
}

type azureQuotaUsage struct {
	entries              map[string]azureUsageEntry
	postgres             map[string]azureUsageEntry
	storageAccountExists bool
}

func buildAzureQuotaDemands(usage azureQuotaUsage, cloud bool) []azureQuotaDemand {
	publicIPs := float64(azureSelfHostPublicIPs)
	loadBalancers := float64(azureSelfHostLBs)
	if cloud {
		publicIPs = azureCloudPublicIPs
		loadBalancers = azureCloudLBs
	}

	storageRequested := float64(1)
	if usage.storageAccountExists {
		storageRequested = 0
	}

	demands := []azureQuotaDemand{
		withAzureUsage(usage, azureQuotaDemand{
			name: "Standard DSv3 Family vCPUs", usageNames: []string{"standardDSv3Family"},
			requested: azureMgmtDSv3vCPUs, severity: severityRequired,
			guidance: "2× Standard_D2s_v3 system nodes + 3× Standard_D4s_v3 user nodes",
		}),
		withAzureUsage(usage, azureQuotaDemand{
			name: "Total regional vCPUs", usageNames: []string{"cores"},
			requested: azureMgmtDSv3vCPUs, severity: severityRequired,
		}),
		withAzureUsage(usage, azureQuotaDemand{
			name: "Total regional vCPUs (autoscaling headroom)", usageNames: []string{"cores"},
			requested: azureMgmtMaxDSv3vCPUs, severity: severityRequired,
			guidance: "configured max size of the management node pools",
		}),
		withAzureUsage(usage, azureQuotaDemand{
			name: "Total regional vCPUs (blue/green headroom)", usageNames: []string{"cores"},
			requested: azureMgmtUpgradeDSv3, severity: severityRequired,
			guidance: "worst-case overlap during blue/green node pool upgrades",
		}),
		withAzureUsage(usage, azureQuotaDemand{
			name: "Standard DSv3 Family vCPUs (autoscaling headroom)", usageNames: []string{"standardDSv3Family"},
			requested: azureMgmtMaxDSv3vCPUs, severity: severityRequired,
			guidance: "configured max size of the management node pools",
		}),
		withAzureUsage(usage, azureQuotaDemand{
			name: "Standard DSv3 Family vCPUs (blue/green headroom)", usageNames: []string{"standardDSv3Family"},
			requested: azureMgmtUpgradeDSv3, severity: severityRequired,
			guidance: "worst-case overlap during blue/green node pool upgrades",
		}),
		withAzureUsage(usage, azureQuotaDemand{
			name: "Virtual networks", usageNames: []string{"VirtualNetworks"},
			requested: azureMgmtVNets, severity: severityRequired,
		}),
		withAzureUsage(usage, azureQuotaDemand{
			name: "Virtual networks (incl. core-infra)", usageNames: []string{"VirtualNetworks"},
			requested: azureCoreInfraVNets, severity: severityWarning,
			guidance: "mgmt + dev + prod VNets",
		}),
		withAzureUsage(usage, azureQuotaDemand{
			name: "Standard public IP addresses",
			usageNames: []string{
				"StandardSkuPublicIpAddresses",
				"IPv4StandardSkuPublicIpAddresses",
				"PublicIPAddresses",
			},
			requested: publicIPs, severity: severityRequired,
			guidance: "AKS outbound IP plus Traefik ingress when self-hosted",
		}),
		withAzureUsage(usage, azureQuotaDemand{
			name: "Standard load balancers",
			usageNames: []string{
				"StandardSkuLoadBalancers",
				"LoadBalancers",
			},
			requested: loadBalancers, severity: severityRequired,
		}),
		withAzureUsage(usage, azureQuotaDemand{
			name: "Storage accounts", usageNames: []string{"StorageAccounts"},
			requested: storageRequested, severity: severityRequired,
			guidance: "Terraform state storage account created by the CLI before apply",
		}),
		withAzureUsage(usage, azureQuotaDemand{
			name: "AKS managed clusters", usageNames: []string{"ManagedClusters", "ManagedClusterCount", "managedClusters"},
			requested: 1, severity: severityRequired,
		}),
	}

	if !cloud {
		demands = append(demands, withAzureUsageMap(usage.postgres, azureQuotaDemand{
			name: "PostgreSQL Flexible Server vCores",
			usageNames: []string{
				"standardDSv3Family",
				"standardDDSv3Family",
				"cores",
			},
			requested: azurePostgresHAvCores, severity: severityRequired,
			guidance: "GP_Standard_D4s_v3 primary + zone-redundant standby (8 vCores)",
		}))
	}

	return demands
}

func withAzureUsage(usage azureQuotaUsage, demand azureQuotaDemand) azureQuotaDemand {
	return withAzureUsageMap(usage.entries, demand)
}

func withAzureUsageMap(entries map[string]azureUsageEntry, demand azureQuotaDemand) azureQuotaDemand {
	entry, ok := findAzureUsage(entries, demand.usageNames...)
	if !ok {
		return demand
	}
	demand.usage = entry.current
	demand.limit = entry.limit
	demand.localized = entry.localized
	return demand
}

func findAzureUsage(entries map[string]azureUsageEntry, names ...string) (azureUsageEntry, bool) {
	for _, name := range names {
		if entry, ok := entries[name]; ok {
			return entry, true
		}
		// Case-insensitive fallback.
		for key, entry := range entries {
			if strings.EqualFold(key, name) {
				return entry, true
			}
		}
	}
	return azureUsageEntry{}, false
}

func collectAzureQuotaUsage(ctx context.Context, cred azcore.TokenCredential, subscriptionID, region, storageAccount string, cloud bool) (azureQuotaUsage, error) {
	usage := azureQuotaUsage{
		entries:  map[string]azureUsageEntry{},
		postgres: map[string]azureUsageEntry{},
	}

	if err := collectAzureComputeUsages(ctx, cred, subscriptionID, region, usage.entries); err != nil {
		return usage, err
	}
	if err := collectAzureNetworkUsages(ctx, cred, subscriptionID, region, usage.entries); err != nil {
		return usage, err
	}
	if err := collectAzureStorageUsages(ctx, cred, subscriptionID, region, storageAccount, &usage); err != nil {
		return usage, err
	}
	if err := collectAzureProviderUsages(ctx, cred, subscriptionID, "Microsoft.ContainerService", region, "", []string{"2025-01-01", "2024-10-01"}, usage.entries); err != nil {
		return usage, err
	}
	if cloud {
		return usage, nil
	}
	// Flexible Server quotas live under .../resourceType/flexibleServers/usages.
	// Leave postgres map empty on failure so the demand surfaces a clear resolve error.
	_ = collectAzureProviderUsages(ctx, cred, subscriptionID, "Microsoft.DBforPostgreSQL", region, "/resourceType/flexibleServers", []string{"2023-12-01-preview", "2024-08-01"}, usage.postgres)
	return usage, nil
}

func collectAzureComputeUsages(ctx context.Context, cred azcore.TokenCredential, subscriptionID, region string, entries map[string]azureUsageEntry) error {
	client, err := armcompute.NewUsageClient(subscriptionID, cred, nil)
	if err != nil {
		return err
	}
	pager := client.NewListPager(region, nil)
	for pager.More() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return err
		}
		for _, item := range page.Value {
			name := lo.FromPtr(item.Name)
			putAzureUsage(entries, name.Value, name.LocalizedValue, intPtr32ToFloat(item.CurrentValue), intPtr64ToFloat(item.Limit))
		}
	}
	return nil
}

func collectAzureNetworkUsages(ctx context.Context, cred azcore.TokenCredential, subscriptionID, region string, entries map[string]azureUsageEntry) error {
	client, err := armnetwork.NewUsagesClient(subscriptionID, cred, nil)
	if err != nil {
		return err
	}
	pager := client.NewListPager(region, nil)
	for pager.More() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return err
		}
		for _, item := range page.Value {
			name := lo.FromPtr(item.Name)
			putAzureUsage(entries, name.Value, name.LocalizedValue, intPtr64ToFloat(item.CurrentValue), intPtr64ToFloat(item.Limit))
		}
	}
	return nil
}

func collectAzureStorageUsages(ctx context.Context, cred azcore.TokenCredential, subscriptionID, region, storageAccount string, usage *azureQuotaUsage) error {
	client, err := armstorage.NewUsagesClient(subscriptionID, cred, nil)
	if err != nil {
		return err
	}
	pager := client.NewListByLocationPager(region, nil)
	for pager.More() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return err
		}
		for _, item := range page.Value {
			name := lo.FromPtr(item.Name)
			putAzureUsage(usage.entries, name.Value, name.LocalizedValue, intPtr32ToFloat(item.CurrentValue), intPtr32ToFloat(item.Limit))
		}
	}

	if storageAccount == "" {
		return nil
	}
	accounts, err := armstorage.NewAccountsClient(subscriptionID, cred, nil)
	if err != nil {
		return err
	}
	pagerAccounts := accounts.NewListPager(nil)
	for pagerAccounts.More() {
		page, err := pagerAccounts.NextPage(ctx)
		if err != nil {
			return err
		}
		for _, account := range page.Value {
			if account.Name != nil && strings.EqualFold(*account.Name, storageAccount) {
				usage.storageAccountExists = true
				return nil
			}
		}
	}
	return nil
}

func intPtr32ToFloat(v *int32) float64 {
	if v == nil {
		return 0
	}
	return float64(*v)
}

func intPtr64ToFloat(v *int64) float64 {
	if v == nil {
		return 0
	}
	return float64(*v)
}

func putAzureUsage(entries map[string]azureUsageEntry, value, localized *string, current, limit float64) {
	if value == nil || *value == "" {
		return
	}
	entry := azureUsageEntry{current: current, limit: limit}
	if localized != nil {
		entry.localized = *localized
	}
	entries[*value] = entry
}

type armUsageName struct {
	Value          *string `json:"value"`
	LocalizedValue *string `json:"localizedValue"`
}

type armUsage struct {
	CurrentValue *int32        `json:"currentValue"`
	Limit        *int64        `json:"limit"`
	Name         *armUsageName `json:"name"`
}

type armUsageList struct {
	Value []armUsage `json:"value"`
}

func collectAzureProviderUsages(ctx context.Context, cred azcore.TokenCredential, subscriptionID, provider, region, pathSuffix string, apiVersions []string, entries map[string]azureUsageEntry) error {
	var lastErr error
	for _, apiVersion := range apiVersions {
		if err := collectAzureProviderUsagesOnce(ctx, cred, subscriptionID, provider, region, pathSuffix, apiVersion, entries); err != nil {
			lastErr = err
			continue
		}
		return nil
	}
	if lastErr == nil {
		return fmt.Errorf("no api versions provided for %s usages", provider)
	}
	return lastErr
}

func collectAzureProviderUsagesOnce(ctx context.Context, cred azcore.TokenCredential, subscriptionID, provider, region, pathSuffix, apiVersion string, entries map[string]azureUsageEntry) error {
	client, err := arm.NewClient("plural.azure.usages", "v1.0.0", cred, nil)
	if err != nil {
		return err
	}

	path := fmt.Sprintf("/subscriptions/%s/providers/%s/locations/%s%s/usages", subscriptionID, provider, region, pathSuffix)
	req, err := runtime.NewRequest(ctx, http.MethodGet, runtime.JoinPaths(client.Endpoint(), path))
	if err != nil {
		return err
	}
	reqQP := req.Raw().URL.Query()
	reqQP.Set("api-version", apiVersion)
	req.Raw().URL.RawQuery = reqQP.Encode()

	resp, err := client.Pipeline().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if !runtime.HasStatusCode(resp, http.StatusOK) {
		return runtime.NewResponseError(resp)
	}

	var list armUsageList
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		return err
	}
	for i := range list.Value {
		item := list.Value[i]
		var value, localized *string
		if item.Name != nil {
			value = item.Name.Value
			localized = item.Name.LocalizedValue
		}
		putAzureUsage(entries, value, localized, intPtr32ToFloat(item.CurrentValue), intPtr64ToFloat(item.Limit))
	}
	return nil
}
