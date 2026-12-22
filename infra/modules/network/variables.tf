variable "network" {
  type        = string
  description = "Network name, such as pilot-devnet-1."
}

variable "hosts" {
  type        = any
  description = "The hosts list of config/hosts.yaml, written by devnetctl render."
}

variable "nodes_r2_access_key_id" {
  type        = string
  sensitive   = true
  description = "ethereum-devnets-networks-nodes token: read-only on the networks bucket. Goes into every node's user data."
}

variable "nodes_r2_secret_access_key" {
  type      = string
  sensitive = true
}

variable "r2_endpoint" {
  type    = string
  default = "https://539bc53131934672bf85e7260ec0b218.r2.cloudflarestorage.com"
}

variable "applier" {
  type = map(object({
    url    = string
    sha256 = string
  }))
  default     = {}
  description = "The applier each node downloads, by architecture (amd64, arm64), as the deploy workflow prints it. A node whose architecture is missing boots and keeps retrying the bootstrap."
  validation {
    condition     = alltrue([for a in values(var.applier) : can(regex("^[0-9a-f]{64}$", a.sha256))])
    error_message = "applier sha256 values must be lowercase hex SHA-256."
  }
}

variable "signing_public_key" {
  type        = string
  default     = ""
  description = "Public key nodes pin to verify signed pointers and manifests."
}

variable "dns_zone" {
  type    = string
  default = "ethpandaops.io"
}

variable "tunnel_cname" {
  type        = string
  default     = "8961040b-7d4d-448d-8bae-67a2db47065a.cfargotunnel.com"
  description = "Cloudflare tunnel to the general-ams3-production cluster that serves <network> and *.<network>."
}

variable "digitalocean_project" {
  type    = string
  default = "ethereum-devnets"
}

variable "digitalocean_ssh_key" {
  type    = string
  default = "shared-devops-eth2"
}

variable "hcloud_ssh_key_fingerprint" {
  type    = string
  default = "d6:76:2d:9c:5b:33:80:ff:0f:09:a2:10:9b:58:7e:dc"
}

# Sizes for hosts that set none. Bootnodes run only bootnodoor.
variable "default_sizes" {
  type = map(map(string))
  default = {
    digitalocean = {
      bootnode        = "s-2vcpu-4gb"
      fullnode_amd64  = "s-8vcpu-16gb"
      supernode_amd64 = "s-8vcpu-32gb-640gb-intel"
    }
    hetzner = {
      bootnode        = "cpx22"
      fullnode_amd64  = "cpx42"
      supernode_amd64 = "cpx62"
      fullnode_arm64  = "cax31"
      supernode_arm64 = "cax41"
    }
  }
}
