# A copy of a server's boot disk
resource "nebla_snapshot" "example" {
  name      = "golden"
  server_id = nebla_server.example.id
}

# An image from a URL
resource "nebla_snapshot" "imported" {
  name      = "custom-debian"
  url       = "https://images.example.com/debian.qcow2"
  location  = "home"
  os_flavor = "debian"
}
