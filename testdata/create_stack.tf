terraform {
  required_providers {
    scaleway = { source = "scaleway/scaleway" }
  }
}
provider "scaleway" {
  zone   = "fr-par-1"
  region = "fr-par"
}

resource "scaleway_vpc_private_network" "pn" { name = "pn" }

resource "scaleway_instance_ip" "web" {}

resource "scaleway_instance_server" "web" {
  count = 2
  type  = "PRO2-S"
  image = "ubuntu_jammy"
  root_volume {
    size_in_gb  = 40
    volume_type = "sbs_volume"
    sbs_iops    = 5000
  }
}

resource "scaleway_block_volume" "data" {
  iops       = 15000
  size_in_gb = 100
}

resource "scaleway_k8s_cluster" "k8s" {
  name    = "k8s"
  type    = "kapsule-dedicated-4"
  version = "1.31.2"
  cni     = "cilium"
  private_network_id          = scaleway_vpc_private_network.pn.id
  delete_additional_resources = true
}

resource "scaleway_k8s_pool" "default" {
  cluster_id  = scaleway_k8s_cluster.k8s.id
  name        = "default"
  node_type   = "PRO2-XS"
  size        = 3
  autoscaling = true
  min_size    = 3
  max_size    = 6
}

resource "scaleway_rdb_instance" "db" {
  name           = "db"
  node_type      = "DB-PRO2-XXS"
  engine         = "PostgreSQL-16"
  is_ha_cluster  = true
  volume_type    = "sbs_5k"
  volume_size_in_gb = 50
  user_name      = "admin"
  password       = "Placeholder-N0t-A-Secret!"
}

resource "scaleway_rdb_read_replica" "replica" {
  instance_id = scaleway_rdb_instance.db.id
}

resource "scaleway_redis_cluster" "cache" {
  name      = "cache"
  version   = "7.2.5"
  node_type = "RED1-MICRO"
  cluster_size = 1
  user_name = "admin"
  password  = "Placeholder-N0t-A-Secret!"
}

resource "scaleway_lb_ip" "lb" {}
resource "scaleway_lb" "lb" {
  ip_ids = [scaleway_lb_ip.lb.id]
  type   = "LB-S"
}

resource "scaleway_vpc_public_gateway_ip" "gw" {}
resource "scaleway_vpc_public_gateway" "gw" {
  type  = "VPC-GW-S"
  ip_id = scaleway_vpc_public_gateway_ip.gw.id
}

resource "scaleway_object_bucket" "assets" { name = "assets-test-bucket-xyz" }

resource "scaleway_container_namespace" "ns" {}
resource "scaleway_container" "api" {
  namespace_id = scaleway_container_namespace.ns.id
  image = "rg.fr-par.scw.cloud/x/api:latest"
  cpu_limit    = 1000
  memory_limit = 2048
  min_scale    = 1
  max_scale    = 3
}

resource "scaleway_mongodb_instance" "mongo" {
  name = "mongo"
  version = "7.0"
  node_type = "MGDB-PLAY2-NANO"
  node_number = 1
  user_name = "admin"
  password = "Placeholder-N0t-A-Secret!"
  volume_size_in_gb = 5
}

