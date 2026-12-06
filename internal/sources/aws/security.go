package aws

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/sources"
)

const securityGroup = "aws-security"

// trailWindow is the most of CloudTrail one read covers, and trailLimit the
// most events it reads; a busier window is told as cut short.
const (
	trailWindow = time.Hour
	trailLimit  = 1000
	// trailSettle is how far behind now a read stops: CloudTrail delivers an
	// event up to about 15 minutes after the call, so the newest minutes are read next time.
	trailSettle = 15 * time.Minute
	// securityHubLimit bounds one poll's Security Hub read; the rest come next poll.
	securityHubLimit = 200
)

// SecurityReport is what one security poll did.
type SecurityReport struct {
	Readers   int
	Published int
	Truncated int // CloudTrail windows with more writes than were read
	Fixes     []string
	Failed    []string // reads that failed while others worked
}

// PollSecurity reads each account and region's GuardDuty, Security Hub and IAM
// Access Analyzer findings, and its CloudTrail write events (plus the extra trail
// regions, where global services log), from where the last poll stopped.
// What a first read finds is told as backlog.
func (s *Source) PollSecurity(ctx context.Context) (SecurityReport, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var rep SecurityReport
	if !s.cfg.Security {
		return rep, nil
	}
	readers, health, err := s.plan(ctx, true)
	if err != nil {
		return rep, err
	}
	rep.Fixes = fixes(health)
	now := s.now().UTC()
	trailDone := map[string]bool{} // account/region already read for CloudTrail this poll
	readersFailed := 0
	for _, r := range readers {
		rep.Readers++
		pub, cut, err := s.securityOf(ctx, r, now)
		rep.Published += pub
		rep.Truncated += cut
		if err != nil {
			readersFailed++
			rep.Failed = append(rep.Failed, r.label+": "+clip(err.Error(), 160))
		}
		trailDone[r.account+"/"+r.region] = true
		for _, region := range s.cfg.TrailRegions {
			if trailDone[r.account+"/"+region] {
				continue
			}
			trailDone[r.account+"/"+region] = true
			api, err := s.apiFor(ctx, r.profile, region)
			if err != nil {
				rep.Failed = append(rep.Failed, r.account+"/"+region+": "+clip(err.Error(), 160))
				continue
			}
			g := reader{profile: r.profile, account: r.account, region: region, label: s.label(r.account, region), api: api}
			pub, cut, err := s.trailOf(ctx, g, now)
			rep.Published += pub
			rep.Truncated += cut
			if err != nil && !isDenied(err) { // a region the role may not read is skipped, like a product
				rep.Failed = append(rep.Failed, g.label+": "+clip(err.Error(), 160))
			}
		}
	}
	// Only a poll in which no account could be read fails; the rest is reported.
	if readersFailed > 0 && readersFailed >= rep.Readers {
		return rep, fmt.Errorf("security watch: %s", strings.Join(rep.Failed, "; "))
	}
	return rep, nil
}

