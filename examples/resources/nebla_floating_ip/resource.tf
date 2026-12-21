resource "nebla_floating_ip" "example" {
  name      = "vip"
  type      = "ipv4"
  server_id = nebla_server.example.id
}
