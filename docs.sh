#!/bin/sh
# Regenerates docs/ from the schemas and examples. Needs tofu or terraform.
set -e
cd "$(dirname "$0")"
tf=$(command -v tofu || command -v terraform)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
go build -o "$tmp/terraform-provider-nebla" .
printf 'provider_installation {\n  dev_overrides { "nebla-cloud/nebla" = "%s" }\n  direct {}\n}\n' "$tmp" >"$tmp/rc"
cp examples/provider/provider.tf "$tmp/main.tf"
(cd "$tmp" && TF_CLI_CONFIG_FILE="$tmp/rc" "$tf" providers schema -json) |
  sed 's#registry.[a-z]*.[a-z]*/nebla-cloud/nebla#registry.terraform.io/hashicorp/nebla#g' >"$tmp/schema.json"
"$tf" fmt -recursive examples
go run github.com/hashicorp/terraform-plugin-docs/cmd/tfplugindocs@v0.25.0 generate \
  --provider-name nebla --providers-schema "$tmp/schema.json"
