package aws

import (
	"context"
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"time"

	sdkaws "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/accessanalyzer"
	aatypes "github.com/aws/aws-sdk-go-v2/service/accessanalyzer/types"
	"github.com/aws/aws-sdk-go-v2/service/cloudtrail"
	cttypes "github.com/aws/aws-sdk-go-v2/service/cloudtrail/types"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/aws-sdk-go-v2/service/guardduty"
	gdtypes "github.com/aws/aws-sdk-go-v2/service/guardduty/types"
	"github.com/aws/aws-sdk-go-v2/service/securityhub"
	shtypes "github.com/aws/aws-sdk-go-v2/service/securityhub/types"
)

// trailPageGap keeps LookupEvents under its two calls a second per account and region.
const trailPageGap = 600 * time.Millisecond

func (a *sdkAPI) GuardDutyFindings(ctx context.Context, since time.Time, minSeverity float64) ([]Finding, error) {
	ctx, cancel := withTimeout(ctx)
	defer cancel()
	gd := guardduty.NewFromConfig(a.cfg)
	det, err := gd.ListDetectors(ctx, &guardduty.ListDetectorsInput{})
	if err != nil {
		return nil, classify(err)
	}
	var out []Finding
	for _, id := range det.DetectorIds {
		in := &guardduty.ListFindingsInput{
			DetectorId: sdkaws.String(id),
			FindingCriteria: &gdtypes.FindingCriteria{Criterion: map[string]gdtypes.Condition{
				"severity":         {GreaterThanOrEqual: sdkaws.Int64(int64(minSeverity))},
				"updatedAt":        {GreaterThanOrEqual: sdkaws.Int64(since.UnixMilli())},
				"service.archived": {Equals: []string{"false"}},
			}},
			SortCriteria: &gdtypes.SortCriteria{AttributeName: sdkaws.String("updatedAt"), OrderBy: gdtypes.OrderByAsc},
			MaxResults:   sdkaws.Int32(50),
		}
		var ids []string
		for {
			page, err := gd.ListFindings(ctx, in)
			if err != nil {
				return nil, classify(err)
			}
			ids = append(ids, page.FindingIds...)
			if page.NextToken == nil || *page.NextToken == "" || len(ids) >= 500 {
				break
			}
			in.NextToken = page.NextToken
		}
		for start := 0; start < len(ids); start += 50 {
			end := min(start+50, len(ids))
			got, err := gd.GetFindings(ctx, &guardduty.GetFindingsInput{DetectorId: sdkaws.String(id), FindingIds: ids[start:end]})
			if err != nil {
				return nil, classify(err)
			}
			for _, f := range got.Findings {
				if sdkaws.ToFloat64(f.Severity) >= minSeverity {
					out = append(out, guardDutyFinding(f))
				}
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].UpdatedAt.Before(out[j].UpdatedAt) })
	return out, nil
}

