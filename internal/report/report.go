// Package report writes an estimate as a text table, Markdown, or JSON.
package report

import (
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/DBezemer/scaleway-terraform-cost/internal/estimate"
)

// Options control what the report shows.
type Options struct {
	Details     bool // Show the billed components of each resource.
	OnlyChanges bool // Hide resources with no cost change and no plan action.
}

// JSON writes the report as indented JSON.
func JSON(w io.Writer, r *estimate.Report) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(r)
}

func money(v float64) string { return fmt.Sprintf("%.2f", v) }

func signed(v float64) string {
	switch {
	case v > 0.004:
		return fmt.Sprintf("+%.2f", v)
	case v < -0.004:
		return fmt.Sprintf("-%.2f", -v)
	default:
		return "0.00"
	}
}

func visible(r *estimate.Report, o Options) []estimate.ResourceEstimate {
	var out []estimate.ResourceEstimate
	for _, re := range r.Resources {
		if o.OnlyChanges && re.Action == "no-op" && abs(re.Delta) < 0.005 {
			continue
		}
		out = append(out, re)
	}
	// Biggest absolute change first, then the biggest cost.
	sort.SliceStable(out, func(i, j int) bool {
		di, dj := abs(out[i].Delta), abs(out[j].Delta)
		if di != dj {
			return di > dj
		}
		return out[i].MonthlyAfter()+out[i].MonthlyBefore() > out[j].MonthlyAfter()+out[j].MonthlyBefore()
	})
	return out
}

func abs(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}

func actionLabel(a string) string {
	switch a {
	case "no-op":
		return "unchanged"
	default:
		return a
	}
}

// mainCost returns the cost to describe: after, or before for deletes.
func mainCost(re estimate.ResourceEstimate) *estimate.Cost {
	if re.After != nil {
		return re.After
	}
	return re.Before
}

func statusLabel(re estimate.ResourceEstimate) string {
	c := mainCost(re)
	if c == nil {
		return ""
	}
	switch c.Status {
	case estimate.StatusFree:
		return "free"
	case estimate.StatusUsageBased:
		return "usage-based"
	case estimate.StatusPartial:
		return "partial"
	case estimate.StatusUnsupported:
		return "not priced"
	case estimate.StatusNotFound:
		return "price missing"
	}
	return ""
}

// Text writes a table for a terminal.
func Text(w io.Writer, r *estimate.Report, o Options) error {
	fmt.Fprintf(w, "Scaleway cost estimate (%s per month, %g hours, prices without VAT)\n", r.Currency, r.HoursPerMonth)
	fmt.Fprintf(w, "Price catalog: %s (%s)\n\n", r.CatalogSource, r.CatalogFetched)

	rows := visible(r, o)
	width := len("RESOURCE")
	for _, re := range rows {
		if len(re.Address) > width {
			width = len(re.Address)
		}
	}
	line := func(addr, action, before, after, delta, note string) {
		fmt.Fprintf(w, "%-*s  %-9s  %10s  %10s  %10s  %s\n", width, addr, action, before, after, delta, note)
	}
	line("RESOURCE", "ACTION", "BEFORE", "AFTER", "DELTA", "NOTE")
	for _, re := range rows {
		line(re.Address, actionLabel(re.Action), money(re.MonthlyBefore()), money(re.MonthlyAfter()), signed(re.Delta), statusLabel(re))
		if o.Details {
			writeDetails(w, re)
		}
	}
	fmt.Fprintln(w, strings.Repeat("-", width+2+9+2+10+2+10+2+10))
	line("TOTAL", "", money(r.TotalBefore), money(r.TotalAfter), signed(r.TotalDelta), "")
	writeSummary(w, r, "")
	return nil
}

