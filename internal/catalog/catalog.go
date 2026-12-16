// Package catalog loads Scaleway prices from the public Product Catalog API
// and finds the product that matches a resource.
//
// The public catalog endpoint needs no credentials:
//
//	GET https://api.scaleway.com/product-catalog/v2alpha1/public-catalog/products
package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// DefaultURL is the public Scaleway Product Catalog endpoint.
const DefaultURL = "https://api.scaleway.com/product-catalog/v2alpha1/public-catalog/products"

// Money is the Scaleway money type: units plus nanos (1e-9).
type Money struct {
	CurrencyCode string `json:"currency_code"`
	Units        int64  `json:"units"`
	Nanos        int64  `json:"nanos"`
}

// Float returns the amount as a float.
func (m Money) Float() float64 { return float64(m.Units) + float64(m.Nanos)/1e9 }

// Locality is where a product is sold: a zone, a region, or everywhere.
type Locality struct {
	Zone   string `json:"zone,omitempty"`
	Region string `json:"region,omitempty"`
	Global bool   `json:"global,omitempty"`
}

// UnitOfMeasure is the billing unit of a product.
type UnitOfMeasure struct {
	Unit string `json:"unit"`
	Size int64  `json:"size"`
}

// Price holds the retail price of a product.
type Price struct {
	RetailPrice *Money `json:"retail_price"`
}

// Product is one SKU from the catalog.
type Product struct {
	SKU             string                     `json:"sku"`
	ServiceCategory string                     `json:"service_category,omitempty"`
	ProductCategory string                     `json:"product_category,omitempty"`
	Product         string                     `json:"product"`
	Variant         string                     `json:"variant,omitempty"`
	Description     string                     `json:"description,omitempty"`
	Locality        *Locality                  `json:"locality,omitempty"`
	Price           *Price                     `json:"price,omitempty"`
	UnitOfMeasure   *UnitOfMeasure             `json:"unit_of_measure,omitempty"`
	Status          string                     `json:"status,omitempty"`
	Properties      map[string]json.RawMessage `json:"properties,omitempty"`
}

// UnitPrice returns the price of one unit (price divided by unit size).
func (p *Product) UnitPrice() float64 {
	if p == nil || p.Price == nil || p.Price.RetailPrice == nil {
		return 0
	}
	v := p.Price.RetailPrice.Float()
	if p.UnitOfMeasure != nil && p.UnitOfMeasure.Size > 1 {
		v /= float64(p.UnitOfMeasure.Size)
	}
	return v
}

// Unit returns the billing unit, for example "hour", "gigabyte" or "month".
func (p *Product) Unit() string {
	if p == nil || p.UnitOfMeasure == nil {
		return ""
	}
	return p.UnitOfMeasure.Unit
}

// Currency returns the currency code of the price.
func (p *Product) Currency() string {
	if p == nil || p.Price == nil || p.Price.RetailPrice == nil {
		return ""
	}
	return p.Price.RetailPrice.CurrencyCode
}

// Where returns a short text for the locality of the product.
func (p *Product) Where() string {
	if p == nil || p.Locality == nil {
		return "global"
	}
	switch {
	case p.Locality.Zone != "":
		return p.Locality.Zone
	case p.Locality.Region != "":
		return p.Locality.Region
	default:
		return "global"
	}
}

// Catalog is the full list of products, with indexes for lookups.
type Catalog struct {
	FetchedAt time.Time  `json:"fetched_at"`
	Source    string     `json:"source"`
	Products  []*Product `json:"products"`

	instanceOffers map[string][]*Product
	metalOffers    map[string][]*Product
}

type listResponse struct {
	Products   []*Product `json:"products"`
	TotalCount int        `json:"total_count"`
}

// Options control where the catalog comes from.
type Options struct {
	URL       string        // API endpoint. Empty means DefaultURL.
	CachePath string        // Cache file. Empty means no cache.
	MaxAge    time.Duration // A cache older than this is refreshed.
	Refresh   bool          // Ignore the cache and fetch again.
	Offline   bool          // Never use the network.
	File      string        // Load this file and do not use the API.
	Client    *http.Client
}

