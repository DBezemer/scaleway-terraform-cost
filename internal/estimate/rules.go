package estimate

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/DBezemer/scaleway-terraform-cost/internal/catalog"
)

type rule func(s *state)

// rules maps a Terraform resource type to its pricing rule.
var rules = map[string]rule{
	"scaleway_instance_server":       instanceServer,
	"scaleway_instance_volume":       instanceVolume,
	"scaleway_instance_snapshot":     instanceSnapshot,
	"scaleway_instance_ip":           instanceIP,
	"scaleway_block_volume":          blockVolume,
	"scaleway_block_snapshot":        blockSnapshot,
	"scaleway_flexible_ip":           flexibleIP,
	"scaleway_k8s_cluster":           k8sCluster,
	"scaleway_k8s_pool":              k8sPool,
	"scaleway_rdb_instance":          rdbInstance,
	"scaleway_rdb_read_replica":      rdbReadReplica,
	"scaleway_redis_cluster":         redisCluster,
	"scaleway_mongodb_instance":      mongodbInstance,
	"scaleway_lb":                    loadBalancer,
	"scaleway_lb_ip":                 loadBalancerIP,
	"scaleway_vpc_public_gateway":    publicGateway,
	"scaleway_vpc_public_gateway_ip": publicGatewayIP,
	"scaleway_container":             serverlessContainer,
	"scaleway_function":              serverlessFunction,
	"scaleway_file_filesystem":       fileSystem,
	"scaleway_baremetal_server":      baremetalServer,
	"scaleway_key_manager_key":       keyManagerKey,
	"scaleway_secret_version":        secretVersion,
	"scaleway_edge_services_plan":    edgeServicesPlan,
	"scaleway_vpc_private_network":   vpcPrivateNetwork,
}

// freeTypes have no charge of their own.
var freeTypes = map[string]bool{
	"scaleway_vpc":                                 true,
	"scaleway_vpc_gateway_network":                 true,
	"scaleway_vpc_public_gateway_dhcp":             true,
	"scaleway_vpc_public_gateway_dhcp_reservation": true,
	"scaleway_vpc_public_gateway_pat_rule":         true,
	"scaleway_vpc_route":                           true,
	"scaleway_vpc_acl":                             true,
	"scaleway_instance_security_group":             true,
	"scaleway_instance_security_group_rules":       true,
	"scaleway_instance_placement_group":            true,
	"scaleway_instance_private_nic":                true,
	"scaleway_instance_user_data":                  true,
	"scaleway_instance_image":                      true,
	"scaleway_k8s_acl":                             true,
	"scaleway_lb_backend":                          true,
	"scaleway_lb_frontend":                         true,
	"scaleway_lb_acl":                              true,
	"scaleway_lb_certificate":                      true,
	"scaleway_lb_route":                            true,
	"scaleway_lb_private_network":                  true,
	"scaleway_rdb_database":                        true,
	"scaleway_rdb_user":                            true,
	"scaleway_rdb_privilege":                       true,
	"scaleway_rdb_acl":                             true,
	"scaleway_redis_acl":                           true,
	"scaleway_domain_record":                       true,
	"scaleway_domain_zone":                         true,
	"scaleway_secret":                              true,
	"scaleway_ipam_ip":                             true,
	"scaleway_ipam_ip_reverse_dns":                 true,
	"scaleway_instance_ip_reverse_dns":             true,
	"scaleway_container_domain":                    true,
	"scaleway_container_cron":                      true,
	"scaleway_container_token":                     true,
	"scaleway_container_trigger":                   true,
	"scaleway_function_cron":                       true,
	"scaleway_function_domain":                     true,
	"scaleway_function_token":                      true,
	"scaleway_function_trigger":                    true,
	"scaleway_mongodb_user":                        true,
	"scaleway_cockpit_token":                       true,
	"scaleway_cockpit_grafana_user":                true,
	"scaleway_cockpit_alert_manager":               true,
	"scaleway_tem_webhook":                         true,
	"scaleway_baremetal_private_network":           true,
	"scaleway_flexible_ip_mac_address":             true,
}