func writeDetails(w io.Writer, re estimate.ResourceEstimate) {
	show := func(prefix string, c *estimate.Cost) {
		if c == nil {
			return
		}
		for _, comp := range c.Components {
			fmt.Fprintf(w, "    %s%s: %g %s × %.6g €/%s (%s) = %s/month\n",
				prefix, comp.Name, comp.Quantity, comp.Unit, comp.UnitPrice, comp.PriceUnit, comp.Location, money(comp.Monthly))
		}
		for _, n := range c.Notes {
			fmt.Fprintf(w, "    %snote: %s\n", prefix, n)
		}
	}
	switch re.Action {
	case "update", "replace":
		if re.Before != nil && re.After != nil && sameComponents(re.Before, re.After) {
			show("", re.After)
			return
		}
		show("before: ", re.Before)
		show("after:  ", re.After)
	case "delete", "forget":
		show("", re.Before)
	default:
		show("", re.After)
	}
}

func sameComponents(a, b *estimate.Cost) bool {
	if len(a.Components) != len(b.Components) {
		return false
	}
	for i := range a.Components {
		if a.Components[i] != b.Components[i] {
			return false
		}
	}
	return true
}

func writeSummary(w io.Writer, r *estimate.Report, bullet string) {
	var parts []string
	for _, a := range []string{"create", "update", "replace", "delete", "forget", "no-op"} {
		if n := r.Counts[a]; n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, actionLabel(a)))
		}
	}
	fmt.Fprintf(w, "\n%sResources: %s.\n", bullet, strings.Join(parts, ", "))
	fmt.Fprintf(w, "%sMonthly cost: %s → %s EUR (%s EUR).\n", bullet, money(r.TotalBefore), money(r.TotalAfter), signed(r.TotalDelta))
	if len(r.UsageBasedTypes) > 0 {
		fmt.Fprintf(w, "%sUsage-based costs are not included for: %s.\n", bullet, strings.Join(r.UsageBasedTypes, ", "))
	}
	if len(r.UnpricedTypes) > 0 {
		fmt.Fprintf(w, "%sSome costs could not be priced for: %s. Use --details to see why.\n", bullet, strings.Join(r.UnpricedTypes, ", "))
	}
	if r.SkippedOther > 0 {
		fmt.Fprintf(w, "%sResources from other providers (skipped): %d.\n", bullet, r.SkippedOther)
	}
}

// Markdown writes a report for a pull request comment.
func Markdown(w io.Writer, r *estimate.Report, o Options) error {
	fmt.Fprintf(w, "### Scaleway cost estimate\n\n")
	fmt.Fprintf(w, "| | Monthly (%s, without VAT) |\n|---|---:|\n", r.Currency)
	fmt.Fprintf(w, "| Before | %s |\n| After | %s |\n| Change | **%s** |\n\n", money(r.TotalBefore), money(r.TotalAfter), signed(r.TotalDelta))

	fmt.Fprintf(w, "| Resource | Action | Before | After | Change | Note |\n|---|---|---:|---:|---:|---|\n")
	for _, re := range visible(r, o) {
		fmt.Fprintf(w, "| `%s` | %s | %s | %s | %s | %s |\n", re.Address, actionLabel(re.Action),
			money(re.MonthlyBefore()), money(re.MonthlyAfter()), signed(re.Delta), statusLabel(re))
	}
	if o.Details {
		fmt.Fprintf(w, "\n<details><summary>Price details</summary>\n\n")
		for _, re := range visible(r, o) {
			c := mainCost(re)
			if c == nil || (len(c.Components) == 0 && len(c.Notes) == 0) {
				continue
			}
			fmt.Fprintf(w, "`%s`\n", re.Address)
			for _, comp := range c.Components {
				fmt.Fprintf(w, "- %s: %g %s × %.6g €/%s (%s, `%s`) = %s\n", comp.Name, comp.Quantity, comp.Unit, comp.UnitPrice, comp.PriceUnit, comp.Location, comp.SKU, money(comp.Monthly))
			}
			for _, n := range c.Notes {
				fmt.Fprintf(w, "- note: %s\n", n)
			}
			fmt.Fprintln(w)
		}
		fmt.Fprintf(w, "</details>\n")
	}
	writeSummary(w, r, "")
	fmt.Fprintf(w, "\n_Prices from the Scaleway Product Catalog (%s), %g hours per month._\n", r.CatalogFetched, r.HoursPerMonth)
	return nil
}
