package provider

import (
	"fmt"
	"strings"
	"testing"
)

func TestAWSQuotaExceeded(t *testing.T) {
	demand := awsQuotaDemand{name: "VPCs", usage: 2, requested: 3}
	if !awsQuotaExceeded(demand, 4) {
		t.Fatal("expected usage plus requested demand to exceed quota")
	}
	if awsQuotaExceeded(demand, 5) {
		t.Fatal("expected usage plus requested demand to fit quota")
	}
}

func TestIsStandardInstanceFamily(t *testing.T) {
	for _, instanceType := range []string{"t3.xlarge", "t3a.xlarge", "m6i.large", "c7g.large", "r7i.large", "h1.2xlarge", "i3.large"} {
		if !isStandardInstanceFamily(instanceType) {
			t.Errorf("expected %s to use the standard on-demand quota", instanceType)
		}
	}
	for _, instanceType := range []string{"p5.48xlarge", "g6.xlarge", "x2idn.32xlarge", "inf2.xlarge", "trn1.2xlarge"} {
		if isStandardInstanceFamily(instanceType) {
			t.Errorf("did not expect %s to use the standard on-demand quota", instanceType)
		}
	}
}

func TestBuildAWSQuotaDemandsMgmtRequired(t *testing.T) {
	demands := buildAWSQuotaDemands(awsQuotaUsage{iamRolesQuota: 1000}, false)

	required := map[string]awsQuotaDemand{}
	warnings := map[string]awsQuotaDemand{}
	for _, d := range demands {
		switch d.severity {
		case severityRequired:
			required[d.name] = d
		case severityWarning:
			warnings[d.name] = d
		}
	}

	expectRequired := map[string]struct {
		service   string
		code      string
		requested float64
		global    bool
	}{
		"EKS clusters":                 {"eks", "L-1194D53C", 1, false},
		"EC2 on-demand standard vCPUs": {"ec2", "L-1216C47A", 12, false},
		"VPCs":                         {"vpc", "L-F678F1CE", 1, false},
		"Internet gateways":            {"vpc", "L-A4707A72", 1, false},
		"NAT gateways per AZ":          {"vpc", "L-FE5A380F", 1, false},
		"EC2 Elastic IPs":              {"ec2", "L-0263D0A3", 3, false},
		"EBS gp3 storage (TiB)":        {"ebs", "L-7A658B76", 150.0 / 1024, false},
		"IAM roles":                    {"iam", "L-FE177D64", 20, true},
		"S3 general purpose buckets":   {"s3", "L-DC2B2D3D", 1, true},
		"RDS DB instances":             {"rds", "L-7B6409FD", 1, false},
		"RDS total storage (GiB)":      {"rds", "L-7ADDB58A", 20, false},
		"Network Load Balancers":       {"elasticloadbalancing", "L-69A177A2", 2, false},
	}
	for name, want := range expectRequired {
		got, ok := required[name]
		if !ok {
			t.Errorf("missing required demand %q", name)
			continue
		}
		if got.service != want.service || got.code != want.code {
			t.Errorf("%q service/code = %s/%s, want %s/%s", name, got.service, got.code, want.service, want.code)
		}
		if got.requested != want.requested {
			t.Errorf("required %q requested=%v, want %v", name, got.requested, want.requested)
		}
		if got.global != want.global {
			t.Errorf("%q global=%v, want %v", name, got.global, want.global)
		}
	}
	if required["IAM roles"].knownLimit != 1000 {
		t.Errorf("IAM roles should use RolesQuota knownLimit, got %v", required["IAM roles"].knownLimit)
	}

	expectWarnings := map[string]float64{
		"EC2 Elastic IPs (incl. core-infra)":                 9,
		"VPCs (incl. core-infra)":                            3,
		"NAT gateways per AZ (incl. core-infra)":             3,
		"Internet gateways (incl. core-infra)":               3,
		"EC2 on-demand standard vCPUs (blue/green headroom)": 24,
	}
	for name, want := range expectWarnings {
		if got, ok := warnings[name]; !ok {
			t.Errorf("missing warning demand %q", name)
		} else if got.requested != want {
			t.Errorf("warning %q requested=%v, want %v", name, got.requested, want)
		}
	}
}

func TestBuildAWSQuotaDemandsCloudSkipsRDSAndNLB(t *testing.T) {
	demands := buildAWSQuotaDemands(awsQuotaUsage{}, true)
	for _, d := range demands {
		if strings.Contains(d.name, "RDS") || strings.Contains(d.name, "Network Load Balancer") {
			t.Errorf("cloud mode should skip %q", d.name)
		}
	}
}

