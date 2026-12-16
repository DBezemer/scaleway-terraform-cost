package catalog

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func prod(sku, name, zone, region, unit string, price float64, status string) *Product {
	units := int64(price)
	return &Product{
		SKU:           sku,
		Product:       name,
		Locality:      &Locality{Zone: zone, Region: region},
		Price:         &Price{RetailPrice: &Money{CurrencyCode: "EUR", Units: units, Nanos: int64((price - float64(units)) * 1e9)}},
		UnitOfMeasure: &UnitOfMeasure{Unit: unit, Size: 1},
		Status:        status,
	}
}

func TestFindPrefersZoneThenRegionThenStatus(t *testing.T) {
	c := New([]*Product{
		prod("/x/a/fr-par-2", "A", "fr-par-2", "", "hour", 2, "general_availability"),
		prod("/x/a/fr-par-1-old", "A", "fr-par-1", "", "hour", 9, "retired"),
		prod("/x/a/fr-par-1", "A", "fr-par-1", "", "hour", 1, "general_availability"),
		prod("/x/a/fr-par", "A", "", "fr-par", "hour", 5, "general_availability"),
	}, "test")

	p, err := c.Find(Query{Product: "a", Zone: "fr-par-1"})
	if err != nil || p.SKU != "/x/a/fr-par-1" {
		t.Fatalf("zone match: %v %v", p, err)
	}
	// Region-only query: the regional product wins over zonal ones.
	p, err = c.Find(Query{Product: "A", Region: "fr-par"})
	if err != nil || p.SKU != "/x/a/fr-par" {
		t.Fatalf("region match: %v %v", p, err)
	}
	if _, err := c.Find(Query{Product: "A", Zone: "nl-ams-1"}); err == nil {
		t.Fatal("no product in nl-ams: want an error")
	}
}

func TestUnitPriceAndNormalize(t *testing.T) {
	p := prod("/s", "S", "", "", "gigabyte", 0.01, "")
	p.UnitOfMeasure.Size = 25
	if got := p.UnitPrice(); got < 0.000399 || got > 0.000401 {
		t.Errorf("unit price per GB: %v", got)
	}
	if NormalizeType("pro2_xxs") != "PRO2-XXS" {
		t.Error("NormalizeType")
	}
	if RegionOf("nl-ams-3") != "nl-ams" {
		t.Error("RegionOf")
	}
}

func TestFetchPagesAndCache(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		var ps []*Product
		n := 1000
		if page == 2 {
			n = 3
		}
		for i := 0; i < n; i++ {
			ps = append(ps, prod("/p/"+strconv.Itoa(page)+"/"+strconv.Itoa(i), "P", "", "fr-par", "hour", 1, ""))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"products": ps, "total_count": 1003})
	}))
	defer srv.Close()

	cache := filepath.Join(t.TempDir(), "c.json")
	c, err := Load(t.Context(), Options{URL: srv.URL, CachePath: cache, MaxAge: time.Hour})
	if err != nil || len(c.Products) != 1003 || calls != 2 {
		t.Fatalf("fetch: %d products, %d calls, %v", len(c.Products), calls, err)
	}
	// The second load uses the cache.
	c, err = Load(t.Context(), Options{URL: srv.URL, CachePath: cache, MaxAge: time.Hour})
	if err != nil || len(c.Products) != 1003 || calls != 2 {
		t.Fatalf("cache: %d products, %d calls, %v", len(c.Products), calls, err)
	}
	// Offline mode without cache fails.
	if _, err := Load(t.Context(), Options{Offline: true, CachePath: filepath.Join(t.TempDir(), "none.json")}); err == nil {
		t.Fatal("offline without cache: want an error")
	}
}
