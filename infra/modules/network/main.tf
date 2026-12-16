locals {
  hosts = {
    for h in var.hosts : h.name => {
      group     = h.group
      cloud     = h.cloud
      region    = h.region
      arch      = h.arch
      bootnode  = try(h.bootnode, false)
      supernode = try(h.supernode, false)
      size = coalesce(try(h.size, null), var.default_sizes[h.cloud][
        try(h.bootnode, false) ? "bootnode" : "${try(h.supernode, false) ? "supernode" : "fullnode"}_${h.arch}"
      ])
    }
  }
  digitalocean = { for k, h in local.hosts : k => h if h.cloud == "digitalocean" }
  hetzner      = { for k, h in local.hosts : k => h if h.cloud == "hetzner" }

  ips = merge(
    { for k, d in digitalocean_droplet.main : k => { ipv4 = d.ipv4_address, ipv6 = d.ipv6_address } },
    { for k, s in hcloud_server.main : k => { ipv4 = s.ipv4_address, ipv6 = s.ipv6_address } },
  )
}

# Each node's age identity is this 32-byte seed. It lives only in the
# encrypted state and the node's user data; devnetctl derives the public key.
resource "random_bytes" "age_seed" {
  for_each = local.hosts
  length   = 32
}

locals {
  user_data = {
    for k, h in local.hosts : k => templatefile("${path.module}/user-data.yaml.tftpl", {
      network                    = var.network
      node                       = k
      age_seed                   = random_bytes.age_seed[k].hex
      r2_endpoint                = var.r2_endpoint
      nodes_r2_access_key_id     = var.nodes_r2_access_key_id
      nodes_r2_secret_access_key = var.nodes_r2_secret_access_key
      applier_url                = try(var.applier[h.arch].url, "")
      applier_sha256             = try(var.applier[h.arch].sha256, "")
      signing_public_key         = var.signing_public_key
      bootnode                   = h.bootnode
    })
  }
}
