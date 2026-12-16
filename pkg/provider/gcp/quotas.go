package gcp

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	cloudquotas "cloud.google.com/go/cloudquotas/apiv1"
	cloudquotaspb "cloud.google.com/go/cloudquotas/apiv1/cloudquotaspb"
	compute "cloud.google.com/go/compute/apiv1"
	"cloud.google.com/go/compute/apiv1/computepb"
	"google.golang.org/api/iterator"
	"google.golang.org/api/option"
	"google.golang.org/api/sqladmin/v1"

	"github.com/pluralsh/plural-cli/pkg/provider/preflights"
)

// Bootstrap mgmt defaults (pluralsh/bootstrap terraform/clouds/gcp):
// regional GKE with one active n2-standard-4 pool (initial_node_count=1 per zone),
// db-custom-4-8192 Cloud SQL with REGIONAL HA, one VPC, public node IPs.
const (
	gcpN2vCPUsPerNode       = 4
	gcpBootDiskGiBPerNode   = 100
	gcpCloudSQLHAVcpus      = 8 // primary 4 + standby 4
	gcpMgmtNetworks         = 1
	gcpCoreInfraNetworks    = 3 // mgmt + dev + prod
	gcpCloudSQLPublicIPs    = 1
	gcpIngressPublicIPs     = 1
	gcpCloudSQLQuotaID      = "CPUS-per-project-per-region"
	gcpSQLAdminService      = "sqladmin.googleapis.com"
	quotaMetricN2CPUs       = "N2_CPUS"
	quotaMetricNetworks     = "NETWORKS"
	quotaMetricInUseAddrs   = "IN_USE_ADDRESSES"
	quotaMetricDisksTotalGB = "DISKS_TOTAL_GB"
)

var cloudFlag bool

// SetCloudFlag mirrors provider.SetCloudFlag for quota demand selection.
func SetCloudFlag(cloud bool) {
	cloudFlag = cloud
}

type quotaSeverity int

const (
	severityRequired quotaSeverity = iota
	severityWarning
)

type gcpQuotaDemand struct {
	name      string
	metric    string
	usage     float64
	requested float64
	limit     float64
	severity  quotaSeverity
	guidance  string
}

func gcpQuotaExceeded(demand gcpQuotaDemand) bool {
	if demand.limit <= 0 {
		return false
	}
	return demand.usage+demand.requested > demand.limit
}

func (in *Provider) QuotaPreflights() []*preflights.Preflight {
	return []*preflights.Preflight{preflights.NewQuotaCheck("GCP", cloudFlag, in.checkQuotas)}
}

func (in *Provider) checkQuotas(ctx context.Context, cloud bool) ([]preflights.Quota, error) {
	projectID, err := in.project()
	if err != nil {
		return nil, err
	}

	usage, err := collectGCPQuotaUsage(ctx, projectID, in.Region(), cloud)
	if err != nil {
		return nil, fmt.Errorf("unable to verify GCP quota usage: %w", err)
	}

	demands := buildGCPQuotaDemands(usage, cloud)
	return gcpQuotaResults(demands, in.Region(), projectID), nil
}

func gcpQuotaURL(projectID, metric, region string) string {
	return "https://console.cloud.google.com/iam-admin/quotas?" + url.Values{"project": {projectID}, "metric": {metric}, "location": {region}}.Encode()
}

func gcpQuotaResults(demands []gcpQuotaDemand, region, projectID string) []preflights.Quota {
	rows := make([]preflights.Quota, 0, len(demands))
	for _, demand := range demands {
		row := preflights.Quota{
			Name: demand.name, Guidance: demand.guidance, URL: gcpQuotaURL(projectID, demand.metric, region),
			Used: demand.usage, Needed: demand.requested, Limit: demand.limit,
			Advisory: demand.severity == severityWarning,
		}
		if demand.limit <= 0 {
			row.Unknown = true
			row.Issue = fmt.Sprintf("%s (%s): could not resolve quota limit", demand.name, demand.metric)
			if demand.guidance != "" {
				row.Issue += " — " + demand.guidance
			}
		} else if gcpQuotaExceeded(demand) {
			row.Issue = formatGCPQuotaMessage(demand, region, projectID)
		}
		rows = append(rows, row)
	}
	return rows
}

