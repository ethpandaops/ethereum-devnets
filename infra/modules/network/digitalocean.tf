data "digitalocean_project" "main" {
  count = length(local.digitalocean) > 0 ? 1 : 0
  name  = var.digitalocean_project
}

data "digitalocean_ssh_key" "main" {
  count = length(local.digitalocean) > 0 ? 1 : 0
  name  = var.digitalocean_ssh_key
}

# Firewalls attach by tag, so the tags exist before any Droplet or firewall.
resource "digitalocean_tag" "network" {
  count = length(local.digitalocean) > 0 ? 1 : 0
  name  = "network:${var.network}"
}

resource "digitalocean_tag" "bootnode" {
  count = length({ for k, h in local.digitalocean : k => h if h.bootnode }) > 0 ? 1 : 0
  name  = "bootnode:${var.network}"
}

resource "digitalocean_droplet" "main" {
  for_each   = local.digitalocean
  name       = "${var.network}-${each.key}"
  region     = each.value.region
  size       = each.value.size
  image      = "debian-13-x64"
  ipv6       = true
  monitoring = true
  ssh_keys   = [data.digitalocean_ssh_key.main[0].id]
  user_data  = local.user_data[each.key]
  tags = concat(
    ["ethereum-devnets", digitalocean_tag.network[0].name, "group:${each.value.group}"],
    each.value.bootnode ? [digitalocean_tag.bootnode[0].name] : [],
  )

  # User data only seeds the first boot; the applier takes over from there.
  # Changing it, or a newer image, must never replace a running node.
  lifecycle {
    ignore_changes = [user_data, image, ssh_keys]
  }
}

# DigitalOcean refuses to assign too many Droplets in one request: 203 failed
# with "request exceeds maximum allowed items".
locals {
  digitalocean_project_chunks = chunklist(keys(local.digitalocean), 50)
}

resource "digitalocean_project_resources" "main" {
  count     = length(local.digitalocean_project_chunks)
  project   = data.digitalocean_project.main[0].id
  resources = [for k in local.digitalocean_project_chunks[count.index] : digitalocean_droplet.main[k].urn]
}

resource "digitalocean_firewall" "nodes" {
  count = length(local.digitalocean) > 0 ? 1 : 0
  name  = "${var.network}-nodes"
  tags  = [digitalocean_tag.network[0].name]

  dynamic "inbound_rule" {
    for_each = local.inbound_rules
    content {
      protocol         = inbound_rule.value.protocol
      port_range       = inbound_rule.value.port
      source_addresses = ["0.0.0.0/0", "::/0"]
    }
  }
  dynamic "outbound_rule" {
    for_each = ["tcp", "udp", "icmp"]
    content {
      protocol              = outbound_rule.value
      port_range            = outbound_rule.value == "icmp" ? null : "1-65535"
      destination_addresses = ["0.0.0.0/0", "::/0"]
    }
  }
}

resource "digitalocean_firewall" "bootnodes" {
  count = length(digitalocean_tag.bootnode)
  name  = "${var.network}-bootnodes"
  tags  = [digitalocean_tag.bootnode[0].name]

  dynamic "inbound_rule" {
    for_each = local.bootnode_inbound_rules
    content {
      protocol         = inbound_rule.value.protocol
      port_range       = inbound_rule.value.port
      source_addresses = ["0.0.0.0/0", "::/0"]
    }
  }
}