// usageTypes are billed on use only (storage, requests, traffic).
var usageTypes = map[string]string{
	"scaleway_object_bucket":             "billed per GB stored and per GB of egress",
	"scaleway_object":                    "billed per GB stored",
	"scaleway_registry_namespace":        "billed per GB stored and per GB of egress",
	"scaleway_container_namespace":       "billed by the containers that it holds",
	"scaleway_function_namespace":        "billed by the functions that it holds",
	"scaleway_job_definition":            "billed per vCPU-second and GB-second of job runs",
	"scaleway_sdb_sql_database":          "Serverless SQL Database: billed per vCPU-second and per GB stored",
	"scaleway_cockpit":                   "billed per sample, per GB of logs, and per retention day",
	"scaleway_cockpit_source":            "billed per sample, per GB of logs, and per retention day",
	"scaleway_tem_domain":                "billed per email sent (or by the Transactional Email plan)",
	"scaleway_rdb_database_backup":       "billed per GB of backup stored",
	"scaleway_rdb_snapshot":              "billed per GB of snapshot stored",
	"scaleway_mongodb_snapshot":          "billed per GB of snapshot stored",
	"scaleway_key_manager_key_rotation":  "billed per key version",
	"scaleway_edge_services_pipeline":    "billed per pipeline and per GB served",
	"scaleway_edge_services_cache_stage": "billed per GB served from the cache",
	"scaleway_edge_services_waf_stage":   "billed per request inspected",
	"scaleway_inference_deployment":      "billed per node hour; node type is not mapped yet",
}

func fallbackRule(t string) rule {
	return func(s *state) {
		switch {
		case freeTypes[t],
			strings.HasPrefix(t, "scaleway_iam_"),
			strings.HasPrefix(t, "scaleway_account_"),
			strings.HasPrefix(t, "scaleway_object_bucket_"),
			strings.HasPrefix(t, "scaleway_domain_"):
			s.cost.Status = StatusFree
		case usageTypes[t] != "":
			s.cost.Status = StatusUsageBased
			s.note("%s", usageTypes[t])
		case strings.HasPrefix(t, "scaleway_mnq_"),
			strings.HasPrefix(t, "scaleway_cockpit_"),
			strings.HasPrefix(t, "scaleway_edge_services_"),
			strings.HasPrefix(t, "scaleway_tem_"):
			s.cost.Status = StatusUsageBased
			s.note("billed on use")
		default:
			s.cost.Status = StatusUnsupported
			s.note("no pricing rule for %s", t)
		}
	}
}

// ---- Instances and storage ----

func instanceServer(s *state) {
	zone := s.zone()
	offer := s.str("type")
	var prod *catalog.Product
	if offer == "" {
		s.missing(fmt.Errorf("instance type is unknown until apply"))
	} else if p, err := s.e.Catalog.FindInstance(offer, zone); err != nil {
		s.missing(err)
	} else {
		prod = p
		if s.str("state") == "stopped" {
			s.note("state is \"stopped\": Scaleway does not bill compute for a powered-off server; volumes stay billed")
		} else {
			s.add("Instance "+catalog.NormalizeType(offer), p, 1, "server")
		}
	}

	rv := s.block("root_volume")
	vt, _ := rv["volume_type"].(string)
	size, hasSize := rv["size_in_gb"].(float64)
	iops, _ := rv["sbs_iops"].(float64)
	if vt == "" {
		if hasLocalStorage(prod) {
			vt = "l_ssd"
		} else {
			vt = "sbs_volume"
		}
		if hasSize {
			s.note("root volume type is not set; assumed %s", vt)
		}
	}
	if !hasSize || size == 0 {
		s.partial("root volume size is set by the image at apply time; root volume not priced (set root_volume.size_in_gb to price it)")
		return
	}
	s.volume("Root volume", vt, size, iops, zone)
}

