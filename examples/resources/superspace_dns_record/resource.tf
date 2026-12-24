resource "superspace_dns_record" "www" {
  zone  = "example.com"
  name  = "www"
  type  = "A"
  value = "192.0.2.1"
}

# A name with two addresses is two resources.
resource "superspace_dns_record" "www_second" {
  zone  = "example.com"
  name  = "www"
  type  = "A"
  value = "192.0.2.2"
}

# "@" is the zone's root.
resource "superspace_dns_record" "mail" {
  zone     = "example.com"
  name     = "@"
  type     = "MX"
  value    = "mail.example.org"
  priority = 10
  ttl      = 3600
}

# fqdn is a record's full name, for a record that points at it.
resource "superspace_dns_record" "shop" {
  zone  = "example.com"
  name  = "shop"
  type  = "CNAME"
  value = superspace_dns_record.www.fqdn
}