func formatGCPQuotaMessage(demand gcpQuotaDemand, region, projectID string) string {
	available := demand.limit - demand.usage
	msg := fmt.Sprintf(
		"%s (%s): need %s, have %s available (limit %s, used %s)",
		demand.name,
		demand.metric,
		formatQuotaNumber(demand.requested),
		formatQuotaNumber(available),
		formatQuotaNumber(demand.limit),
		formatQuotaNumber(demand.usage),
	)
	if demand.guidance != "" {
		msg += "; " + demand.guidance
	}
	msg += "\n    " + gcpQuotaURL(projectID, demand.metric, region)
	return msg
}

func formatQuotaNumber(v float64) string {
	if v == 0 || v >= 10 || v == float64(int64(v)) {
		return fmt.Sprintf("%.0f", v)
	}
	return fmt.Sprintf("%.3f", v)
}

type gcpQuotaUsage struct {
	zones          int
	n2CPUs         float64
	n2CPUsLimit    float64
	networks       float64
	networksLimit  float64
	inUseAddresses float64
	inUseAddrLimit float64
	disksGiB       float64
	disksLimitGiB  float64
	sqlCPUs        float64
	sqlCPUsLimit   float64
}

func buildGCPQuotaDemands(usage gcpQuotaUsage, cloud bool) []gcpQuotaDemand {
	zones := usage.zones
	if zones <= 0 {
		zones = 1
	}

	nodeCPUs := float64(zones * gcpN2vCPUsPerNode)
	diskGiB := float64(zones * gcpBootDiskGiBPerNode)
	publicIPs := float64(zones) // one external IP per regional GKE node
	if !cloud {
		publicIPs += gcpCloudSQLPublicIPs + gcpIngressPublicIPs
	}

	demands := []gcpQuotaDemand{
		{
			name: "N2 CPUs", metric: quotaMetricN2CPUs,
			usage: usage.n2CPUs, requested: nodeCPUs, limit: usage.n2CPUsLimit,
			severity: severityRequired,
			guidance: fmt.Sprintf("%d zones × 1× n2-standard-4", zones),
		},
		{
			name: "N2 CPUs (blue/green headroom)", metric: quotaMetricN2CPUs,
			usage: usage.n2CPUs, requested: nodeCPUs * 2, limit: usage.n2CPUsLimit,
			severity: severityWarning,
			guidance: "recommended if blue and green pools overlap during upgrades",
		},
		{
			name: "VPC networks", metric: quotaMetricNetworks,
			usage: usage.networks, requested: gcpMgmtNetworks, limit: usage.networksLimit,
			severity: severityRequired,
		},
		{
			name: "VPC networks (incl. core-infra)", metric: quotaMetricNetworks,
			usage: usage.networks, requested: gcpCoreInfraNetworks, limit: usage.networksLimit,
			severity: severityWarning,
			guidance: "mgmt + dev + prod networks",
		},
		{
			name: "In-use external IP addresses", metric: quotaMetricInUseAddrs,
			usage: usage.inUseAddresses, requested: publicIPs, limit: usage.inUseAddrLimit,
			severity: severityRequired,
			guidance: "GKE node public IPs, plus Cloud SQL and Traefik when self-hosted",
		},
		{
			name: "Persistent disk (GiB)", metric: quotaMetricDisksTotalGB,
			usage: usage.disksGiB, requested: diskGiB, limit: usage.disksLimitGiB,
			severity: severityRequired,
			guidance: fmt.Sprintf("%d zones × %d GiB boot disks", zones, gcpBootDiskGiBPerNode),
		},
	}

	if !cloud {
		sqlSeverity := severityRequired
		sqlGuidance := "db-custom-4-8192 with REGIONAL HA (primary + standby)"
		if usage.sqlCPUsLimit <= 0 {
			// Cloud Quotas API is optional; without it we still check usage-side
			// compute quotas and warn instead of blocking the whole preflight.
			sqlSeverity = severityWarning
			sqlGuidance = "could not resolve limit — enable cloudquotas.googleapis.com to enforce this check"
		}
		demands = append(demands, gcpQuotaDemand{
			name: "Cloud SQL CPUs", metric: "sqladmin.googleapis.com/cpus",
			usage: usage.sqlCPUs, requested: gcpCloudSQLHAVcpus, limit: usage.sqlCPUsLimit,
			severity: sqlSeverity,
			guidance: sqlGuidance,
		})
	}

	return demands
}

