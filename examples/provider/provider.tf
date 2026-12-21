terraform {
  required_providers {
    nebla = {
      source = "nebla-cloud/nebla"
    }
  }
}

# The token can come from NEBLA_TOKEN instead, which keeps it out of your files.
provider "nebla" {
  endpoint = "https://panel.example.com"
}