func guardDutyFinding(f gdtypes.Finding) Finding {
	sev := sdkaws.ToFloat64(f.Severity)
	out := Finding{
		Product: "guardduty", ID: sdkaws.ToString(f.Id), Type: sdkaws.ToString(f.Type),
		Title: sdkaws.ToString(f.Title), Description: sdkaws.ToString(f.Description),
		Severity: sev, Label: guardDutyLabel(sev), UpdatedAt: isoTime(f.UpdatedAt),
	}
	if r := f.Resource; r != nil {
		out.Resource = sdkaws.ToString(r.ResourceType)
		switch {
		case r.AccessKeyDetails != nil:
			k := r.AccessKeyDetails
			out.Actor = strings.Trim(sdkaws.ToString(k.UserType)+" "+sdkaws.ToString(k.UserName), " ")
			if p := sdkaws.ToString(k.PrincipalId); p != "" {
				if _, session, ok := strings.Cut(p, ":"); ok {
					out.Actor += " (session " + session + ")"
				}
			}
		case r.InstanceDetails != nil:
			out.Resource += " " + sdkaws.ToString(r.InstanceDetails.InstanceId)
		}
	}
	if s := f.Service; s != nil {
		out.Count = int(sdkaws.ToInt32(s.Count))
		out.FirstSeen = isoTime(s.EventFirstSeen)
		if s.Action != nil && s.Action.AwsApiCallAction != nil && s.Action.AwsApiCallAction.RemoteIpDetails != nil {
			out.IPs = appendIP(out.IPs, sdkaws.ToString(s.Action.AwsApiCallAction.RemoteIpDetails.IpAddressV4))
		}
		if s.Detection != nil && s.Detection.Sequence != nil {
			for _, act := range s.Detection.Sequence.Actors {
				if act.User != nil && out.Actor == "" {
					out.Actor = sdkaws.ToString(act.User.Name)
				}
				if act.Session != nil && sdkaws.ToString(act.Session.Uid) != "" {
					out.Actor = joinDetail(out.Actor, "session "+sdkaws.ToString(act.Session.Uid))
				}
			}
			for _, ep := range s.Detection.Sequence.Endpoints {
				out.IPs = appendIP(out.IPs, sdkaws.ToString(ep.Ip))
			}
		}
	}
	return out
}

// guardDutyLabel is the band GuardDuty's console puts a severity in.
func guardDutyLabel(sev float64) string {
	switch {
	case sev >= 9:
		return "CRITICAL"
	case sev >= 7:
		return "HIGH"
	case sev >= 4:
		return "MEDIUM"
	}
	return "LOW"
}

func (a *sdkAPI) SecurityHubFindings(ctx context.Context, since time.Time, minLabel string, limit int) ([]Finding, error) {
	ctx, cancel := withTimeout(ctx)
	defer cancel()
	sh := securityhub.NewFromConfig(a.cfg)
	eq := func(v string) shtypes.StringFilter {
		return shtypes.StringFilter{Value: sdkaws.String(v), Comparison: shtypes.StringFilterComparisonEquals}
	}
	var labels []shtypes.StringFilter
	for _, l := range labelsFrom(minLabel) {
		labels = append(labels, eq(l))
	}
	in := &securityhub.GetFindingsInput{
		Filters: &shtypes.AwsSecurityFindingFilters{
			RecordState:    []shtypes.StringFilter{eq("ACTIVE")},
			WorkflowStatus: []shtypes.StringFilter{eq("NEW")},
			SeverityLabel:  labels,
			UpdatedAt:      []shtypes.DateFilter{{Start: sdkaws.String(since.UTC().Format(time.RFC3339)), End: sdkaws.String(time.Now().UTC().Add(time.Hour).Format(time.RFC3339))}},
			ProductName:    []shtypes.StringFilter{{Value: sdkaws.String("GuardDuty"), Comparison: shtypes.StringFilterComparisonNotEquals}},
		},
		SortCriteria: []shtypes.SortCriterion{{Field: sdkaws.String("UpdatedAt"), SortOrder: shtypes.SortOrderAscending}},
		MaxResults:   sdkaws.Int32(100),
	}
	var out []Finding
	for len(out) < limit {
		page, err := sh.GetFindings(ctx, in)
		if err != nil {
			return nil, classify(err)
		}
		for _, f := range page.Findings {
			if len(out) == limit {
				break
			}
			out = append(out, securityHubFinding(f))
		}
		if page.NextToken == nil || *page.NextToken == "" {
			break
		}
		in.NextToken = page.NextToken
	}
	return out, nil
}

