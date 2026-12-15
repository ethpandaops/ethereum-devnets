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

  # From the deploy workflow's run summary.
  applier = {
    amd64 = { url = "https://devnets-data.ethpandaops.io/applier/8f6ad7d61f9199f8179ef1f4f24f3a0d50078d96aa4be2d6118decb67ecd2502/devnet-applier-linux-amd64", sha256 = "8f6ad7d61f9199f8179ef1f4f24f3a0d50078d96aa4be2d6118decb67ecd2502" }
    arm64 = { url = "https://devnets-data.ethpandaops.io/applier/e9d57fb842590d80aee54fa4f7d03996d67d632c965d9b860a237a5c09fd1fe8/devnet-applier-linux-arm64", sha256 = "e9d57fb842590d80aee54fa4f7d03996d67d632c965d9b860a237a5c09fd1fe8" }
  }
  # DEVNET_SIGNING_KEY in the deploy environment signs pointers and manifests.
  signing_public_key = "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"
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