func TestBuildAWSQuotaDemandsCodesAreSet(t *testing.T) {
	for _, d := range buildAWSQuotaDemands(awsQuotaUsage{}, false) {
		if d.code == "" || d.service == "" {
			t.Errorf("%q missing service/code", d.name)
		}
		if strings.Contains(d.code, "X") {
			t.Errorf("%q has placeholder quota code %q", d.name, d.code)
		}
	}
}

func TestEBSDemandUsesTiB(t *testing.T) {
	demands := buildAWSQuotaDemands(awsQuotaUsage{gp3Storage: 1345}, false)
	var ebs *awsQuotaDemand
	for i := range demands {
		if demands[i].name == "EBS gp3 storage (TiB)" {
			ebs = &demands[i]
			break
		}
	}
	if ebs == nil {
		t.Fatal("missing EBS demand")
	}
	// 1345 GiB used against 50 TiB default must fit with +150 GiB request.
	if awsQuotaExceeded(*ebs, 50) {
		t.Fatalf("expected 1345 GiB + 150 GiB to fit in 50 TiB quota (usage=%v requested=%v)", ebs.usage, ebs.requested)
	}
}

func TestCountNatGatewaysPerAZ(t *testing.T) {
	subnetAZ := map[string]string{
		"subnet-a": "us-east-2a",
		"subnet-b": "us-east-2b",
		"subnet-c": "us-east-2a",
	}
	got := countNatGatewaysPerAZ([]string{"subnet-a", "subnet-b", "subnet-c"}, subnetAZ)
	if got != 2 {
		t.Fatalf("max NATs per AZ = %v, want 2", got)
	}
}

func TestFormatAWSQuotaMessage(t *testing.T) {
	msg := formatAWSQuotaMessage(awsQuotaDemand{
		name:      "EC2 Elastic IPs",
		service:   "ec2",
		code:      "L-0263D0A3",
		usage:     4,
		requested: 3,
		guidance:  "raise before apply",
	}, 5, "EC2-VPC Elastic IPs", "us-east-2")
	if !strings.Contains(msg, "L-0263D0A3") {
		t.Fatalf("expected quota code in message: %s", msg)
	}
	if !strings.Contains(msg, "need 3") || !strings.Contains(msg, "have 1 available") {
		t.Fatalf("expected need/available wording: %s", msg)
	}
	if !strings.Contains(msg, "servicequotas/home/services/ec2/quotas/L-0263D0A3") {
		t.Fatalf("expected console deep link: %s", msg)
	}
}

func TestFormatQuotaNumber(t *testing.T) {
	if formatQuotaNumber(12) != "12" {
		t.Fatalf("got %q", formatQuotaNumber(12))
	}
	if formatQuotaNumber(150.0/1024) != "0.146" {
		t.Fatalf("got %q", formatQuotaNumber(150.0/1024))
	}
}

func TestAWSGlobalQuotaRegion(t *testing.T) {
	if got := awsGlobalQuotaRegion("eu-central-1"); got != "us-east-1" {
		t.Fatalf("got %q", got)
	}
	if got := awsGlobalQuotaRegion("us-gov-east-1"); got != "us-gov-west-1" {
		t.Fatalf("got %q", got)
	}
	if got := awsGlobalQuotaRegion("cn-north-1"); got != "cn-northwest-1" {
		t.Fatalf("got %q", got)
	}
}

func TestBuildAWSQuotaDemandsSkipsS3WhenBucketExists(t *testing.T) {
	demands := buildAWSQuotaDemands(awsQuotaUsage{stateBucketExists: true}, false)
	for _, d := range demands {
		if d.name == "S3 general purpose buckets" && d.requested != 0 {
			t.Fatalf("expected S3 requested=0 when state bucket exists, got %v", d.requested)
		}
	}
}

func TestIsNoSuchResourceQuotaError(t *testing.T) {
	if isNoSuchResourceQuotaError(fmt.Errorf("other")) {
		t.Fatal("expected false for generic error")
	}
}

func TestAWSQuotaResult(t *testing.T) {
	d := awsQuotaDemand{name: "IAM roles", service: "iam", code: "L-test", global: true, usage: 90, requested: 15, guidance: "management roles"}
	row := awsQuotaResult(d, 100, "Roles", "eu-west-1", nil)
	if !row.Blocked() || row.Unknown || row.Guidance != d.guidance || !strings.Contains(row.URL, "us-east-1.console.aws.amazon.com") || !strings.Contains(row.Issue, row.URL) {
		t.Fatalf("incorrect AWS quota result: %+v", row)
	}
	d.severity = severityWarning
	row = awsQuotaResult(d, 0, "", "eu-west-1", fmt.Errorf("read failed"))
	if !row.Unknown || !row.Failed() || row.Blocked() || !strings.Contains(row.Issue, "read failed") {
		t.Fatalf("incorrect AWS warning: %+v", row)
	}
}