func securityHubFinding(f shtypes.AwsSecurityFinding) Finding {
	out := Finding{
		Product: "securityhub", ID: sdkaws.ToString(f.Id), Title: sdkaws.ToString(f.Title),
		Description: clip(sdkaws.ToString(f.Description), 600),
		FirstSeen:   isoTime(f.FirstObservedAt), UpdatedAt: isoTime(f.UpdatedAt),
	}
	if len(f.Types) > 0 {
		out.Type = f.Types[0]
	}
	if f.Compliance != nil && sdkaws.ToString(f.Compliance.SecurityControlId) != "" {
		out.Type = sdkaws.ToString(f.Compliance.SecurityControlId)
	}
	if f.Severity != nil {
		out.Label = string(f.Severity.Label)
		out.Severity = float64(sdkaws.ToInt32(f.Severity.Normalized)) / 10
	}
	for _, r := range f.Resources {
		out.Resource = joinDetail(out.Resource, sdkaws.ToString(r.Type)+" "+sdkaws.ToString(r.Id))
	}
	return out
}

// labelsFrom is minLabel and every label above it.
func labelsFrom(minLabel string) []string {
	order := []string{"INFORMATIONAL", "LOW", "MEDIUM", "HIGH", "CRITICAL"}
	for i, l := range order {
		if strings.EqualFold(l, minLabel) {
			return order[i:]
		}
	}
	return order[3:]
}

func (a *sdkAPI) AnalyzerFindings(ctx context.Context) ([]Finding, error) {
	ctx, cancel := withTimeout(ctx)
	defer cancel()
	aa := accessanalyzer.NewFromConfig(a.cfg)
	var analyzers []aatypes.AnalyzerSummary
	p := accessanalyzer.NewListAnalyzersPaginator(aa, &accessanalyzer.ListAnalyzersInput{})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, classify(err)
		}
		analyzers = append(analyzers, page.Analyzers...)
	}
	var out []Finding
	for _, an := range analyzers {
		if an.Status != aatypes.AnalyzerStatusActive || (an.Type != aatypes.TypeAccount && an.Type != aatypes.TypeOrganization) {
			continue
		}
		fp := accessanalyzer.NewListFindingsPaginator(aa, &accessanalyzer.ListFindingsInput{
			AnalyzerArn: an.Arn,
			Filter:      map[string]aatypes.Criterion{"status": {Eq: []string{"ACTIVE"}}},
		})
		for fp.HasMorePages() {
			page, err := fp.NextPage(ctx)
			if err != nil {
				return nil, classify(err)
			}
			for _, f := range page.Findings {
				out = append(out, analyzerFinding(f))
			}
		}
	}
	return out, nil
}

func analyzerFinding(f aatypes.FindingSummary) Finding {
	public := sdkaws.ToBool(f.IsPublic)
	who := make([]string, 0, len(f.Principal))
	for k, v := range f.Principal {
		who = append(who, k+"="+v)
	}
	sort.Strings(who)
	title := string(f.ResourceType) + " " + sdkaws.ToString(f.Resource) + " is shared outside the account"
	label, sev := "MEDIUM", 5.0
	if public {
		title = string(f.ResourceType) + " " + sdkaws.ToString(f.Resource) + " is public"
		label, sev = "HIGH", 7.0
	}
	return Finding{
		Product: "access-analyzer", ID: sdkaws.ToString(f.Id), Type: "ExternalAccess", Title: title,
		Description: clip("Principal: "+strings.Join(who, ", ")+". Actions: "+strings.Join(f.Action, ", "), 600),
		Severity:    sev, Label: label, Resource: string(f.ResourceType) + " " + sdkaws.ToString(f.Resource),
		FirstSeen: sdkaws.ToTime(f.CreatedAt), UpdatedAt: sdkaws.ToTime(f.UpdatedAt),
	}
}

