data "superspace_dns_zone" "example" {
  name = "example.com"
}

output "example_nameservers" {
  value = data.superspace_dns_zone.example.nameservers
}