func hasLocalStorage(p *catalog.Product) bool {
	if p == nil {
		return false
	}
	raw, ok := p.Properties["hardware"]
	if !ok {
		return false
	}
	var hw struct {
		Storage struct {
			Description string `json:"description"`
		} `json:"storage"`
	}
	_ = json.Unmarshal(raw, &hw)
	return strings.Contains(strings.ToLower(hw.Storage.Description), "local")
}

// volume prices an Instance or Block Storage volume of a given type.
func (s *state) volume(label, vtype string, sizeGB, iops float64, zone string) {
	var q catalog.Query
	switch strings.ToLower(vtype) {
	case "l_ssd", "lssd":
		q = catalog.Query{SKUPrefix: "/instance/volume/l_ssd/"}
		label += " (local SSD)"
	case "scratch":
		q = catalog.Query{SKUPrefix: "/instance/volume/scratch/"}
		label += " (scratch)"
	case "b_ssd", "bssd":
		q = catalog.Query{SKUPrefix: "/storage/block/volume-bssd/"}
		label += " (block SSD)"
	case "sbs_15k":
		q = catalog.Query{SKUPrefix: "/storage/block/volume-low-latency-15k/"}
		label += " (Block 15K IOPS)"
	default: // sbs_volume, sbs_5k
		if iops >= 15000 || strings.EqualFold(vtype, "sbs_15k") {
			q = catalog.Query{SKUPrefix: "/storage/block/volume-low-latency-15k/"}
			label += " (Block 15K IOPS)"
		} else {
			q = catalog.Query{SKUPrefix: "/storage/block/volume-low-latency-5k/"}
			label += " (Block 5K IOPS)"
		}
	}
	q.Zone = zone
	if p := s.find(q); p != nil {
		s.add(label, p, sizeGB, "GB")
	}
}

func instanceVolume(s *state) {
	size, ok := s.num("size_in_gb")
	if !ok || size == 0 {
		s.partial("size_in_gb is unknown until apply; not priced")
		return
	}
	s.volume("Volume", s.str("type"), size, 0, s.zone())
}

func blockVolume(s *state) {
	size, ok := s.num("size_in_gb")
	if !ok || size == 0 {
		s.partial("size_in_gb is unknown until apply (for example, from a snapshot); not priced")
		return
	}
	iops, _ := s.num("iops")
	vt := "sbs_5k"
	if iops >= 15000 {
		vt = "sbs_15k"
	}
	s.volume("Block volume", vt, size, iops, s.zone())
}

func instanceSnapshot(s *state) {
	size, ok := s.num("size_in_gb")
	if !ok || size == 0 {
		s.cost.Status = StatusUsageBased
		s.note("billed per GB of snapshot; size is known only after apply")
		return
	}
	prefix := "/storage/block/snapshot/"
	if s.str("type") == "l_ssd" {
		prefix = "/instance/snapshot/l_ssd/"
	}
	if p := s.find(catalog.Query{SKUPrefix: prefix, Zone: s.zone()}); p != nil {
		s.add("Snapshot", p, size, "GB")
	}
}

func blockSnapshot(s *state) {
	vol := s.lookupRef("volume_id", "scaleway_block_volume")
	size, _ := vol["size_in_gb"].(float64)
	if size == 0 {
		s.cost.Status = StatusUsageBased
		s.note("billed per GB of snapshot; the source volume size is unknown")
		return
	}
	if p := s.find(catalog.Query{SKUPrefix: "/storage/block/snapshot/", Zone: s.zone()}); p != nil {
		s.add("Snapshot (source volume size, upper bound)", p, size, "GB")
	}
}

func fileSystem(s *state) {
	size, ok := s.num("size_in_gb")
	if !ok || size == 0 {
		s.partial("size_in_gb is unknown until apply; not priced")
		return
	}
	if p := s.find(catalog.Query{SKUPrefix: "/storage/file/filesystem/", Region: s.region()}); p != nil {
		s.add("File Storage", p, size, "GB")
	}
}

// ---- IPs and network ----

