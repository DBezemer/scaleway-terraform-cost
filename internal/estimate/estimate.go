// Package estimate prices the Scaleway resources of a Terraform plan.
package estimate

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/DBezemer/scaleway-terraform-cost/internal/catalog"
	"github.com/DBezemer/scaleway-terraform-cost/internal/plan"
)

// DefaultHoursPerMonth is the number of billed hours in a month.
// Scaleway prices in the catalog are hourly; 730 h is the average month.
const DefaultHoursPerMonth = 730.0

// Status tells how a resource was priced.
type Status string

const (
	StatusPriced      Status = "priced"        // Fixed cost found in the catalog.
	StatusFree        Status = "free"          // The resource has no charge of its own.
	StatusUsageBased  Status = "usage_based"   // Cost depends on use (requests, GB stored, ...).
	StatusPartial     Status = "partial"       // Some components could not be priced.
	StatusUnsupported Status = "unsupported"   // No pricing rule for this resource type.
	StatusNotFound    Status = "price_missing" // A rule exists, but the catalog has no match.
)

// Component is one billed line of a resource.
type Component struct {
	Name      string  `json:"name"`
	SKU       string  `json:"sku,omitempty"`
	Location  string  `json:"location,omitempty"`
	Quantity  float64 `json:"quantity"`
	Unit      string  `json:"unit"`       // What Quantity counts: "server", "GB", "node", ...
	UnitPrice float64 `json:"unit_price"` // Catalog price of one unit for one PriceUnit.
	PriceUnit string  `json:"price_unit"` // "hour" or "month".
	Monthly   float64 `json:"monthly"`
}

// Cost is the price of one resource in one state (before or after).
type Cost struct {
	Status     Status      `json:"status"`
	Monthly    float64     `json:"monthly"`
	Components []Component `json:"components,omitempty"`
	Notes      []string    `json:"notes,omitempty"`
}

// ResourceEstimate is the cost of one resource before and after the plan.
type ResourceEstimate struct {
	Address string   `json:"address"`
	Type    string   `json:"type"`
	Actions []string `json:"actions"`
	Action  string   `json:"action"` // create, update, replace, delete, no-op, forget, read
	Before  *Cost    `json:"before,omitempty"`
	After   *Cost    `json:"after,omitempty"`
	Delta   float64  `json:"delta"`
}

// MonthlyBefore returns the monthly cost before the plan (0 if absent).
func (r *ResourceEstimate) MonthlyBefore() float64 {
	if r.Before == nil {
		return 0
	}
	return r.Before.Monthly
}

// MonthlyAfter returns the monthly cost after the plan (0 if absent).
func (r *ResourceEstimate) MonthlyAfter() float64 {
	if r.After == nil {
		return 0
	}
	return r.After.Monthly
}

// Report is the result of an estimate.
type Report struct {
	Currency        string             `json:"currency"`
	HoursPerMonth   float64            `json:"hours_per_month"`
	CatalogSource   string             `json:"catalog_source"`
	CatalogFetched  string             `json:"catalog_fetched_at"`
	Resources       []ResourceEstimate `json:"resources"`
	TotalBefore     float64            `json:"total_monthly_before"`
	TotalAfter      float64            `json:"total_monthly_after"`
	TotalDelta      float64            `json:"total_monthly_delta"`
	SkippedOther    int                `json:"skipped_non_scaleway_resources"`
	Counts          map[Action]int     `json:"action_counts"`
	UsageBasedTypes []string           `json:"usage_based_types,omitempty"`
	UnpricedTypes   []string           `json:"unpriced_types,omitempty"`
}

// Action is the normalized plan action of a resource.
type Action = string

// Estimator prices plan resources against a catalog.
type Estimator struct {
	Catalog       *catalog.Catalog
	HoursPerMonth float64
	DefaultZone   string // Used when neither the resource nor the provider sets a zone.
	DefaultRegion string
}

// state is the context for pricing one resource in one state.
type state struct {
	e       *Estimator
	plan    *plan.Plan
	rc      *plan.ResourceChange
	attrs   map[string]any
	unknown map[string]any
	cost    *Cost
}