// Load returns the catalog from a file, the cache, or the API.
func Load(ctx context.Context, o Options) (*Catalog, error) {
	if o.File != "" {
		return readFile(o.File)
	}
	if o.CachePath != "" && !o.Refresh {
		if c, err := readFile(o.CachePath); err == nil {
			if o.Offline || o.MaxAge <= 0 || time.Since(c.FetchedAt) < o.MaxAge {
				return c, nil
			}
		} else if o.Offline {
			return nil, fmt.Errorf("offline mode and no usable cache at %s: %w", o.CachePath, err)
		}
	}
	if o.Offline {
		return nil, errors.New("offline mode and no catalog cache")
	}
	c, err := Fetch(ctx, o.URL, o.Client)
	if err != nil {
		// A stale cache is better than nothing.
		if o.CachePath != "" {
			if old, rerr := readFile(o.CachePath); rerr == nil {
				fmt.Fprintf(os.Stderr, "warning: cannot refresh the price catalog (%v); using the cache from %s\n", err, old.FetchedAt.Format(time.RFC3339))
				return old, nil
			}
		}
		return nil, err
	}
	if o.CachePath != "" {
		if err := c.Save(o.CachePath); err != nil {
			fmt.Fprintf(os.Stderr, "warning: cannot write the catalog cache: %v\n", err)
		}
	}
	return c, nil
}

// Fetch downloads every page of the public catalog.
func Fetch(ctx context.Context, endpoint string, client *http.Client) (*Catalog, error) {
	if endpoint == "" {
		endpoint = DefaultURL
	}
	if client == nil {
		client = &http.Client{Timeout: 60 * time.Second}
	}
	const pageSize = 1000
	var all []*Product
	for page := 1; page <= 100; page++ {
		u, err := url.Parse(endpoint)
		if err != nil {
			return nil, err
		}
		q := u.Query()
		q.Set("page", strconv.Itoa(page))
		q.Set("page_size", strconv.Itoa(pageSize))
		u.RawQuery = q.Encode()

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", "scw-tfcost")
		resp, err := client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("fetch price catalog: %w", err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("read price catalog: %w", err)
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("fetch price catalog: HTTP %d: %s", resp.StatusCode, truncate(string(body), 200))
		}
		var lr listResponse
		if err := json.Unmarshal(body, &lr); err != nil {
			return nil, fmt.Errorf("decode price catalog: %w", err)
		}
		all = append(all, lr.Products...)
		if len(lr.Products) < pageSize || (lr.TotalCount > 0 && len(all) >= lr.TotalCount) {
			break
		}
	}
	c := &Catalog{FetchedAt: time.Now().UTC(), Source: endpoint, Products: all}
	c.index()
	return c, nil
}

// New builds a catalog from a list of products. Tests use it.
func New(products []*Product, source string) *Catalog {
	c := &Catalog{FetchedAt: time.Now().UTC(), Source: source, Products: products}
	c.index()
	return c
}

// Save writes the catalog to a JSON file.
func (c *Catalog) Save(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// readFile reads a cache file, or a raw API response ({"products": [...]}).
func readFile(path string) (*Catalog, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Catalog
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("decode catalog %s: %w", path, err)
	}
	if len(c.Products) == 0 {
		return nil, fmt.Errorf("catalog %s has no products", path)
	}
	if c.Source == "" {
		c.Source = path
	}
	if c.FetchedAt.IsZero() {
		if st, err := os.Stat(path); err == nil {
			c.FetchedAt = st.ModTime().UTC()
		}
	}
	c.index()
	return &c, nil
}

func (c *Catalog) index() {
	c.instanceOffers = map[string][]*Product{}
	c.metalOffers = map[string][]*Product{}
	for _, p := range c.Products {
		if p == nil {
			continue
		}
		if raw, ok := p.Properties["instance"]; ok {
			var v struct {
				OfferID string `json:"offer_id"`
			}
			if json.Unmarshal(raw, &v) == nil && v.OfferID != "" {
				k := NormalizeType(v.OfferID)
				c.instanceOffers[k] = append(c.instanceOffers[k], p)
			}
		}
		if raw, ok := p.Properties["elastic_metal"]; ok {
			var v struct {
				OfferID string `json:"offer_id"`
			}
			if json.Unmarshal(raw, &v) == nil && v.OfferID != "" {
				c.metalOffers[strings.ToLower(v.OfferID)] = append(c.metalOffers[strings.ToLower(v.OfferID)], p)
			}
		}
	}
}

// NormalizeType turns "pro2_s" or "Pro2-S" into "PRO2-S".
func NormalizeType(s string) string {
	return strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(s), "_", "-"))
}

// RegionOf returns the region of a zone: "fr-par-1" gives "fr-par".
func RegionOf(zone string) string {
	parts := strings.Split(zone, "-")
	if len(parts) == 3 {
		return parts[0] + "-" + parts[1]
	}
	return zone
}

