resource "nebla_network" "example" {
  name     = "backend"
  location = "home"
  ip_range = "10.20.0.0/16"
}