func instanceIP(s *state) {
	prefix, label := "/network/ipam/ipv4/", "Flexible IPv4"
	if strings.Contains(s.str("type"), "ipv6") {
		prefix, label = "/network/ipam/ipv6/", "Flexible IPv6"
	}
	if p := s.find(catalog.Query{SKUPrefix: prefix, Zone: s.zone()}); p != nil {
		s.add(label, p, 1, "IP")
	}
}

func flexibleIP(s *state) {
	prefix, label := "/network/flexip/ip/", "Elastic Metal flexible IPv4"
	if s.boolean("is_ipv6") {
		prefix, label = "/network/flexip/ipv6/", "Elastic Metal flexible IPv6"
	}
	if p := s.find(catalog.Query{SKUPrefix: prefix, Zone: s.zone()}); p != nil {
		s.add(label, p, 1, "IP")
	}
}

func loadBalancer(s *state) {
	t := s.str("type")
	if t == "" {
		s.missing(fmt.Errorf("load balancer type is unknown until apply"))
		return
	}
	name := catalog.NormalizeType(t)
	if p := s.find(catalog.Query{Product: name, SKUPrefix: "/network/loadbalancer/", Zone: s.zone()}); p != nil {
		s.add("Load Balancer "+name, p, 1, "node")
	}
	ids, _ := s.attrs["ip_ids"].([]any)
	if s.str("ip_id") == "" && len(ids) == 0 && !s.isUnknown("ip_id") && !s.isUnknown("ip_ids") && !s.boolean("assign_flexible_ip") {
		s.note("if no IP is attached, Scaleway creates a Load Balancer IP that is billed (not counted here)")
	}
	if s.boolean("assign_flexible_ip") {
		if p := s.find(catalog.Query{SKUPrefix: "/network/loadbalancer/ip/", Zone: s.zone()}); p != nil {
			s.add("Load Balancer IP (assign_flexible_ip)", p, 1, "IP")
		}
	}
}

func loadBalancerIP(s *state) {
	if s.boolean("is_ipv6") {
		s.cost.Status = StatusFree
		s.note("IPv6 Load Balancer IPs are not billed")
		return
	}
	if p := s.find(catalog.Query{SKUPrefix: "/network/loadbalancer/ip/", Zone: s.zone()}); p != nil {
		s.add("Load Balancer IPv4", p, 1, "IP")
	}
}

func publicGateway(s *state) {
	t := s.str("type")
	if t == "" {
		t = "VPC-GW-S"
		s.note("type is not set; assumed VPC-GW-S")
	}
	size := strings.TrimPrefix(catalog.NormalizeType(t), "VPC-GW-")
	if p := s.find(catalog.Query{Product: "VPC Public Gateway " + size, Zone: s.zone()}); p != nil {
		s.add("Public Gateway "+catalog.NormalizeType(t), p, 1, "gateway")
	}
	s.note("traffic through the gateway is not counted")
}

func publicGatewayIP(s *state) {
	if p := s.find(catalog.Query{SKUPrefix: "/network/vpc/public-gateway/ip/", Zone: s.zone()}); p != nil {
		s.add("Public Gateway IP", p, 1, "IP")
	}
}

func vpcPrivateNetwork(s *state) {
	// Private Networks are free in the catalog ("VPC - Region", 0 EUR).
	s.cost.Status = StatusFree
}

// ---- Kubernetes ----

func k8sCluster(s *state) {
	t := strings.ToLower(s.str("type"))
	if t == "" {
		t = "kapsule"
	}
	var name string
	switch {
	case t == "kapsule":
		name = "Kapsule Mutualized"
	case strings.HasPrefix(t, "kapsule-dedicated-"):
		name = "Kapsule Dedicated-" + strings.TrimPrefix(t, "kapsule-dedicated-")
	case t == "multicloud":
		name = "Kosmos Mutualized"
	case strings.HasPrefix(t, "multicloud-dedicated-"):
		name = "Kosmos Dedicated-" + strings.TrimPrefix(t, "multicloud-dedicated-")
	default:
		s.missing(fmt.Errorf("unknown cluster type %q", t))
		return
	}
	if p := s.find(catalog.Query{Product: name, Region: s.region()}); p != nil {
		if p.UnitPrice() == 0 {
			s.note("%s control plane is free; nodes are priced on their pools", name)
			return
		}
		s.add("Control plane "+name, p, 1, "cluster")
	}
}

