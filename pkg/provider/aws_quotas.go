package provider

import (
	"context"
	"fmt"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/aws-sdk-go-v2/service/eks"
	elbv2 "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2"
	elbv2types "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2/types"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/aws/aws-sdk-go-v2/service/rds"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/servicequotas"

	"github.com/pluralsh/plural-cli/pkg/utils"
)

type quotaSeverity int

const (
	severityRequired quotaSeverity = iota
	severityWarning
)

type awsQuotaDemand struct {
	name      string
	service   string
	code      string
	usage     float64
	requested float64
	severity  quotaSeverity
	guidance  string
	// global quotas (IAM, S3 bucket count) are only exposed in us-east-1.
	global bool
	// knownLimit, when > 0, skips the Service Quotas API (e.g. IAM RolesQuota from GetAccountSummary).
	knownLimit float64
}

func awsQuotaExceeded(demand awsQuotaDemand, quota float64) bool {
	return demand.usage+demand.requested > quota
}

func (awsProvider *AWSProvider) testQuotaAvailability() error {
	ctx := context.Background()
	cfg, err := getAwsConfig(ctx)
	if err != nil {
		return err
	}
	cfg.Region = awsProvider.Region()

	usage, err := collectAWSQuotaUsage(ctx, cfg)
	if err != nil {
		return fmt.Errorf("unable to verify AWS quota usage: %w", err)
	}

	demands := buildAWSQuotaDemands(usage, cloudFlag)
	regionalQuotas := servicequotas.NewFromConfig(cfg)
	globalCfg := cfg.Copy()
	globalCfg.Region = "us-east-1"
	globalQuotas := servicequotas.NewFromConfig(globalCfg)

	var failures, warnings []string
	for _, demand := range demands {
		quota, quotaName, err := resolveAWSQuota(ctx, regionalQuotas, globalQuotas, demand)
		if err != nil {
			msg := fmt.Sprintf("%s (%s/%s): could not verify account quota (%v)", demand.name, demand.service, demand.code, err)
			if demand.severity == severityRequired {
				failures = append(failures, msg)
			} else {
				warnings = append(warnings, msg)
			}
			continue
		}
		if !awsQuotaExceeded(demand, quota) {
			continue
		}
		msg := formatAWSQuotaMessage(demand, quota, quotaName, awsProvider.Region())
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
		return fmt.Errorf("one or more AWS quota limits need attention:\n- %s", strings.Join(failures, "\n- "))
	}
	return nil
}

func formatQuotaNumber(v float64) string {
	if v == 0 || v >= 10 || v == float64(int64(v)) {
		return fmt.Sprintf("%.0f", v)
	}
	return fmt.Sprintf("%.3f", v)
}

func formatAWSQuotaMessage(demand awsQuotaDemand, quota float64, quotaName, region string) string {
	available := quota - demand.usage
	msg := fmt.Sprintf(
		"%s (%s): need %s, have %s available (limit %s, used %s) — %s",
		demand.name,
		demand.code,
		formatQuotaNumber(demand.requested),
		formatQuotaNumber(available),
		formatQuotaNumber(quota),
		formatQuotaNumber(demand.usage),
		quotaName,
	)
	if demand.guidance != "" {
		msg += "; " + demand.guidance
	}
	msg += fmt.Sprintf(
		"\n    https://%s.console.aws.amazon.com/servicequotas/home/services/%s/quotas/%s",
		region,
		demand.service,
		demand.code,
	)
	return msg
}