// securityOf reads one account and region. A product the role may not read is
// skipped quietly; the others still run.
func (s *Source) securityOf(ctx context.Context, r reader, now time.Time) (published, truncated int, err error) {
	var errs []string
	note := func(what string, e error) {
		if e != nil && !isDenied(e) {
			errs = append(errs, what+": "+clip(e.Error(), 120))
		}
	}

	since, first := s.cursor(r, "guardduty", now)
	found, e := r.api.GuardDutyFindings(ctx, since, s.cfg.GuardDutyMinSeverity)
	note("guardduty", e)
	if e == nil {
		n, err := s.emitFindings(r, found, first)
		if err != nil {
			return published, 0, err
		}
		published += n
		s.setCursor(r, "guardduty", latest(found, since, now))
	}

	since, first = s.cursor(r, "securityhub", now)
	found, e = r.api.SecurityHubFindings(ctx, since, s.cfg.SecurityHubMinLabel, securityHubLimit)
	note("securityhub", e)
	if e == nil {
		n, err := s.emitFindings(r, found, first)
		if err != nil {
			return published, 0, err
		}
		published += n
		next := now
		if len(found) == securityHubLimit {
			next = found[len(found)-1].UpdatedAt // more to read: carry on from the last one
		}
		s.setCursor(r, "securityhub", next)
	}

	_, first = s.cursor(r, "access-analyzer", now)
	found, e = r.api.AnalyzerFindings(ctx)
	note("access-analyzer", e)
	if e == nil {
		n, err := s.emitFindings(r, found, first)
		if err != nil {
			return published, 0, err
		}
		published += n
		s.setCursor(r, "access-analyzer", now)
	}

	n, cut, e := s.trailOf(ctx, r, now)
	published += n
	note("cloudtrail", e)
	if len(errs) > 0 {
		return published, cut, fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return published, cut, nil
}

// latest is the newest update among found, else now: the next read starts there.
func latest(found []Finding, since, now time.Time) time.Time {
	if len(found) == 0 {
		return now
	}
	t := since
	for _, f := range found {
		if f.UpdatedAt.After(t) {
			t = f.UpdatedAt
		}
	}
	return t
}

// cursor is where a read of kind starts in r, and whether it is the first.
func (s *Source) cursor(r reader, kind string, now time.Time) (time.Time, bool) {
	v, found, err := s.kv.Get(securityGroup, r.account+"/"+r.region+"/"+kind)
	if err == nil && found {
		if t, err := time.Parse(time.RFC3339Nano, v); err == nil {
			return t, false
		}
	}
	return now.Add(-s.cfg.SecurityLookback), true
}

func (s *Source) setCursor(r reader, kind string, t time.Time) {
	_ = s.kv.Set(securityGroup, r.account+"/"+r.region+"/"+kind, t.UTC().Format(time.RFC3339Nano), 0)
}

func (s *Source) emitFindings(r reader, found []Finding, backlog bool) (int, error) {
	n := 0
	for _, f := range found {
		ok, err := s.emit(asBacklog(s.findingEvent(r, f), backlog))
		if err != nil {
			return n, err
		}
		if ok {
			n++
		}
	}
	return n, nil
}

// findingEvent is one finding, told once per finding and severity: a finding
// that grows more severe is told again.
func (s *Source) findingEvent(r reader, f Finding) sources.Event {
	product := map[string]string{"guardduty": "GuardDuty", "securityhub": "Security Hub", "access-analyzer": "IAM Access Analyzer"}[f.Product]
	summary := fmt.Sprintf("%s %s finding (%s", product, strings.ToLower(orDash(f.Label)), orDash(f.Type))
	if f.Severity > 0 {
		summary += fmt.Sprintf(", severity %s", trimFloat(f.Severity))
	}
	summary += ") in " + r.label + ": " + orDash(f.Title) + "."
	if f.Resource != "" {
		summary += " Resource: " + f.Resource + "."
	}
	if f.Actor != "" {
		summary += " Actor: " + f.Actor + "."
	}
	if len(f.IPs) > 0 {
		summary += " From: " + strings.Join(f.IPs, ", ") + "."
	}
	if f.Count > 1 {
		summary += fmt.Sprintf(" Seen %d times", f.Count)
		if !f.FirstSeen.IsZero() {
			summary += " since " + f.FirstSeen.UTC().Format(time.RFC3339)
		}
		summary += "."
	}
	if f.Description != "" && f.Description != f.Title {
		summary += " " + clip(f.Description, 400)
	}
	return sources.Event{
		Source:  SourceName,
		Account: r.label,
		Type:    "security.finding",
		Key:     fmt.Sprintf("finding/%s/%s/%s", f.Product, f.ID, f.Label),
		Title:   fmt.Sprintf("%s %s in %s: %s", product, strings.ToLower(orDash(f.Label)), r.label, clip(f.Title, 140)),
		Summary: summary,
		URL:     findingURL(f.Product, r.region),
		At:      s.now(),
		// AWS's own high and critical bands; the rest are told without urgency.
		Urgent: f.Label == "HIGH" || f.Label == "CRITICAL",
		Data: map[string]any{
			"kind": "finding", "product": f.Product, "profile": r.profile.Name, "account_id": r.account, "region": r.region,
			"id": f.ID, "type": f.Type, "label": f.Label, "severity": f.Severity, "resource": f.Resource, "actor": f.Actor,
			"ips": f.IPs, "count": f.Count, "first_seen": stamp(f.FirstSeen), "updated_at": stamp(f.UpdatedAt),
		},
	}
}

func findingURL(product, region string) string {
	switch product {
	case "guardduty":
		return "https://" + region + ".console.aws.amazon.com/guardduty/home?region=" + region + "#/findings"
	case "securityhub":
		return "https://" + region + ".console.aws.amazon.com/securityhub/home?region=" + region + "#/findings"
	}
	return "https://" + region + ".console.aws.amazon.com/access-analyzer/home?region=" + region + "#/findings"
}

// trailOf reads r's CloudTrail writes from its cursor, a window at a time, and
// tells them grouped: one event per principal, call and outcome in a window.
// Calls AWS makes on its own (service-linked roles, a service on someone's
// behalf) are not told.
func (s *Source) trailOf(ctx context.Context, r reader, now time.Time) (published, truncated int, err error) {
	from, first := s.cursor(r, "cloudtrail", now)
	end := now.Add(-trailSettle)
	for from.Before(end) {
		to := from.Add(trailWindow)
		if to.After(end) {
			to = end
		}
		evs, cut, err := r.api.TrailWrites(ctx, from, to, trailLimit)
		if err != nil {
			return published, truncated, err
		}
		if cut {
			truncated++
		}
		for _, e := range s.trailEvents(r, evs, cut) {
			ok, err := s.emit(asBacklog(e, first))
			if err != nil {
				return published, truncated, err
			}
			if ok {
				published++
			}
		}
		s.setCursor(r, "cloudtrail", to)
		from = to
	}
	return published, truncated, nil
}

// trailEvents groups a window's writes by who, what and whether it failed.
func (s *Source) trailEvents(r reader, evs []TrailEvent, cut bool) []sources.Event {
	type group struct {
		first, last time.Time
		e           TrailEvent
		ids         []string
		count       int
		failed      bool
		resources   []string
		ips         []string
		agents      []string
		params      map[string]string
		sessions    []string
		regions     []string
	}
	var order []string
	groups := map[string]*group{}
	for _, e := range evs {
		if e.ByAWS {
			continue
		}
		key := e.PrincipalType + "|" + e.Principal + "|" + e.Name + "|" + boolStr(e.ErrorCode != "")
		g, ok := groups[key]
		if !ok {
			g = &group{first: e.At, e: e, failed: e.ErrorCode != "", params: map[string]string{}}
			groups[key] = g
			order = append(order, key)
		}
		g.count++
		g.last = e.At
		g.ids = append(g.ids, e.ID)
		for _, res := range e.Resources {
			g.resources = addUnique(g.resources, res, 10)
		}
		g.ips = addUnique(g.ips, e.SourceIP, 5)
		g.agents = addUnique(g.agents, e.UserAgent, 3)
		g.sessions = addUnique(g.sessions, e.Session, 5)
		g.regions = addUnique(g.regions, e.Region, 5)
		for k, v := range e.Params {
			for _, part := range strings.Split(v, ",") {
				add(g.params, k, part)
			}
		}
		if e.ErrorCode != "" && g.e.ErrorCode == "" {
			g.e.ErrorCode = e.ErrorCode
		}
	}
	out := make([]sources.Event, 0, len(order))
	for _, key := range order {
		g := groups[key]
		e := g.e
		who := e.PrincipalType + " " + orDash(e.Principal)
		if len(g.sessions) > 0 {
			who += " (session " + strings.Join(g.sessions, ", ") + ")"
		}
		outcome := ""
		if g.failed {
			outcome = ", refused with " + e.ErrorCode
		}
		times := ""
		if g.count > 1 {
			times = fmt.Sprintf(" ×%d", g.count)
		}
		summary := fmt.Sprintf("CloudTrail in %s: %s called %s (%s)%s%s, %s to %s.", r.label, who, e.Name, e.Service, times, outcome,
			g.first.UTC().Format(time.RFC3339), g.last.UTC().Format(time.RFC3339))
		if len(g.resources) > 0 {
			summary += " Resources: " + strings.Join(g.resources, ", ") + "."
		}
		if len(g.params) > 0 {
			summary += " Request: " + paramString(g.params) + "."
		}
		summary += " From " + orDash(strings.Join(g.ips, ", "))
		if len(g.agents) > 0 {
			summary += " using " + strings.Join(g.agents, " | ")
		}
		summary += "."
		if e.PrincipalType != "Root" && e.PrincipalType != "AWSService" {
			summary += " MFA: " + boolStr(e.MFA) + "."
		}
		if cut {
			summary += fmt.Sprintf(" This window had more than %d writes; only the latest %d were read.", trailLimit, trailLimit)
		}
		out = append(out, sources.Event{
			Source:  SourceName,
			Account: r.label,
			Type:    "security.trail",
			Key:     "trail/" + r.account + "/" + g.ids[0],
			Title:   fmt.Sprintf("AWS write in %s: %s called %s%s%s", r.label, actorName(e.Principal, g.sessions), e.Name, times, outcome),
			Summary: summary,
			URL:     "https://" + r.region + ".console.aws.amazon.com/cloudtrail/home?region=" + r.region + "#/events?EventId=" + g.ids[0],
			At:      s.now(),
			// The root user acting is told urgently: nothing routine should need it.
			Urgent: e.PrincipalType == "Root",
			Data: map[string]any{
				"kind": "trail", "profile": r.profile.Name, "account_id": r.account, "region": r.region,
				"event": e.Name, "service": e.Service, "principal_type": e.PrincipalType, "principal": e.Principal,
				"sessions": g.sessions, "count": g.count, "failed": g.failed, "error": e.ErrorCode, "mfa": e.MFA,
				"first": stamp(g.first), "last": stamp(g.last), "resources": g.resources, "ips": g.ips,
				"agents": g.agents, "params": g.params, "event_ids": clipIDs(g.ids, 20), "regions": g.regions, "truncated": cut,
			},
		})
	}
	return out
}

// actorName is a principal as people say it: an Identity Center role by its
// permission set and the person signed in to it.
func actorName(principal string, sessions []string) string {
	name := orDash(principal)
	if rest, ok := strings.CutPrefix(principal, "AWSReservedSSO_"); ok {
		if i := strings.LastIndex(rest, "_"); i > 0 {
			rest = rest[:i]
		}
		name = "SSO " + rest
		if len(sessions) > 0 {
			name += " (" + strings.Join(sessions, ", ") + ")"
		}
	}
	return name
}

func paramString(p map[string]string) string {
	keys := make([]string, 0, len(p))
	for k := range p {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+p[k])
	}
	return strings.Join(parts, " ")
}

func addUnique(list []string, v string, max int) []string {
	if v == "" || len(list) >= max {
		return list
	}
	for _, have := range list {
		if have == v {
			return list
		}
	}
	return append(list, v)
}

func clipIDs(ids []string, n int) []string {
	if len(ids) > n {
		return ids[:n]
	}
	return ids
}

func boolStr(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

func stamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}