// Estimate prices every Scaleway managed resource in the plan.
func (e *Estimator) Estimate(p *plan.Plan) *Report {
	if e.HoursPerMonth <= 0 {
		e.HoursPerMonth = DefaultHoursPerMonth
	}
	rep := &Report{
		Currency:      "EUR",
		HoursPerMonth: e.HoursPerMonth,
		CatalogSource: e.Catalog.Source,
		Counts:        map[Action]int{},
	}
	if !e.Catalog.FetchedAt.IsZero() {
		rep.CatalogFetched = e.Catalog.FetchedAt.UTC().Format("2006-01-02 15:04 MST")
	}
	usage := map[string]bool{}
	unpriced := map[string]bool{}

	for i := range p.ResourceChanges {
		rc := &p.ResourceChanges[i]
		if rc.Mode != "managed" {
			continue
		}
		if !strings.HasPrefix(rc.Type, "scaleway_") {
			rep.SkippedOther++
			continue
		}
		re := ResourceEstimate{
			Address: rc.Address,
			Type:    rc.Type,
			Actions: rc.Change.Actions,
			Action:  normalizeAction(rc.Change.Actions),
		}
		if hasBefore(re.Action) {
			re.Before = e.price(p, rc, rc.Change.Before, nil)
		}
		if hasAfter(re.Action) {
			re.After = e.price(p, rc, rc.Change.After, rc.Change.AfterUnknown)
		}
		if re.Action == "forget" && re.Before != nil {
			re.Before.Notes = append(re.Before.Notes, "forget: Terraform stops managing this resource, but it keeps running and stays billed")
		}
		re.Delta = round(re.MonthlyAfter()-re.MonthlyBefore(), 6)
		rep.TotalBefore += re.MonthlyBefore()
		rep.TotalAfter += re.MonthlyAfter()
		rep.Counts[re.Action]++
		for _, c := range []*Cost{re.Before, re.After} {
			if c == nil {
				continue
			}
			switch c.Status {
			case StatusUsageBased:
				usage[rc.Type] = true
			case StatusUnsupported, StatusNotFound, StatusPartial:
				unpriced[rc.Type] = true
			}
		}
		rep.Resources = append(rep.Resources, re)
	}
	rep.TotalBefore = round(rep.TotalBefore, 4)
	rep.TotalAfter = round(rep.TotalAfter, 4)
	rep.TotalDelta = round(rep.TotalAfter-rep.TotalBefore, 4)
	rep.UsageBasedTypes = keys(usage)
	rep.UnpricedTypes = keys(unpriced)
	sort.SliceStable(rep.Resources, func(i, j int) bool { return rep.Resources[i].Address < rep.Resources[j].Address })
	return rep
}

func keys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func normalizeAction(a []string) string {
	switch {
	case len(a) == 2:
		return "replace"
	case len(a) == 1:
		return a[0]
	default:
		return "no-op"
	}
}

func hasBefore(action string) bool {
	switch action {
	case "create", "read":
		return false
	}
	return true
}

func hasAfter(action string) bool {
	switch action {
	case "delete", "forget", "read":
		return false
	}
	return true
}

func (e *Estimator) price(p *plan.Plan, rc *plan.ResourceChange, values, unknown json.RawMessage) *Cost {
	s := &state{e: e, plan: p, rc: rc, cost: &Cost{Status: StatusPriced}}
	if len(values) == 0 || string(values) == "null" {
		return nil
	}
	if err := json.Unmarshal(values, &s.attrs); err != nil {
		s.cost.Status = StatusUnsupported
		s.cost.Notes = append(s.cost.Notes, "cannot read resource values: "+err.Error())
		return s.cost
	}
	if len(unknown) > 0 {
		_ = json.Unmarshal(unknown, &s.unknown)
	}
	rule, ok := rules[rc.Type]
	if !ok {
		rule = fallbackRule(rc.Type)
	}
	rule(s)
	s.finish()
	return s.cost
}

func (s *state) finish() {
	var total float64
	for _, c := range s.cost.Components {
		total += c.Monthly
	}
	s.cost.Monthly = round(total, 6)
	if s.cost.Status == StatusPriced && len(s.cost.Components) == 0 {
		s.cost.Status = StatusFree
	}
}

func round(v float64, digits int) float64 {
	p := 1.0
	for i := 0; i < digits; i++ {
		p *= 10
	}
	if v < 0 {
		return -float64(int64(-v*p+0.5)) / p
	}
	return float64(int64(v*p+0.5)) / p
}

// ---- attribute helpers ----

func (s *state) str(key string) string {
	if v, ok := s.attrs[key].(string); ok {
		return v
	}
	return ""
}

func (s *state) num(key string) (float64, bool) {
	switch v := s.attrs[key].(type) {
	case float64:
		return v, true
	case json.Number:
		f, err := v.Float64()
		return f, err == nil
	}
	return 0, false
}

func (s *state) boolean(key string) bool {
	v, _ := s.attrs[key].(bool)
	return v
}

func (s *state) isUnknown(key string) bool {
	v, _ := s.unknown[key].(bool)
	return v
}

// block returns the first element of a nested block list, or nil.
func (s *state) block(key string) map[string]any {
	switch v := s.attrs[key].(type) {
	case []any:
		if len(v) > 0 {
			m, _ := v[0].(map[string]any)
			return m
		}
	case map[string]any:
		return v
	}
	return nil
}

