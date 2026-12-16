// Command scw-tfcost estimates the monthly cost of the Scaleway resources in
// a Terraform or OpenTofu plan, and the cost change that the plan causes.
//
// Usage:
//
//	terraform plan -out plan.tfplan
//	terraform show -json plan.tfplan > plan.json
//	scw-tfcost plan.json
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/DBezemer/scaleway-terraform-cost/internal/catalog"
	"github.com/DBezemer/scaleway-terraform-cost/internal/estimate"
	"github.com/DBezemer/scaleway-terraform-cost/internal/plan"
	"github.com/DBezemer/scaleway-terraform-cost/internal/report"
)

// Exit codes.
const (
	exitOK        = 0
	exitError     = 1
	exitUsage     = 2
	exitThreshold = 3
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	fs := flag.NewFlagSet("scw-tfcost", flag.ContinueOnError)
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), `scw-tfcost estimates Scaleway costs for a Terraform or OpenTofu plan.

Usage:
  scw-tfcost [flags] <plan.json | plan.tfplan | ->

The plan is the JSON from "terraform show -json plan.tfplan", or a binary
plan file. For a binary plan file, scw-tfcost runs "terraform show -json"
(or "tofu show -json") in the folder given by --chdir. Use "-" to read the
JSON from standard input.

Flags:
`)
		fs.PrintDefaults()
		fmt.Fprintf(fs.Output(), `
Exit codes: 0 success, 1 error, 2 usage error, 3 --max-increase exceeded.
`)
	}

	cacheDefault := ""
	if dir, err := os.UserCacheDir(); err == nil {
		cacheDefault = filepath.Join(dir, "scw-tfcost", "catalog.json")
	}

	var (
		format      = fs.String("format", "table", "output format: table, markdown, or json")
		details     = fs.Bool("details", false, "show the billed components and notes of each resource")
		onlyChanges = fs.Bool("only-changes", false, "hide resources that the plan does not change")
		hours       = fs.Float64("hours", estimate.DefaultHoursPerMonth, "billed hours per month")
		zone        = fs.String("zone", "", "default zone when the plan and provider do not set one (default fr-par-1)")
		region      = fs.String("region", "", "default region when the plan and provider do not set one (default fr-par)")
		catalogFile = fs.String("catalog", "", "read prices from this catalog JSON file, not from the API")
		cachePath   = fs.String("cache", cacheDefault, "catalog cache file (empty to disable the cache)")
		cacheTTL    = fs.Duration("cache-ttl", 24*time.Hour, "refresh the cached catalog when it is older than this")
		refresh     = fs.Bool("refresh", false, "download the catalog again, even if the cache is fresh")
		offline     = fs.Bool("offline", false, "use only the cached catalog; never call the API")
		apiURL      = fs.String("api-url", catalog.DefaultURL, "Scaleway Product Catalog endpoint")
		tfBin       = fs.String("tf-bin", "", "terraform or tofu binary for binary plan files (default: the first one in PATH)")
		chdir       = fs.String("chdir", "", "working folder for \"terraform show\" with a binary plan file")
		maxIncrease = fs.Float64("max-increase", -1, "exit with code 3 when the monthly increase is more than this amount (EUR); negative disables")
		saveCatalog = fs.String("save-catalog", "", "write the catalog to this file and exit (no plan needed)")
	)
	// Accept flags before and after the plan path: "scw-tfcost plan.json --details".
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return exitOK
			}
			return exitUsage
		}
		if fs.NArg() == 0 {
			break
		}
		positional = append(positional, fs.Arg(0))
		args = fs.Args()[1:]
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	cat, err := catalog.Load(ctx, catalog.Options{
		URL:       *apiURL,
		CachePath: *cachePath,
		MaxAge:    *cacheTTL,
		Refresh:   *refresh,
		Offline:   *offline,
		File:      *catalogFile,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: load the price catalog: %v\n", err)
		return exitError
	}

	if *saveCatalog != "" {
		if err := cat.Save(*saveCatalog); err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return exitError
		}
		fmt.Fprintf(os.Stderr, "wrote %d products to %s\n", len(cat.Products), *saveCatalog)
		return exitOK
	}

	if len(positional) != 1 {
		fs.Usage()
		return exitUsage
	}

	p, err := plan.LoadFile(positional[0], *tfBin, *chdir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: read the plan: %v\n", err)
		return exitError
	}

	est := &estimate.Estimator{
		Catalog:       cat,
		HoursPerMonth: *hours,
		DefaultZone:   *zone,
		DefaultRegion: *region,
	}
	rep := est.Estimate(p)

	opts := report.Options{Details: *details, OnlyChanges: *onlyChanges}
	switch strings.ToLower(*format) {
	case "table", "text":
		err = report.Text(os.Stdout, rep, opts)
	case "markdown", "md":
		err = report.Markdown(os.Stdout, rep, opts)
	case "json":
		err = report.JSON(os.Stdout, rep)
	default:
		fmt.Fprintf(os.Stderr, "error: unknown format %q (use table, markdown, or json)\n", *format)
		return exitUsage
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return exitError
	}

	if *maxIncrease >= 0 && rep.TotalDelta > *maxIncrease {
		fmt.Fprintf(os.Stderr, "monthly cost increase %.2f EUR is more than the limit %.2f EUR\n", rep.TotalDelta, *maxIncrease)
		return exitThreshold
	}
	return exitOK
}