func collectGCPQuotaUsage(ctx context.Context, projectID, region string, cloud bool) (gcpQuotaUsage, error) {
	usage := gcpQuotaUsage{}

	regionsClient, err := compute.NewRegionsRESTClient(ctx)
	if err != nil {
		return usage, fmt.Errorf("create regions client: %w", err)
	}
	defer regionsClient.Close()

	regionInfo, err := regionsClient.Get(ctx, &computepb.GetRegionRequest{
		Project: projectID,
		Region:  region,
	})
	if err != nil {
		return usage, fmt.Errorf("get region %s: %w", region, err)
	}

	usage.zones = countRegionZones(regionInfo.GetZones())
	for _, quota := range regionInfo.GetQuotas() {
		metric := quota.GetMetric()
		limit := quota.GetLimit()
		used := quota.GetUsage()
		switch metric {
		case quotaMetricN2CPUs:
			usage.n2CPUs = used
			usage.n2CPUsLimit = limit
		case quotaMetricInUseAddrs:
			usage.inUseAddresses = used
			usage.inUseAddrLimit = limit
		case quotaMetricDisksTotalGB:
			usage.disksGiB = used
			usage.disksLimitGiB = limit
		}
	}

	// NETWORKS is a project-wide quota; it is not present on region responses.
	if err := fillProjectNetworkQuota(ctx, projectID, &usage); err != nil {
		return usage, err
	}

	if cloud {
		return usage, nil
	}

	sqlUsage, err := sumCloudSQLInstanceCPUs(ctx, projectID, region)
	if err != nil {
		return usage, fmt.Errorf("list cloud sql instances: %w", err)
	}
	usage.sqlCPUs = sqlUsage

	sqlLimit, err := lookupCloudSQLCPUQuota(ctx, projectID, region)
	// An unavailable optional API is reported as an advisory row above.
	if err == nil {
		usage.sqlCPUsLimit = sqlLimit
	}
	return usage, nil
}

func fillProjectNetworkQuota(ctx context.Context, projectID string, usage *gcpQuotaUsage) error {
	projectsClient, err := compute.NewProjectsRESTClient(ctx)
	if err != nil {
		return fmt.Errorf("create projects client: %w", err)
	}
	defer projectsClient.Close()

	projectInfo, err := projectsClient.Get(ctx, &computepb.GetProjectRequest{Project: projectID})
	if err != nil {
		return fmt.Errorf("get project %s: %w", projectID, err)
	}
	for _, quota := range projectInfo.GetQuotas() {
		if quota.GetMetric() == quotaMetricNetworks {
			usage.networks = quota.GetUsage()
			usage.networksLimit = quota.GetLimit()
			return nil
		}
	}
	return nil
}

func countRegionZones(zoneURLs []string) int {
	count := 0
	for _, zoneURL := range zoneURLs {
		if zoneURL != "" {
			count++
		}
	}
	return count
}

