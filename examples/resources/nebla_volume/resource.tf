resource "nebla_volume" "example" {
  name      = "data"
  size      = 50
  server_id = nebla_server.example.id
}