// buildAWSQuotaDemands returns mgmt required checks and core-infra warning checks.
// When cloud is true (Plural Cloud / --cloud), RDS and NLB demands are omitted.
func buildAWSQuotaDemands(usage awsQuotaUsage, cloud bool) []awsQuotaDemand {
	demands := []awsQuotaDemand{
		{
			name: "EKS clusters", service: "eks", code: "L-1194D53C",
			usage: usage.eksClusters, requested: 1, severity: severityRequired,
		},
		{
			name: "EC2 on-demand standard vCPUs", service: "ec2", code: "L-1216C47A",
			usage: usage.standardVCPU, requested: 12, severity: severityRequired,
			guidance: "3× t3.xlarge workers for the management node group",
		},
		{
			name: "EC2 on-demand standard vCPUs (blue/green headroom)", service: "ec2", code: "L-1216C47A",
			usage: usage.standardVCPU, requested: 24, severity: severityWarning,
			guidance: "recommended headroom if blue and green node groups overlap during upgrades",
		},
		{
			name: "VPCs", service: "vpc", code: "L-F678F1CE",
			usage: usage.vpcs, requested: 1, severity: severityRequired,
		},
		{
			name: "VPCs (incl. core-infra)", service: "vpc", code: "L-F678F1CE",
			usage: usage.vpcs, requested: 3, severity: severityWarning,
			guidance: "mgmt + dev + prod VPCs",
		},
		{
			name: "Internet gateways", service: "vpc", code: "L-A4707A72",
			usage: usage.internetGateways, requested: 1, severity: severityRequired,
		},
		{
			name: "Internet gateways (incl. core-infra)", service: "vpc", code: "L-A4707A72",
			usage: usage.internetGateways, requested: 3, severity: severityWarning,
		},
		{
			name: "NAT gateways per AZ", service: "vpc", code: "L-FE5A380F",
			usage: usage.natGatewaysPerAZ, requested: 1, severity: severityRequired,
			guidance: "mgmt places one NAT gateway in each AZ",
		},
		{
			name: "NAT gateways per AZ (incl. core-infra)", service: "vpc", code: "L-FE5A380F",
			usage: usage.natGatewaysPerAZ, requested: 3, severity: severityWarning,
			guidance: "mgmt + dev + prod each place one NAT per AZ",
		},
		{
			name: "EC2 Elastic IPs", service: "ec2", code: "L-0263D0A3",
			usage: usage.elasticIPs, requested: 3, severity: severityRequired,
			guidance: "one EIP per mgmt NAT gateway",
		},
		{
			name: "EC2 Elastic IPs (incl. core-infra)", service: "ec2", code: "L-0263D0A3",
			usage: usage.elasticIPs, requested: 9, severity: severityWarning,
			guidance: "default EIP quota is often 5; raise before approving core-infra",
		},
		{
			// Service Quotas reports gp3 storage in TiB.
			name: "EBS gp3 storage (TiB)", service: "ebs", code: "L-7A658B76",
			usage: usage.gp3Storage / 1024, requested: 150.0 / 1024, severity: severityRequired,
			guidance: "3× 50 GiB worker root volumes",
		},
		{
			name: "IAM roles", service: "iam", code: "L-FE177D64",
			usage: usage.iamRoles, requested: 20, severity: severityRequired,
			global: true, knownLimit: usage.iamRolesQuota,
		},
		{
			name: "S3 general purpose buckets", service: "s3", code: "L-DC2B2D3D",
			usage: usage.s3Buckets, requested: 1, severity: severityRequired,
			global:   true,
			guidance: "Terraform state bucket created by the CLI before apply",
		},
	}

	if !cloud {
		demands = append(demands,
			awsQuotaDemand{
				name: "RDS DB instances", service: "rds", code: "L-7B6409FD",
				usage: usage.rdsInstances, requested: 1, severity: severityRequired,
			},
			awsQuotaDemand{
				name: "RDS total storage (GiB)", service: "rds", code: "L-7ADDB58A",
				usage: usage.rdsStorage, requested: 20, severity: severityRequired,
			},
			awsQuotaDemand{
				name: "Network Load Balancers", service: "elasticloadbalancing", code: "L-69A177A2",
				usage: usage.networkLoadBalancers, requested: 2, severity: severityRequired,
				guidance: "Traefik internal + internet-facing NLBs",
			},
		)
	}

	return demands
}

type awsQuotaUsage struct {
	eksClusters          float64
	standardVCPU         float64
	vpcs                 float64
	internetGateways     float64
	natGatewaysPerAZ     float64 // max NAT gateways in any single AZ
	elasticIPs           float64
	gp3Storage           float64
	rdsInstances         float64
	rdsStorage           float64
	iamRoles             float64
	iamRolesQuota        float64
	s3Buckets            float64
	networkLoadBalancers float64
}