func k8sPool(s *state) {
	nodeType := s.str("node_type")
	if nodeType == "" {
		s.missing(fmt.Errorf("node_type is unknown until apply"))
		return
	}
	zone := s.str("zone")
	if zone == "" {
		zone = s.region() + "-1"
	}
	size, ok := s.num("size")
	if !ok {
		s.partial("size is unknown until apply; nodes not priced")
		return
	}
	minSize, _ := s.num("min_size")
	maxSize, _ := s.num("max_size")
	if s.boolean("autoscaling") {
		s.note("autoscaling between %g and %g nodes; priced at the current size %g", minSize, maxSize, size)
	}
	p, err := s.e.Catalog.FindInstance(nodeType, zone)
	if err != nil {
		s.missing(err)
		return
	}
	if size > 0 {
		s.add(fmt.Sprintf("Node %s", catalog.NormalizeType(nodeType)), p, size, "node")
	}
	if s.boolean("autoscaling") && maxSize > size {
		s.note("at max_size (%g nodes) the node cost is %.2f/month", maxSize, p.UnitPrice()*maxSize*s.e.HoursPerMonth)
	}

	vt := s.str("root_volume_type")
	vsize, hasSize := s.num("root_volume_size_in_gb")
	switch {
	case size == 0:
	case vt == "" || !hasSize || vsize == 0:
		s.partial("node root volumes not priced: root_volume_type and root_volume_size_in_gb are set by Kapsule at apply time")
	default:
		s.volume("Node root volume", vt, vsize*size, 0, zone)
	}
}

// ---- Managed databases ----

// rdbNodeKey turns "DB-PRO2-XXS" into the SKU segment "db-pro2-xxs".
func rdbNodeKeys(nodeType string) []string {
	k := strings.ToLower(strings.ReplaceAll(nodeType, "_", "-"))
	keys := []string{k}
	if strings.HasPrefix(k, "db-rdb-") {
		keys = append(keys, strings.TrimPrefix(k, "db-"))
	} else if strings.HasPrefix(k, "rdb-") {
		keys = append(keys, "db-"+k)
	}
	return keys
}

func (s *state) findRDB(kind, nodeType, zone, region string) *catalog.Product {
	var lastErr error
	for _, k := range rdbNodeKeys(nodeType) {
		q := catalog.Query{SKUPrefix: "/storage/rdb/" + kind + "/" + k + "/", Zone: zone, Region: region}
		p, err := s.e.Catalog.Find(q)
		if err == nil {
			return p
		}
		lastErr = err
	}
	s.missing(lastErr)
	return nil
}

func rdbInstance(s *state) {
	nodeType := s.str("node_type")
	if nodeType == "" {
		s.missing(fmt.Errorf("node_type is unknown until apply"))
		return
	}
	region := s.region()
	zone := region + "-1"
	nodes := 1.0
	if s.boolean("is_ha_cluster") {
		nodes = 2
		s.note("HA cluster: priced as 2 nodes and 2 storage volumes")
	}
	name := catalog.NormalizeType(nodeType)
	if p := s.findRDB("node", nodeType, zone, ""); p != nil {
		s.add("Database node "+name, p, nodes, "node")
	}
	if p := s.findRDB("instance", nodeType, "", region); p != nil {
		s.add("Database management "+name, p, 1, "instance")
	}
	s.rdbStorage(nodes, zone)
	if !s.boolean("disable_backup") {
		s.note("automatic backups are billed per GB stored (not counted)")
	}
}

