# Terraform provider for Nebla

Manage the servers, volumes, networks, firewalls and addresses of a [Nebla](https://nebla.dev) project with Terraform or
OpenTofu.

```hcl
terraform {
  required_providers {
    nebla = {
      source = "nebla-cloud/nebla"
    }
  }
}

provider "nebla" {
  endpoint = "https://panel.example.com" # or NEBLA_ENDPOINT
  # token comes from NEBLA_TOKEN
}

resource "nebla_server" "web" {
  name        = "web-1"
  server_type = "small"
  image       = "debian-13"
  location    = "home"
}
```

Create the token in your project's settings, with read and write access. The [docs](docs/index.md) list every resource
and data source, with examples.

## Development

You need Go 1.27, Docker, and `tofu` or `terraform`.

```sh
go test ./...        # unit tests
./acctest/run.sh     # real tofu runs against the real panel code with a fake Proxmox
./acctest/run.sh 1 TestVolumes
./docs.sh            # regenerate docs/ after a schema or example change
```

`acctest/` is its own module, pinned to a commit of the panel. To test against another one, run
`go get github.com/nebla-cloud/nebla@<commit>` in that folder.

The tests behind the `e2e` tag create and delete real VMs. Run them only against a disposable or nested Proxmox VE, with
the `E2E_*` settings from the panel's README and root SSH to that host:

```sh
cd acctest && go test -tags e2e -run TestReal -v -timeout 55m .
```

To try a local build, run `go build` and point Terraform at it in `~/.terraformrc` (`~/.tofurc` for OpenTofu):

```hcl
provider_installation {
  dev_overrides { "nebla-cloud/nebla" = "/path/to/terraform-provider-nebla" }
  direct {}
}
```

## License

Apache-2.0. The tests in `acctest/` use the panel's code and are AGPL-3.0; they are not part of the provider.
