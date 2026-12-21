data "nebla_locations" "all" {}

output "locations" {
  value = data.nebla_locations.all.locations[*].name
}