func (a *sdkAPI) TrailWrites(ctx context.Context, from, to time.Time, limit int) ([]TrailEvent, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*callTimeout)
	defer cancel()
	ct := cloudtrail.NewFromConfig(a.cfg)
	in := &cloudtrail.LookupEventsInput{
		LookupAttributes: []cttypes.LookupAttribute{{AttributeKey: cttypes.LookupAttributeKeyReadOnly, AttributeValue: sdkaws.String("false")}},
		StartTime:        sdkaws.Time(from), EndTime: sdkaws.Time(to), MaxResults: sdkaws.Int32(50),
	}
	var out []TrailEvent
	truncated := false
	for {
		page, err := ct.LookupEvents(ctx, in)
		if err != nil {
			return nil, false, classify(err)
		}
		for _, e := range page.Events {
			// The window's end is exclusive.
			if t := sdkaws.ToTime(e.EventTime); !t.Before(to) {
				continue
			}
			if len(out) == limit {
				truncated = true
				break
			}
			out = append(out, trailEvent(e))
		}
		if truncated || page.NextToken == nil || *page.NextToken == "" {
			break
		}
		in.NextToken = page.NextToken
		select {
		case <-ctx.Done():
			return nil, false, ctx.Err()
		case <-time.After(trailPageGap):
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].At.Before(out[j].At) })
	return out, truncated, nil
}

// rawTrail is the part of a CloudTrail record this source reads.
type rawTrail struct {
	EventSource  string `json:"eventSource"`
	AWSRegion    string `json:"awsRegion"`
	SourceIP     string `json:"sourceIPAddress"`
	UserAgent    string `json:"userAgent"`
	ErrorCode    string `json:"errorCode"`
	UserIdentity struct {
		Type           string `json:"type"`
		ARN            string `json:"arn"`
		UserName       string `json:"userName"`
		InvokedBy      string `json:"invokedBy"`
		SessionContext struct {
			SessionIssuer struct {
				UserName string `json:"userName"`
				ARN      string `json:"arn"`
			} `json:"sessionIssuer"`
			Attributes struct {
				MFAAuthenticated string `json:"mfaAuthenticated"`
			} `json:"attributes"`
		} `json:"sessionContext"`
	} `json:"userIdentity"`
	RequestParameters   map[string]any `json:"requestParameters"`
	ResponseElements    map[string]any `json:"responseElements"`
	AdditionalEventData map[string]any `json:"additionalEventData"`
}

func trailEvent(e cttypes.Event) TrailEvent {
	out := TrailEvent{
		ID: sdkaws.ToString(e.EventId), At: sdkaws.ToTime(e.EventTime), Name: sdkaws.ToString(e.EventName),
		Service: sdkaws.ToString(e.EventSource), Principal: sdkaws.ToString(e.Username),
	}
	for _, r := range e.Resources {
		if n := sdkaws.ToString(r.ResourceName); n != "" && len(out.Resources) < 10 {
			out.Resources = append(out.Resources, n)
		}
	}
	var raw rawTrail
	if json.Unmarshal([]byte(sdkaws.ToString(e.CloudTrailEvent)), &raw) != nil {
		return out
	}
	return fillTrail(out, raw)
}

// fillTrail completes an event from its raw record, keeping only what is safe to show.
func fillTrail(out TrailEvent, raw rawTrail) TrailEvent {
	id := raw.UserIdentity
	out.Region, out.SourceIP, out.ErrorCode = raw.AWSRegion, raw.SourceIP, raw.ErrorCode
	out.UserAgent = clip(raw.UserAgent, 80)
	out.PrincipalType = id.Type
	out.MFA = id.SessionContext.Attributes.MFAAuthenticated == "true"
	switch {
	case id.Type == "AssumedRole" && id.SessionContext.SessionIssuer.UserName != "":
		out.Principal = id.SessionContext.SessionIssuer.UserName
		if i := strings.LastIndex(id.ARN, "/"); i >= 0 {
			out.Session = id.ARN[i+1:]
		}
	case id.UserName != "":
		out.Principal = id.UserName
	case id.Type == "Root":
		out.Principal = "root"
	}
	out.ByAWS = id.InvokedBy != "" || id.Type == "AWSService" ||
		strings.Contains(id.SessionContext.SessionIssuer.ARN, ":role/aws-service-role/")
	out.Params = safeParams(raw)
	return out
}

