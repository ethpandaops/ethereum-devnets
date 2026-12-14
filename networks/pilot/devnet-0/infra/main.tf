# pilot-devnet-0's infrastructure. An admin applies it with
# `devnetctl infra apply networks/pilot/devnet-0/network.yaml`, which renders
# config/hosts.yaml first and writes config/infra.json after.
#
# Anything only this network needs goes in another .tf file next to this one.
# The pilot uses the module from this checkout; later networks pin a release,
# such as ?ref=infra-v1, so module changes never reach a running network
# unless someone bumps its ref.

terraform {
  required_version = "~> 1.13.0"
  required_providers {
    digitalocean = { source = "digitalocean/digitalocean" }
    hcloud       = { source = "hetznercloud/hcloud" }
    cloudflare   = { source = "cloudflare/cloudflare" }
  }

  backend "s3" {
    bucket                      = "ethereum-devnets-state"
    key                         = "pilot-devnet-0/terraform.tfstate"
    region                      = "auto"
    endpoints                   = { s3 = "https://539bc53131934672bf85e7260ec0b218.r2.cloudflarestorage.com" }
    use_lockfile                = true
    use_path_style              = true
    skip_credentials_validation = true
    skip_region_validation      = true
    skip_requesting_account_id  = true
    skip_metadata_api_check     = true
    skip_s3_checksum            = true
  }

  # The state holds every node's age seed and the nodes' bucket token.
  encryption {
    key_provider "pbkdf2" "admins" {
      passphrase = var.state_passphrase
    }
    method "aes_gcm" "admins" {
      keys = key_provider.pbkdf2.admins
    }
    state {
      method   = method.aes_gcm.admins
      enforced = true
    }
    plan {
      method   = method.aes_gcm.admins
      enforced = true
    }
  }
}

variable "state_passphrase" {
  type      = string
  sensitive = true
}

variable "nodes_r2_access_key_id" {
  type      = string
  sensitive = true
}

variable "nodes_r2_secret_access_key" {
  type      = string
  sensitive = true
}

# Tokens come from the environment: DIGITALOCEAN_TOKEN, HCLOUD_TOKEN,
# CLOUDFLARE_API_TOKEN.
provider "digitalocean" {
  http_retry_max = 20
}
provider "hcloud" {}
provider "cloudflare" {}

module "network" {
  source = "../../../../infra/modules/network"

  network                    = "pilot-devnet-0"
  hosts                      = yamldecode(file("${path.module}/../config/hosts.yaml")).hosts
  nodes_r2_access_key_id     = var.nodes_r2_access_key_id
  nodes_r2_secret_access_key = var.nodes_r2_secret_access_key
}

output "schema" {
  value = module.network.schema
}

output "hosts" {
  value = module.network.hosts
}

output "age_seeds" {
  value     = module.network.age_seeds
  sensitive = true
}
