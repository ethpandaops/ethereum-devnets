data "hcloud_ssh_key" "main" {
  count       = length(local.hetzner) > 0 ? 1 : 0
  fingerprint = var.hcloud_ssh_key_fingerprint
}

resource "hcloud_server" "main" {
  for_each    = local.hetzner
  name        = "${var.network}-${each.key}"
  location    = each.value.region
  server_type = each.value.size
  image       = "debian-13"
  ssh_keys    = [data.hcloud_ssh_key.main[0].id]
  user_data   = local.user_data[each.key]
  labels = merge(
    { "ethereum-devnets" = "true", network = var.network, group = each.value.group },
    each.value.bootnode ? { role = "bootnode" } : {},
  )
  public_net {
    ipv4_enabled = true
    ipv6_enabled = true
  }

  # As on DigitalOcean: user data seeds the first boot only.
  lifecycle {
    ignore_changes = [user_data, image, ssh_keys]
  }
}

resource "hcloud_firewall" "nodes" {
  count = length(local.hetzner) > 0 ? 1 : 0
  name  = "${var.network}-nodes"
  labels = {
    "ethereum-devnets" = "true"
    network            = var.network
  }
  apply_to {
    label_selector = "network=${var.network}"
  }
  dynamic "rule" {
    for_each = local.inbound_rules
    content {
      direction   = "in"
      protocol    = rule.value.protocol
      port        = rule.value.port
      source_ips  = ["0.0.0.0/0", "::/0"]
      description = rule.value.description
    }
  }
}

resource "hcloud_firewall" "bootnodes" {
  count = length({ for k, h in local.hetzner : k => h if h.bootnode }) > 0 ? 1 : 0
  name  = "${var.network}-bootnodes"
  labels = {
    "ethereum-devnets" = "true"
    network            = var.network
  }
  apply_to {
    label_selector = "network=${var.network},role=bootnode"
  }
  dynamic "rule" {
    for_each = local.bootnode_inbound_rules
    content {
      direction   = "in"
      protocol    = rule.value.protocol
      port        = rule.value.port
      source_ips  = ["0.0.0.0/0", "::/0"]
      description = rule.value.description
    }
  }
}
