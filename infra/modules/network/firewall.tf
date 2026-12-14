# Inbound ports, as in template-devnets' firewall.tf. Outbound is open.
locals {
  inbound_rules = [
    { protocol = "tcp", port = "22", description = "SSH" },
    { protocol = "icmp", port = null, description = "ICMP" },
    { protocol = "tcp", port = "80", description = "HTTP" },
    { protocol = "tcp", port = "443", description = "HTTPS" },
    { protocol = "tcp", port = "9000-9002", description = "consensus p2p" },
    { protocol = "udp", port = "9000-9002", description = "consensus p2p" },
    { protocol = "udp", port = "13000", description = "prysm QUIC" },
    { protocol = "tcp", port = "30303", description = "execution p2p" },
    { protocol = "udp", port = "30303", description = "execution p2p" },
    { protocol = "tcp", port = "42069", description = "erigon torrent" },
    { protocol = "udp", port = "42069", description = "erigon torrent" },
    { protocol = "tcp", port = "8961", description = "engine rpc-snooper" },
  ]
  bootnode_inbound_rules = [
    { protocol = "tcp", port = "53", description = "DNS for srv.<network>" },
    { protocol = "udp", port = "53", description = "DNS for srv.<network>" },
    { protocol = "tcp", port = "9010", description = "bootnodoor" },
    { protocol = "udp", port = "9010", description = "bootnodoor" },
  ]
}
