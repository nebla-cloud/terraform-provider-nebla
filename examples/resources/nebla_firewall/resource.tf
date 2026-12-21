resource "nebla_firewall" "example" {
  name = "web"

  rules = [
    {
      direction   = "in"
      protocol    = "tcp"
      port        = "443"
      source_ips  = ["0.0.0.0/0", "::/0"]
      description = "HTTPS"
    },
    {
      direction  = "in"
      protocol   = "tcp"
      port       = "22"
      source_ips = ["203.0.113.0/24"]
    },
  ]

  # Applies to every server with this label, now and later.
  label_selectors = ["role=web"]
}