// safeParam lists the request fields kept: names, types, sizes and network ranges.
// Anything else (env vars, user data, policy documents, tags' values) is dropped.
var safeParam = map[string]bool{
	"instanceType": true, "minCount": true, "maxCount": true, "imageId": true,
	"cluster": true, "service": true, "taskDefinition": true, "desiredCount": true, "family": true,
	"roleName": true, "userName": true, "groupName": true, "policyArn": true, "policyName": true,
	"groupId": true, "cidrIp": true, "cidrIpv6": true, "fromPort": true, "toPort": true, "ipProtocol": true,
	"bucketName": true, "keyId": true, "name": true, "trailName": true, "detectorId": true,
	"functionName": true, "dBInstanceIdentifier": true, "dBInstanceClass": true, "publiclyAccessible": true,
	"repositoryName": true, "imageTag": true, "distributionId": true, "hostedZoneId": true,
	"instanceIds": true, "instancesSet": true, "instanceId": true, "ipPermissions": true, "items": true,
	"ipRanges": true, "ipv6Ranges": true,
	"accessKeyId": true, "status": true, "secretId": true,
}

func safeParams(raw rawTrail) map[string]string {
	out := map[string]string{}
	var walk func(prefix string, v any, depth int)
	walk = func(prefix string, v any, depth int) {
		if depth > 8 || len(out) >= 20 {
			return
		}
		switch x := v.(type) {
		case map[string]any:
			keys := make([]string, 0, len(x))
			for k := range x {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				if safeParam[k] {
					walk(k, x[k], depth+1)
				}
			}
		case []any:
			for _, item := range x {
				walk(prefix, item, depth+1)
			}
		case string:
			add(out, prefix, x)
		case float64:
			add(out, prefix, strconv.FormatFloat(x, 'f', -1, 64))
		case bool:
			add(out, prefix, strconv.FormatBool(x))
		}
	}
	walk("", raw.RequestParameters, 0)
	if v, ok := raw.ResponseElements["ConsoleLogin"].(string); ok {
		out["consoleLogin"] = v
	}
	if v, ok := raw.AdditionalEventData["MFAUsed"].(string); ok {
		out["mfaUsed"] = v
	}
	return out
}

// add keeps distinct values per key, comma-joined and clipped.
func add(m map[string]string, k, v string) {
	if k == "" || v == "" {
		return
	}
	v = clip(v, 120)
	cur := m[k]
	for _, have := range strings.Split(cur, ",") {
		if have == v {
			return
		}
	}
	if cur != "" {
		v = cur + "," + v
	}
	m[k] = clip(v, 240)
}

func (a *sdkAPI) Instances(ctx context.Context) ([]Instance, error) {
	ctx, cancel := withTimeout(ctx)
	defer cancel()
	p := ec2.NewDescribeInstancesPaginator(ec2.NewFromConfig(a.cfg), &ec2.DescribeInstancesInput{
		Filters: []ec2types.Filter{{Name: sdkaws.String("instance-state-name"),
			Values: []string{"pending", "running", "stopping", "stopped", "shutting-down"}}},
	})
	var out []Instance
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, classify(err)
		}
		for _, r := range page.Reservations {
			for _, i := range r.Instances {
				in := Instance{ID: sdkaws.ToString(i.InstanceId), Type: string(i.InstanceType),
					Lifecycle: string(i.InstanceLifecycle), LaunchAt: sdkaws.ToTime(i.LaunchTime), Region: a.cfg.Region}
				if in.Lifecycle == "" {
					in.Lifecycle = "on-demand"
				}
				if i.State != nil {
					in.State = string(i.State.Name)
				}
				for _, t := range i.Tags {
					if sdkaws.ToString(t.Key) == "Name" {
						in.Name = sdkaws.ToString(t.Value)
					}
				}
				out = append(out, in)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].LaunchAt.After(out[j].LaunchAt) })
	return out, nil
}

func isoTime(s *string) time.Time {
	t, _ := time.Parse(time.RFC3339, sdkaws.ToString(s))
	return t
}

func appendIP(ips []string, ip string) []string {
	if ip == "" || len(ips) >= 5 {
		return ips
	}
	for _, have := range ips {
		if have == ip {
			return ips
		}
	}
	return append(ips, ip)
}
