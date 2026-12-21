resource "nebla_server" "example" {
  name        = "web-1"
  server_type = "small"
  image       = "debian-13"
  location    = "home"
  ssh_keys    = [nebla_ssh_key.example.name]
  labels      = { role = "web" }

  firewall_ids = [nebla_firewall.example.id]
  networks     = [{ network_id = nebla_network.example.id }]
  backups      = { keep = 7 }

  user_data = <<-EOT
    #cloud-config
    packages:
      - nginx
  EOT
}