// Query describes the product to find. Set Product, SKUPrefix, or both.
type Query struct {
	Product   string // Exact product name, case is ignored.
	SKUPrefix string // Start of the SKU, case is ignored.
	Unit      string // Optional billing unit, for example "hour" or "month".
	Zone      string // Wanted zone, for example "fr-par-1".
	Region    string // Wanted region. Derived from Zone when empty.
}

func (q Query) String() string {
	var parts []string
	if q.Product != "" {
		parts = append(parts, fmt.Sprintf("product %q", q.Product))
	}
	if q.SKUPrefix != "" {
		parts = append(parts, fmt.Sprintf("sku %s*", q.SKUPrefix))
	}
	if q.Unit != "" {
		parts = append(parts, "unit "+q.Unit)
	}
	loc := q.Zone
	if loc == "" {
		loc = q.Region
	}
	if loc != "" {
		parts = append(parts, "in "+loc)
	}
	return strings.Join(parts, ", ")
}

// ErrNotFound means no product matches a query.
var ErrNotFound = errors.New("no matching product in the Scaleway price catalog")

// Find returns the best product for a query, or ErrNotFound.
func (c *Catalog) Find(q Query) (*Product, error) {
	return pick(c.Products, q)
}

// FindInstance returns the Instance offer (for example "PRO2-S") in a zone.
func (c *Catalog) FindInstance(offer, zone string) (*Product, error) {
	cands := c.instanceOffers[NormalizeType(offer)]
	q := Query{Zone: zone, Unit: "hour"}
	// Prefer the current SKU family over older /compute/ SKUs.
	var current []*Product
	for _, p := range cands {
		if strings.HasPrefix(p.SKU, "/instance/server/") {
			current = append(current, p)
		}
	}
	if p, err := pick(current, q); err == nil {
		return p, nil
	}
	p, err := pick(cands, q)
	if err != nil {
		return nil, fmt.Errorf("%w: instance type %s in %s", ErrNotFound, NormalizeType(offer), zone)
	}
	return p, nil
}

// FindElasticMetal returns an Elastic Metal offer by catalog offer ID or by name.
func (c *Catalog) FindElasticMetal(offer, zone, unit string) (*Product, error) {
	id := strings.ToLower(offer)
	if i := strings.LastIndex(id, "/"); i >= 0 { // "fr-par-1/<uuid>"
		id = id[i+1:]
	}
	if cands, ok := c.metalOffers[id]; ok {
		if p, err := pick(cands, Query{Zone: zone}); err == nil {
			return p, nil
		}
	}
	if unit == "" {
		unit = "hour"
	}
	return c.Find(Query{Product: NormalizeType(offer), Zone: zone, Unit: unit, SKUPrefix: "/baremetal/"})
}

func pick(cands []*Product, q Query) (*Product, error) {
	region := q.Region
	if region == "" && q.Zone != "" {
		region = RegionOf(q.Zone)
	}
	var best *Product
	bestScore := -1
	for _, p := range cands {
		if p == nil || p.Price == nil || p.Price.RetailPrice == nil {
			continue
		}
		if q.Product != "" && !strings.EqualFold(strings.TrimSpace(p.Product), strings.TrimSpace(q.Product)) {
			continue
		}
		if q.SKUPrefix != "" && !strings.HasPrefix(strings.ToLower(p.SKU), strings.ToLower(q.SKUPrefix)) {
			continue
		}
		if q.Unit != "" && !strings.EqualFold(p.Unit(), q.Unit) {
			continue
		}
		ls := localityScore(p.Locality, q.Zone, region)
		if ls < 0 {
			continue
		}
		score := ls*10 + statusScore(p.Status)
		if score > bestScore {
			best, bestScore = p, score
		}
	}
	if best == nil {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, q)
	}
	return best, nil
}

// localityScore ranks how well a product's locality matches. -1 means no match.
func localityScore(l *Locality, zone, region string) int {
	if l == nil || (l.Zone == "" && l.Region == "") {
		return 1 // global
	}
	if zone == "" && region == "" {
		return 1
	}
	if l.Zone != "" {
		if zone != "" && l.Zone == zone {
			return 5
		}
		if zone == "" && region != "" && RegionOf(l.Zone) == region {
			// Region-only query: prefer the first zone of the region.
			if strings.HasSuffix(l.Zone, "-1") {
				return 3
			}
			return 2
		}
		return -1
	}
	if region != "" && l.Region == region {
		return 4
	}
	return -1
}

func statusScore(s string) int {
	switch s {
	case "general_availability":
		return 5
	case "public_beta", "preview", "private_beta":
		return 4
	case "end_of_new_features", "end_of_growth", "end_of_deployment", "end_of_support", "end_of_sale":
		return 3
	case "end_of_life", "retired":
		return 1
	default:
		return 2
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
