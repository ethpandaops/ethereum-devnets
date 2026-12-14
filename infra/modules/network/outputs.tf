# devnetctl infra reads these and writes config/infra.json. Bump schema when
# their shape changes, so devnetctl refuses an output it doesn't understand.
output "schema" {
  value = 1
}

output "hosts" {
  value = { for k, ip in local.ips : k => { ipv4 = ip.ipv4, ipv6 = ip.ipv6 } }
}

output "age_seeds" {
  value     = { for k, s in random_bytes.age_seed : k => s.hex }
  sensitive = true
}