func collectAWSQuotaUsage(ctx context.Context, cfg aws.Config) (awsQuotaUsage, error) {
	usage := awsQuotaUsage{}
	ec2Client := ec2.NewFromConfig(cfg)

	for paginator := ec2.NewDescribeVpcsPaginator(ec2Client, &ec2.DescribeVpcsInput{}); paginator.HasMorePages(); {
		page, err := paginator.NextPage(ctx)
		if err != nil {
			return usage, err
		}
		usage.vpcs += float64(len(page.Vpcs))
	}

	igwPaginator := ec2.NewDescribeInternetGatewaysPaginator(ec2Client, &ec2.DescribeInternetGatewaysInput{})
	for igwPaginator.HasMorePages() {
		page, err := igwPaginator.NextPage(ctx)
		if err != nil {
			return usage, err
		}
		usage.internetGateways += float64(len(page.InternetGateways))
	}

	natSubnetIDs := make([]string, 0)
	natPaginator := ec2.NewDescribeNatGatewaysPaginator(ec2Client, &ec2.DescribeNatGatewaysInput{})
	for natPaginator.HasMorePages() {
		page, err := natPaginator.NextPage(ctx)
		if err != nil {
			return usage, err
		}
		for _, nat := range page.NatGateways {
			if nat.State == ec2types.NatGatewayStateDeleted {
				continue
			}
			if nat.SubnetId != nil {
				natSubnetIDs = append(natSubnetIDs, aws.ToString(nat.SubnetId))
			}
		}
	}
	if err := fillNatGatewaysPerAZ(ctx, ec2Client, natSubnetIDs, &usage); err != nil {
		return usage, err
	}

	addresses, err := ec2Client.DescribeAddresses(ctx, &ec2.DescribeAddressesInput{})
	if err != nil {
		return usage, err
	}
	usage.elasticIPs = float64(len(addresses.Addresses))

	volumePaginator := ec2.NewDescribeVolumesPaginator(ec2Client, &ec2.DescribeVolumesInput{})
	for volumePaginator.HasMorePages() {
		page, err := volumePaginator.NextPage(ctx)
		if err != nil {
			return usage, err
		}
		for _, volume := range page.Volumes {
			if volume.State == ec2types.VolumeStateDeleted {
				continue
			}
			if volume.VolumeType == ec2types.VolumeTypeGp3 {
				usage.gp3Storage += float64(aws.ToInt32(volume.Size))
			}
		}
	}

	if err := collectStandardVCPUUsage(ctx, ec2Client, &usage); err != nil {
		return usage, err
	}

	eksClient := eks.NewFromConfig(cfg)
	var eksNext *string
	for {
		out, err := eksClient.ListClusters(ctx, &eks.ListClustersInput{NextToken: eksNext})
		if err != nil {
			return usage, err
		}
		usage.eksClusters += float64(len(out.Clusters))
		eksNext = out.NextToken
		if eksNext == nil {
			break
		}
	}

	rdsClient := rds.NewFromConfig(cfg)
	var rdsNext *string
	for {
		out, err := rdsClient.DescribeDBInstances(ctx, &rds.DescribeDBInstancesInput{Marker: rdsNext})
		if err != nil {
			return usage, err
		}
		for _, db := range out.DBInstances {
			if db.DBInstanceStatus == nil || *db.DBInstanceStatus == "deleted" {
				continue
			}
			usage.rdsInstances++
			usage.rdsStorage += float64(aws.ToInt32(db.AllocatedStorage))
		}
		rdsNext = out.Marker
		if rdsNext == nil {
			break
		}
	}

	iamClient := iam.NewFromConfig(cfg)
	summary, err := iamClient.GetAccountSummary(ctx, &iam.GetAccountSummaryInput{})
	if err != nil {
		return usage, err
	}
	usage.iamRoles = float64(summary.SummaryMap["Roles"])
	usage.iamRolesQuota = float64(summary.SummaryMap["RolesQuota"])

	s3Client := s3.NewFromConfig(cfg)
	buckets, err := s3Client.ListBuckets(ctx, &s3.ListBucketsInput{})
	if err != nil {
		return usage, err
	}
	usage.s3Buckets = float64(len(buckets.Buckets))

	elbClient := elbv2.NewFromConfig(cfg)
	var elbNext *string
	for {
		out, err := elbClient.DescribeLoadBalancers(ctx, &elbv2.DescribeLoadBalancersInput{Marker: elbNext})
		if err != nil {
			return usage, err
		}
		for _, lb := range out.LoadBalancers {
			if lb.Type == elbv2types.LoadBalancerTypeEnumNetwork {
				usage.networkLoadBalancers++
			}
		}
		elbNext = out.NextMarker
		if elbNext == nil {
			break
		}
	}

	return usage, nil
}

func fillNatGatewaysPerAZ(ctx context.Context, ec2Client *ec2.Client, subnetIDs []string, usage *awsQuotaUsage) error {
	if len(subnetIDs) == 0 {
		return nil
	}
	unique := make([]string, 0, len(subnetIDs))
	seen := map[string]struct{}{}
	for _, id := range subnetIDs {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}

	subnetAZ := map[string]string{}
	remaining := unique
	for len(remaining) > 0 {
		batch := remaining
		if len(batch) > 100 {
			batch = batch[:100]
			remaining = remaining[100:]
		} else {
			remaining = nil
		}
		out, err := ec2Client.DescribeSubnets(ctx, &ec2.DescribeSubnetsInput{SubnetIds: batch})
		if err != nil {
			return err
		}
		for _, subnet := range out.Subnets {
			subnetAZ[aws.ToString(subnet.SubnetId)] = aws.ToString(subnet.AvailabilityZone)
		}
	}

	usage.natGatewaysPerAZ = countNatGatewaysPerAZ(subnetIDs, subnetAZ)
	return nil
}

