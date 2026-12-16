package estimate

import (
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/DBezemer/scaleway-terraform-cost/internal/catalog"
	"github.com/DBezemer/scaleway-terraform-cost/internal/plan"
)

func load(t *testing.T, planFile string) *Report {
	t.Helper()
	cat, err := catalog.Load(t.Context(), catalog.Options{File: filepath.Join("..", "..", "testdata", "catalog.json")})
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(filepath.Join("..", "..", "testdata", planFile))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	p, err := plan.Read(f)
	if err != nil {
		t.Fatal(err)
	}
	return (&Estimator{Catalog: cat}).Estimate(p)
}

func find(t *testing.T, r *Report, addr string) ResourceEstimate {
	t.Helper()
	for _, re := range r.Resources {
		if re.Address == addr {
			return re
		}
	}
	t.Fatalf("resource %s not in report", addr)
	return ResourceEstimate{}
}

func near(a, b float64) bool { return math.Abs(a-b) < 0.01 }

func TestCreatePlan(t *testing.T) {
	r := load(t, "plan_create.json")

	cases := []struct {
		addr    string
		monthly float64
		status  Status
	}{
		// 0.22338 €/h × 730 + 40 GB × 0.000129999 €/GB/h × 730
		{"scaleway_instance_server.web[0]", 163.0674 + 3.7960, StatusPriced},
		{"scaleway_block_volume.data", 100 * 0.000177 * 730, StatusPriced},
		{"scaleway_k8s_cluster.k8s", 0.11 * 730, StatusPriced},
		// 3 × PRO2-XS; root volumes unknown until apply.
		{"scaleway_k8s_pool.default", 3 * 0.1122 * 730, StatusPartial},
		// HA: 2 nodes + management + 2 × 50 GB SBS 5K.
		{"scaleway_rdb_instance.db", (2*0.0583 + 0.0517 + 100*0.000136) * 730, StatusPriced},
		// Replica found through the instance_id reference.
		{"scaleway_rdb_read_replica.replica", (0.0583 + 0.0466 + 50*0.000136) * 730, StatusPriced},
		{"scaleway_redis_cluster.cache", 0.048 * 730, StatusPriced},
		{"scaleway_lb.lb", 0.023 * 730, StatusPriced},
		{"scaleway_lb_ip.lb", 0.005 * 730, StatusPriced},
		{"scaleway_vpc_public_gateway.gw", 0.026 * 730, StatusPriced},
		{"scaleway_instance_ip.web", 0.005 * 730, StatusPriced},
		// 1 vCPU × 1e-5 €/s + 2 GB × 2e-6 €/s, always on.
		{"scaleway_container.api", (1*0.00001 + 2*0.000002) * 3600 * 730, StatusPriced},
		{"scaleway_object_bucket.assets", 0, StatusUsageBased},
		{"scaleway_vpc_private_network.pn", 0, StatusFree},
	}
	for _, c := range cases {
		re := find(t, r, c.addr)
		if re.Action != "create" {
			t.Errorf("%s: action %s, want create", c.addr, re.Action)
		}
		if re.Before != nil {
			t.Errorf("%s: a created resource has no before cost", c.addr)
		}
		if !near(re.MonthlyAfter(), c.monthly) {
			t.Errorf("%s: monthly %.4f, want %.4f (%+v)", c.addr, re.MonthlyAfter(), c.monthly, re.After)
		}
		if re.After.Status != c.status {
			t.Errorf("%s: status %s, want %s (%v)", c.addr, re.After.Status, c.status, re.After.Notes)
		}
	}
	if r.TotalBefore != 0 || !near(r.TotalDelta, r.TotalAfter) {
		t.Errorf("totals: before %.2f after %.2f delta %.2f", r.TotalBefore, r.TotalAfter, r.TotalDelta)
	}
}

func TestChangesPlan(t *testing.T) {
	r := load(t, "plan_changes.json")

	upd := find(t, r, "scaleway_instance_server.web[0]")
	if upd.Action != "update" || !near(upd.Delta, (0.44676-0.22338)*730) {
		t.Errorf("type change PRO2-S -> PRO2-M: action %s delta %.2f", upd.Action, upd.Delta)
	}

	del := find(t, r, "scaleway_instance_server.web[1]")
	if del.Action != "delete" || del.After != nil || !near(del.Delta, -del.MonthlyBefore()) || del.MonthlyBefore() == 0 {
		t.Errorf("delete: %+v", del)
	}

	rep := find(t, r, "scaleway_lb.lb")
	if rep.Action != "replace" || !near(rep.Delta, (0.054-0.023)*730) {
		t.Errorf("replace LB-S -> LB-GP-M: action %s delta %.2f", rep.Action, rep.Delta)
	}

	pool := find(t, r, "scaleway_k8s_pool.default")
	if !near(pool.Delta, 2*(0.1122+20*0.000129999)*730) {
		t.Errorf("pool resize 3 -> 5: delta %.2f", pool.Delta)
	}

	noop := find(t, r, "scaleway_rdb_instance.db")
	if noop.Action != "no-op" || noop.Delta != 0 || noop.MonthlyBefore() == 0 {
		t.Errorf("no-op database: %+v", noop)
	}

	mod := find(t, r, "module.extra.scaleway_instance_server.app[0]")
	if mod.After == nil || mod.After.Components[0].Location != "nl-ams-1" || !near(mod.MonthlyAfter(), (0.008976+20*0.000049)*730) {
		t.Errorf("module server in nl-ams-1: %+v", mod.After)
	}

	if r.SkippedOther != 1 {
		t.Errorf("skipped other providers: %d, want 1", r.SkippedOther)
	}
	for _, re := range r.Resources {
		if re.Type == "scaleway_instance_image" {
			t.Errorf("data sources must be skipped")
		}
	}
	if len(r.UnpricedTypes) != 1 || r.UnpricedTypes[0] != "scaleway_unicorn_thing" {
		t.Errorf("unpriced types: %v", r.UnpricedTypes)
	}

	var sumDelta float64
	for _, re := range r.Resources {
		sumDelta += re.Delta
	}
	if !near(sumDelta, r.TotalDelta) || !near(r.TotalAfter-r.TotalBefore, r.TotalDelta) {
		t.Errorf("total delta %.2f does not match the sum %.2f", r.TotalDelta, sumDelta)
	}
}

func TestHoursPerMonth(t *testing.T) {
	cat, err := catalog.Load(t.Context(), catalog.Options{File: filepath.Join("..", "..", "testdata", "catalog.json")})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join("..", "..", "testdata", "plan_create.json"))
	p, _ := plan.Parse(b)
	r := (&Estimator{Catalog: cat, HoursPerMonth: 100}).Estimate(p)
	if re := find(t, r, "scaleway_k8s_cluster.k8s"); !near(re.MonthlyAfter(), 11) {
		t.Errorf("100 hours at 0.11 €/h: %.2f", re.MonthlyAfter())
	}
}