func (s *state) blockUnknown(key, sub string) bool {
	switch v := s.unknown[key].(type) {
	case bool:
		return v
	case []any:
		if len(v) > 0 {
			if m, ok := v[0].(map[string]any); ok {
				b, _ := m[sub].(bool)
				return b
			}
		}
	}
	return false
}

func (s *state) zone() string {
	if z := s.str("zone"); z != "" {
		return z
	}
	if z := s.plan.ProviderDefault(s.rc, "zone"); z != "" {
		return z
	}
	if r := s.str("region"); r != "" {
		return r + "-1"
	}
	if s.e.DefaultZone != "" {
		return s.e.DefaultZone
	}
	return "fr-par-1"
}

func (s *state) region() string {
	if r := s.str("region"); r != "" {
		return r
	}
	if r := s.plan.ProviderDefault(s.rc, "region"); r != "" {
		return r
	}
	if z := s.str("zone"); z != "" {
		return catalog.RegionOf(z)
	}
	if s.e.DefaultRegion != "" {
		return s.e.DefaultRegion
	}
	return "fr-par"
}

func (s *state) note(format string, args ...any) {
	s.cost.Notes = append(s.cost.Notes, fmt.Sprintf(format, args...))
}

func (s *state) missing(err error) {
	s.note("%v", err)
	if len(s.cost.Components) > 0 || s.cost.Status == StatusPartial {
		s.cost.Status = StatusPartial
	} else {
		s.cost.Status = StatusNotFound
	}
}

func (s *state) partial(format string, args ...any) {
	s.note(format, args...)
	if s.cost.Status == StatusPriced {
		s.cost.Status = StatusPartial
	}
}

// add adds a component for a product. qty counts units (servers, GB, nodes).
// Hourly prices are multiplied by the hours per month. Monthly prices are used as is.
func (s *state) add(name string, p *catalog.Product, qty float64, qtyUnit string) {
	if p == nil || qty == 0 {
		return
	}
	unitPrice := p.UnitPrice()
	priceUnit := "hour"
	monthly := unitPrice * qty * s.e.HoursPerMonth
	switch strings.ToLower(p.Unit()) {
	case "month", "plan":
		priceUnit = "month"
		monthly = unitPrice * qty
	case "minute":
		monthly = unitPrice * 60 * qty * s.e.HoursPerMonth
		unitPrice *= 60
	}
	s.cost.Components = append(s.cost.Components, Component{
		Name:      name,
		SKU:       p.SKU,
		Location:  p.Where(),
		Quantity:  qty,
		Unit:      qtyUnit,
		UnitPrice: unitPrice,
		PriceUnit: priceUnit,
		Monthly:   round(monthly, 6),
	})
}

// addPerSecond adds a component whose price is per unit-second
// (Serverless vCPU-s or GB-s) for resources that run all month.
func (s *state) addPerSecond(name string, p *catalog.Product, qty float64, qtyUnit string) {
	if p == nil || qty == 0 {
		return
	}
	hourly := p.UnitPrice() * 3600
	s.cost.Components = append(s.cost.Components, Component{
		Name:      name,
		SKU:       p.SKU,
		Location:  p.Where(),
		Quantity:  qty,
		Unit:      qtyUnit,
		UnitPrice: hourly,
		PriceUnit: "hour",
		Monthly:   round(hourly*qty*s.e.HoursPerMonth, 6),
	})
}

// find runs a catalog query and records a note when nothing matches.
func (s *state) find(q catalog.Query) *catalog.Product {
	p, err := s.e.Catalog.Find(q)
	if err != nil {
		s.missing(err)
		return nil
	}
	return p
}

// lookupRef finds the planned values of the resource that attr refers to
// (by configuration reference first, then by ID).
func (s *state) lookupRef(attr, wantType string) map[string]any {
	refs := s.plan.References(s.rc, attr)
	for i := range s.plan.ResourceChanges {
		rc := &s.plan.ResourceChanges[i]
		if rc.Type != wantType {
			continue
		}
		ca := plan.ConfigAddress(rc.Address)
		for _, r := range refs {
			if r == ca {
				if m := decode(rc.Change.After); m != nil {
					return m
				}
				return decode(rc.Change.Before)
			}
		}
	}
	id := s.str(attr)
	if id == "" {
		return nil
	}
	for i := range s.plan.ResourceChanges {
		rc := &s.plan.ResourceChanges[i]
		if rc.Type != wantType {
			continue
		}
		for _, raw := range []json.RawMessage{rc.Change.After, rc.Change.Before} {
			if m := decode(raw); m != nil {
				if v, _ := m["id"].(string); v != "" && (v == id || strings.HasSuffix(id, "/"+v) || strings.HasSuffix(v, "/"+id)) {
					return m
				}
			}
		}
	}
	return nil
}

func decode(raw json.RawMessage) map[string]any {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return nil
	}
	return m
}
