data "nebla_server_types" "all" {}

output "server_types" {
  value = data.nebla_server_types.all.server_types[*].name
}
