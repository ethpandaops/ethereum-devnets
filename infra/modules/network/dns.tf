# The same records as template-devnets' cloudflare.tf.
data "cloudflare_zone" "main" {
  name = var.dns_zone
}

locals {
  bootnodes = { for k, h in local.hosts : k => local.ips[k] if h.bootnode }
}

resource "cloudflare_record" "bootnode_v4" {
  for_each = local.bootnodes
  zone_id  = data.cloudflare_zone.main.id
  name     = "${each.key}.${var.network}"
  type     = "A"
  content  = each.value.ipv4
  ttl      = 120
}

resource "cloudflare_record" "bootnode_v6" {
  for_each = local.bootnodes
  zone_id  = data.cloudflare_zone.main.id
  name     = "${each.key}.${var.network}"
  type     = "AAAA"
  content  = each.value.ipv6
  ttl      = 120
}

# The dns_server role on the bootnodes serves every name below srv.<network>.
resource "cloudflare_record" "srv_ns" {
  for_each = local.bootnodes
  zone_id  = data.cloudflare_zone.main.id
  name     = "srv.${var.network}"
  type     = "NS"
  content  = "${each.key}.${var.network}.${var.dns_zone}"
  ttl      = 120
}

# <network> and *.<network>, proxied to general-ams3-production.
resource "cloudflare_record" "public" {
  for_each = toset([var.network, "*.${var.network}"])
  zone_id  = data.cloudflare_zone.main.id
  name     = "${each.key}.${var.dns_zone}"
  type     = "CNAME"
  content  = var.tunnel_cname
  proxied  = true
}

# Universal SSL covers only one level below the zone.
resource "cloudflare_certificate_pack" "public" {
  zone_id                = data.cloudflare_zone.main.id
  type                   = "advanced"
  hosts                  = ["*.${var.network}.${var.dns_zone}"]
  validation_method      = "txt"
  validity_days          = 90
  certificate_authority  = "lets_encrypt"
  cloudflare_branding    = false
  wait_for_active_status = true
}