func (s *state) rdbStorage(nodes float64, zone string) {
	vt := strings.ToLower(s.str("volume_type"))
	size, ok := s.num("volume_size_in_gb")
	if vt == "" {
		vt = "lssd"
	}
	if !ok || size == 0 {
		if vt == "lssd" {
			s.note("local SSD storage size depends on the node type; storage not priced")
		} else {
			s.partial("volume_size_in_gb is unknown until apply; storage not priced")
		}
		return
	}
	product := map[string]string{
		"lssd":    "Database Storage LSSD",
		"bssd":    "Database Storage BSSD",
		"sbs_5k":  "Database Storage SBS 5K",
		"sbs_15k": "Database Storage SBS 15K",
	}[vt]
	if product == "" {
		s.missing(fmt.Errorf("unknown database volume_type %q", vt))
		return
	}
	if p := s.find(catalog.Query{Product: product, SKUPrefix: "/storage/rdb/", Zone: zone}); p != nil {
		s.add(product, p, size*nodes, "GB")
	}
}

func rdbReadReplica(s *state) {
	inst := s.lookupRef("instance_id", "scaleway_rdb_instance")
	nodeType, _ := inst["node_type"].(string)
	if nodeType == "" {
		s.missing(fmt.Errorf("cannot find the node type of the source database (instance_id is not a scaleway_rdb_instance in this plan)"))
		return
	}
	region := s.region()
	if r, _ := inst["region"].(string); r != "" {
		region = r
	}
	zone := region + "-1"
	name := catalog.NormalizeType(nodeType)
	if p := s.findRDB("node", nodeType, zone, ""); p != nil {
		s.add("Read replica node "+name, p, 1, "node")
	}
	if p := s.findRDB("maz-read-replica", nodeType, "", region); p != nil {
		s.add("Read replica management "+name, p, 1, "replica")
	}
	if vt, _ := inst["volume_type"].(string); vt != "" {
		if size, _ := inst["volume_size_in_gb"].(float64); size > 0 {
			saved := s.attrs
			s.attrs = map[string]any{"volume_type": vt, "volume_size_in_gb": size}
			s.rdbStorage(1, zone)
			s.attrs = saved
		}
	}
}

func redisCluster(s *state) {
	nodeType := s.str("node_type")
	if nodeType == "" {
		s.missing(fmt.Errorf("node_type is unknown until apply"))
		return
	}
	name := catalog.NormalizeType(nodeType)
	n, ok := s.num("cluster_size")
	if !ok || n < 1 {
		n = 1
	}
	zone := s.zone()
	if p := s.find(catalog.Query{SKUPrefix: "/storage/redis/main-node/" + name + "/", Zone: zone}); p != nil {
		s.add("Redis main node "+name, p, 1, "node")
	}
	if n > 1 {
		if p := s.find(catalog.Query{SKUPrefix: "/storage/redis/additional-node/" + name + "/", Zone: zone}); p != nil {
			s.add("Redis additional node "+name, p, n-1, "node")
		}
	}
}

func mongodbInstance(s *state) {
	nodeType := s.str("node_type")
	if nodeType == "" {
		s.missing(fmt.Errorf("node_type is unknown until apply"))
		return
	}
	key := strings.ToLower(strings.ReplaceAll(nodeType, "_", "-"))
	if !strings.HasPrefix(key, "mgdb-") {
		key = "mgdb-" + key
	}
	n, ok := s.num("node_number")
	if !ok || n < 1 {
		n = 1
	}
	region := s.region()
	zone := region + "-1"
	name := catalog.NormalizeType(nodeType)
	if p := s.find(catalog.Query{SKUPrefix: "/storage/mgdb/node/" + key + "/", Zone: zone}); p != nil {
		s.add("MongoDB node "+name, p, n, "node")
	}
	if p := s.find(catalog.Query{SKUPrefix: "/storage/mgdb/instance/" + key + "/", Region: region}); p != nil {
		s.add("MongoDB management "+name, p, 1, "instance")
	}
	size, ok := s.num("volume_size_in_gb")
	if !ok || size == 0 {
		s.partial("volume_size_in_gb is unknown until apply; storage not priced")
		return
	}
	product := "Database MongoDB® Storage SBS 5K"
	if strings.Contains(strings.ToLower(s.str("volume_type")), "15k") {
		product = "Database MongoDB® Storage SBS 15K"
	}
	if p := s.find(catalog.Query{Product: product, Zone: zone}); p != nil {
		s.add(product, p, size*n, "GB")
	}
}

