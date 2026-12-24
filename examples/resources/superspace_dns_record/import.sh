# By name and type, when the zone holds one such record; @ is the zone's root.
terraform import superspace_dns_record.mail example.com/@/MX

# By value as well, when the name holds more than one.
terraform import superspace_dns_record.www example.com/www/A/192.0.2.1

# By the record's ID.
terraform import superspace_dns_record.www example.com/xxxxxxxx-0000-4000-8000-xxxxxxxxxxxx