func sumCloudSQLInstanceCPUs(ctx context.Context, projectID, region string) (float64, error) {
	svc, err := sqladmin.NewService(ctx)
	if err != nil {
		return 0, err
	}

	var total float64
	err = svc.Instances.List(projectID).Pages(ctx, func(list *sqladmin.InstancesListResponse) error {
		for _, instance := range list.Items {
			if instance == nil || instance.Region != region {
				continue
			}
			if instance.Settings == nil {
				continue
			}
			state := strings.ToUpper(instance.State)
			if state == "STOPPED" || state == "SUSPENDED" {
				continue
			}
			cpus := cpusFromSQLTier(instance.Settings.Tier)
			if strings.EqualFold(instance.Settings.AvailabilityType, "REGIONAL") {
				cpus *= 2
			}
			total += cpus
		}
		return nil
	})
	return total, err
}

func cpusFromSQLTier(tier string) float64 {
	// db-custom-4-8192 → 4 CPUs; db-n1-standard-2 → 2 CPUs.
	parts := strings.Split(strings.ToLower(tier), "-")
	if len(parts) == 0 {
		return 0
	}
	if len(parts) >= 3 && parts[0] == "db" && parts[1] == "custom" {
		cpus, err := strconv.ParseFloat(parts[2], 64)
		if err == nil {
			return cpus
		}
	}
	if len(parts) >= 4 && parts[0] == "db" {
		cpus, err := strconv.ParseFloat(parts[len(parts)-1], 64)
		if err == nil {
			return cpus
		}
	}
	return 0
}

func lookupCloudSQLCPUQuota(ctx context.Context, projectID, region string) (float64, error) {
	client, err := cloudquotas.NewClient(ctx, option.WithScopes("https://www.googleapis.com/auth/cloud-platform"))
	if err != nil {
		return 0, err
	}
	defer client.Close()

	name := fmt.Sprintf("projects/%s/locations/global/services/%s/quotaInfos/%s", projectID, gcpSQLAdminService, gcpCloudSQLQuotaID)
	info, err := client.GetQuotaInfo(ctx, &cloudquotaspb.GetQuotaInfoRequest{Name: name})
	if err != nil {
		return lookupCloudSQLCPUQuotaByList(ctx, client, projectID, region)
	}
	return quotaValueForRegion(info, region), nil
}

func lookupCloudSQLCPUQuotaByList(ctx context.Context, client *cloudquotas.Client, projectID, region string) (float64, error) {
	parent := fmt.Sprintf("projects/%s/locations/global/services/%s", projectID, gcpSQLAdminService)
	it := client.ListQuotaInfos(ctx, &cloudquotaspb.ListQuotaInfosRequest{Parent: parent})
	for {
		info, err := it.Next()
		if errors.Is(err, iterator.Done) {
			return 0, fmt.Errorf("no Cloud SQL CPU quota info found")
		}
		if err != nil {
			return 0, err
		}
		id := strings.ToUpper(info.GetQuotaId())
		metric := strings.ToUpper(info.GetMetric())
		if !strings.Contains(id, "CPU") && !strings.Contains(metric, "CPU") {
			continue
		}
		if value := quotaValueForRegion(info, region); value > 0 {
			return value, nil
		}
	}
}

func quotaValueForRegion(info *cloudquotaspb.QuotaInfo, region string) float64 {
	if info == nil {
		return 0
	}
	var fallback float64
	for _, dim := range info.GetDimensionsInfos() {
		if dim == nil || dim.GetDetails() == nil {
			continue
		}
		value := float64(dim.GetDetails().GetValue())
		if value <= 0 {
			continue
		}
		if dims := dim.GetDimensions(); dims != nil {
			if dims["region"] == region || dims["location"] == region {
				return value
			}
		}
		for _, loc := range dim.GetApplicableLocations() {
			if loc == region || loc == "global" {
				return value
			}
		}
		if fallback == 0 {
			fallback = value
		}
	}
	return fallback
}