// ---- Serverless ----

func serverlessContainer(s *state) {
	minScale, _ := s.num("min_scale")
	cpu, _ := s.num("cpu_limit")    // mvCPU
	mem, _ := s.num("memory_limit") // MB
	if minScale < 1 {
		s.cost.Status = StatusUsageBased
		s.note("min_scale is 0: billed per vCPU-second and GB-second of use")
		return
	}
	if cpu == 0 || mem == 0 {
		s.partial("cpu_limit or memory_limit is unknown until apply; not priced")
		return
	}
	region := s.region()
	if p := s.find(catalog.Query{Product: "Serverless Containers - CPU", Region: region}); p != nil {
		s.addPerSecond(fmt.Sprintf("Always-on vCPU (%g × %g mvCPU)", minScale, cpu), p, minScale*cpu/1000, "vCPU")
	}
	if p := s.find(catalog.Query{Product: "Serverless Containers - Memory", Region: region}); p != nil {
		s.addPerSecond(fmt.Sprintf("Always-on memory (%g × %g MB)", minScale, mem), p, minScale*mem/1024, "GB")
	}
	s.note("min_scale %g instances priced as always on; traffic above that is billed on use; the free tier is not deducted", minScale)
}

func serverlessFunction(s *state) {
	minScale, _ := s.num("min_scale")
	mem, _ := s.num("memory_limit")
	if minScale < 1 {
		s.cost.Status = StatusUsageBased
		s.note("min_scale is 0: billed per request and GB-second of use")
		return
	}
	if mem == 0 {
		s.partial("memory_limit is unknown until apply; not priced")
		return
	}
	if p := s.find(catalog.Query{Product: "Serverless Function - Provision", Region: s.region()}); p != nil {
		s.addPerSecond(fmt.Sprintf("Provisioned memory (%g × %g MB)", minScale, mem), p, minScale*mem/1024, "GB")
	}
	s.note("requests and run time are billed on use (not counted)")
}

// ---- Other services ----

func baremetalServer(s *state) {
	offer := s.str("offer")
	if offer == "" {
		offer = s.str("offer_name")
	}
	if offer == "" {
		s.missing(fmt.Errorf("offer is unknown until apply"))
		return
	}
	p, err := s.e.Catalog.FindElasticMetal(offer, s.zone(), "")
	if err != nil {
		s.missing(err)
		return
	}
	s.add("Elastic Metal "+p.Product+" ("+p.Unit()+"ly)", p, 1, "server")
	s.note("setup fees and options are not counted")
}

func keyManagerKey(s *state) {
	name := "Key Manager - Version Storage"
	if strings.EqualFold(s.str("protection_level"), "hsm") {
		name = "Key Manager - Version Storage HSM"
	}
	if p := s.find(catalog.Query{Product: name, Region: s.region()}); p != nil {
		s.add("Key version storage", p, 1, "version")
	}
	s.note("each rotation adds a billed key version; key operations are billed per request")
}

func secretVersion(s *state) {
	if p := s.find(catalog.Query{Product: "Secret Manager Version", Region: s.region()}); p != nil {
		s.add("Secret version", p, 1, "version")
	}
	s.note("secret access requests are billed on use")
}

func edgeServicesPlan(s *state) {
	name := strings.ToLower(s.str("name"))
	if name == "" {
		name = "starter"
	}
	if p := s.find(catalog.Query{SKUPrefix: "/network/edge-services/plan/" + name}); p != nil {
		s.add("Edge Services plan "+name, p, 1, "plan")
	}
}
