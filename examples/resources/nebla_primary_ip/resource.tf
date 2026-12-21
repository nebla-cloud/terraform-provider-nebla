resource "nebla_primary_ip" "example" {
  name     = "web-ip"
  type     = "ipv4"
  location = "home"
}

# The address stays the same when this server is replaced.
resource "nebla_server" "example" {
  name               = "web-1"
  server_type        = "small"
  image              = "debian-13"
  location           = "home"
  ipv4_primary_ip_id = nebla_primary_ip.example.id
}
