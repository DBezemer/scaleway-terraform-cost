# scw-tfcost

`scw-tfcost` estimates the monthly cost of the Scaleway resources in a Terraform or OpenTofu plan. It shows the cost of the full stack before and after the plan, and the cost change of each resource.

## Where the prices come from

The [Scaleway documentation](https://github.com/scaleway/docs-content) does not contain a full price list. It has prices for only a few products, for example Key Manager, Container Registry, and Cockpit. The tool therefore reads prices from the public Scaleway Product Catalog API:

```
GET https://api.scaleway.com/product-catalog/v2alpha1/public-catalog/products
```

This endpoint does not need credentials. The catalog has about 5,800 SKUs (stock keeping units, one per product and location). The tool keeps a copy in `~/.cache/scw-tfcost/catalog.json` and downloads it again after 24 hours.

Most catalog prices are per hour. Storage prices are per GB per hour. The tool uses 730 hours for one month. Two prices in the documentation agree with this rule: a Key Manager key version costs €0.06 per month, and Container Registry storage costs €0.027 per GB per month. Prices do not include VAT.

## Build

You need Go 1.24 or later.

```sh
go build -o bin/scw-tfcost .
```

## Use

1. Make a plan file.

   ```sh
   terraform plan -out plan.tfplan
   ```

2. Give the plan to the tool.

   ```sh
   terraform show -json plan.tfplan > plan.json
   scw-tfcost plan.json
   ```

The tool also accepts a binary plan file. In that case, it runs `terraform show -json` (or `tofu show -json`) itself. The command must run in the initialized Terraform folder, so give that folder with `--chdir`:

```sh
scw-tfcost --chdir ./infra ./infra/plan.tfplan
```

To read the JSON from standard input, use `-`:

```sh
terraform show -json plan.tfplan | scw-tfcost -
```

### Example output

```
RESOURCE                                      ACTION         BEFORE       AFTER       DELTA  NOTE
scaleway_k8s_pool.default                     update         251.41      419.02     +167.61
scaleway_instance_server.web[1]               delete         166.86        0.00     -166.86
scaleway_instance_server.web[0]               update         166.86      329.93     +163.07
scaleway_lb.lb                                replace         16.79       39.42      +22.63
module.extra.scaleway_instance_server.app[0]  create           0.00        7.27       +7.27
scaleway_rdb_instance.db                      unchanged      132.79      132.79        0.00
-------------------------------------------------------------------------------------------
TOTAL                                                        750.17      928.43     +178.25
```

BEFORE is the monthly cost of the resource now. AFTER is the monthly cost after you apply the plan. The TOTAL row gives the cost of the full stack. Add `--details` to see each billed component, its SKU price, and the notes.

### Flags

| Flag | Description |
|---|---|
| `--format table\|markdown\|json` | Output format. Use `markdown` for a pull request comment. |
| `--details` | Show the billed components and the notes of each resource. |
| `--only-changes` | Hide the resources that the plan does not change. The totals still include them. |
| `--max-increase N` | If the monthly cost goes up by more than N EUR, exit with code 3. |
| `--hours N` | Billed hours per month. The default is 730. |
| `--zone`, `--region` | Default location. The tool uses it if the resource and the provider block do not set one. |
| `--refresh` | Download the catalog again. The tool ignores the cache. |
| `--offline` | Use only the cached catalog. |
| `--catalog FILE` | Read the prices from a catalog file. |
| `--save-catalog FILE` | Write the catalog to a file and exit. Use this to prepare a host that has no internet access. |
| `--chdir DIR`, `--tf-bin BIN` | Folder and binary for `terraform show` with a binary plan file. |

Exit codes:

- 0: success.
- 1: error.
- 2: usage error.
- 3: the monthly increase is more than the `--max-increase` limit.

### Use in CI

```sh
terraform show -json plan.tfplan > plan.json
scw-tfcost --format markdown --only-changes --details plan.json > cost.md
scw-tfcost --max-increase 200 plan.json > /dev/null
```

## Priced resources

| Resource | What the tool counts |
|---|---|
| `scaleway_instance_server` | Server hours by type and zone. If the root volume size is set, also the root volume. |
| `scaleway_instance_volume`, `scaleway_block_volume` | GB per type: local SSD, scratch, block SSD, Block 5K, or Block 15K. |
| `scaleway_instance_snapshot`, `scaleway_block_snapshot` | GB of snapshot. A block snapshot uses the size of its source volume as an upper limit. |
| `scaleway_instance_ip`, `scaleway_flexible_ip` | One flexible IP. IPv6 is free. |
| `scaleway_k8s_cluster` | The control plane. Kapsule Mutualized is free. Dedicated and Kosmos plans are billed. |
| `scaleway_k8s_pool` | `size` × node price. If the node root volumes are set, also the root volumes. The notes show the cost at `max_size`. |
| `scaleway_rdb_instance` | Node, management fee, and storage. An HA cluster counts 2 nodes and 2 volumes. |
| `scaleway_rdb_read_replica` | Node, Multi-AZ management fee, and storage of the source database. |
| `scaleway_redis_cluster` | One main node, plus `cluster_size - 1` additional nodes. |
| `scaleway_mongodb_instance` | Nodes, management fee, and storage. |
| `scaleway_lb`, `scaleway_lb_ip` | Load Balancer by type, and the Load Balancer IPv4. |
| `scaleway_vpc_public_gateway`, `scaleway_vpc_public_gateway_ip` | Gateway by type, and its IP. |
| `scaleway_container`, `scaleway_function` | Only the `min_scale` instances, which run all month. |
| `scaleway_file_filesystem` | GB of File Storage. |
| `scaleway_baremetal_server` | Elastic Metal offer, per hour or per month. Setup fees are not counted. |
| `scaleway_key_manager_key`, `scaleway_secret_version` | One stored version. |
| `scaleway_edge_services_plan` | The monthly plan fee. |

The tool marks other types in one of three ways:

- Free: for example security groups, Private Networks, IAM, and DNS records.
- Usage-based: for example Object Storage buckets, registry namespaces, Cockpit, and serverless namespaces. Their cost depends on use, so the tool does not count it.
- Not priced: a type with no pricing rule. The summary lists these types.

Resources from other providers, and data sources, are skipped.

## Limits

- The estimate uses list prices. It does not include free tiers, savings plans, commitments, discounts, or VAT.
- Traffic, requests, backups, and other usage costs are not counted.
- If an attribute that sets the price is unknown until apply, the tool does not price that part. Examples are a root volume size that the image sets, or a pool root volume that Kapsule sets. The resource then shows `partial`, and `--details` gives the reason.
- An autoscaling pool is priced at its current `size`.
- The catalog does not document how HA databases and Multi-AZ fees combine. The tool uses 2 nodes plus one management fee for an HA cluster.
- An action of `forget` removes the resource from the stack total, but the resource keeps running and stays billed.

## Development

```sh
go test ./...
```

The tests use `testdata/catalog.json`, a trimmed copy of the real catalog, so they do not need the network. The copy comes from the public Scaleway Product Catalog API on 2026-12-16. Scaleway owns the price data. `testdata/plan_create.json` is a real plan of `testdata/create_stack.tf`. `testdata/plan_changes.json` is made from it and has updates, a replacement, a delete, a forget, a module, another provider, and a data source.

## License

MIT. See LICENSE.