// countNatGatewaysPerAZ maps each NAT's subnet to an AZ and returns the max count in any AZ.
func countNatGatewaysPerAZ(subnetIDs []string, subnetAZ map[string]string) float64 {
	natByAZ := map[string]float64{}
	for _, subnetID := range subnetIDs {
		az := subnetAZ[subnetID]
		if az == "" {
			az = subnetID
		}
		natByAZ[az]++
	}
	var max float64
	for _, count := range natByAZ {
		if count > max {
			max = count
		}
	}
	return max
}

func collectStandardVCPUUsage(ctx context.Context, ec2Client *ec2.Client, usage *awsQuotaUsage) error {
	typeCounts := map[string]int{}
	instancePaginator := ec2.NewDescribeInstancesPaginator(ec2Client, &ec2.DescribeInstancesInput{
		Filters: []ec2types.Filter{
			{Name: aws.String("instance-state-name"), Values: []string{"pending", "running"}},
		},
	})
	for instancePaginator.HasMorePages() {
		page, err := instancePaginator.NextPage(ctx)
		if err != nil {
			return err
		}
		for _, reservation := range page.Reservations {
			for _, instance := range reservation.Instances {
				if instance.InstanceType == "" {
					continue
				}
				name := string(instance.InstanceType)
				if isStandardInstanceFamily(name) {
					typeCounts[name]++
				}
			}
		}
	}
	if len(typeCounts) == 0 {
		return nil
	}

	names := make([]string, 0, len(typeCounts))
	for name := range typeCounts {
		names = append(names, name)
	}

	vcpuByType := map[string]int32{}
	for len(names) > 0 {
		batch := names
		if len(batch) > 100 {
			batch = batch[:100]
			names = names[100:]
		} else {
			names = nil
		}
		out, err := ec2Client.DescribeInstanceTypes(ctx, &ec2.DescribeInstanceTypesInput{
			InstanceTypes: stringsToInstanceTypes(batch),
		})
		if err != nil {
			return err
		}
		for _, info := range out.InstanceTypes {
			if info.VCpuInfo != nil && info.VCpuInfo.DefaultVCpus != nil {
				vcpuByType[string(info.InstanceType)] = aws.ToInt32(info.VCpuInfo.DefaultVCpus)
			}
		}
	}

	for name, count := range typeCounts {
		usage.standardVCPU += float64(vcpuByType[name]) * float64(count)
	}
	return nil
}

func stringsToInstanceTypes(names []string) []ec2types.InstanceType {
	result := make([]ec2types.InstanceType, 0, len(names))
	for _, name := range names {
		result = append(result, ec2types.InstanceType(name))
	}
	return result
}

func isStandardInstanceFamily(instanceType string) bool {
	family := strings.SplitN(instanceType, ".", 2)[0]
	for _, excluded := range []string{"p", "g", "inf", "trn", "vt", "f1", "f2", "x1", "x1e", "x2", "u-", "dl", "hpc"} {
		if family == excluded || strings.HasPrefix(family, excluded) {
			return false
		}
	}
	for _, prefix := range []string{"a1", "c", "d", "h", "i", "m", "r", "t", "z"} {
		if family == prefix || strings.HasPrefix(family, prefix) {
			return true
		}
	}
	return false
}

func resolveAWSQuota(ctx context.Context, regional, global *servicequotas.Client, demand awsQuotaDemand) (float64, string, error) {
	if demand.knownLimit > 0 {
		return demand.knownLimit, demand.name, nil
	}
	client := regional
	if demand.global {
		client = global
	}
	return lookupAWSQuota(ctx, client, demand.service, demand.code)
}

func lookupAWSQuota(ctx context.Context, client *servicequotas.Client, service, code string) (float64, string, error) {
	if code == "" {
		return 0, "", fmt.Errorf("quota code required for service %s", service)
	}
	out, err := client.GetServiceQuota(ctx, &servicequotas.GetServiceQuotaInput{
		ServiceCode: aws.String(service),
		QuotaCode:   aws.String(code),
	})
	if err != nil {
		// Fall back to the default quota when the account has never requested an increase.
		def, defErr := client.GetAWSDefaultServiceQuota(ctx, &servicequotas.GetAWSDefaultServiceQuotaInput{
			ServiceCode: aws.String(service),
			QuotaCode:   aws.String(code),
		})
		if defErr != nil {
			return 0, "", err
		}
		if def.Quota == nil || def.Quota.Value == nil {
			return 0, "", fmt.Errorf("default quota %s/%s has no value", service, code)
		}
		return *def.Quota.Value, aws.ToString(def.Quota.QuotaName), nil
	}
	if out.Quota == nil || out.Quota.Value == nil {
		return 0, "", fmt.Errorf("quota %s/%s has no value", service, code)
	}
	return *out.Quota.Value, aws.ToString(out.Quota.QuotaName), nil
}
