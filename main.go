// Copyright (C) 2026 The Nebla contributors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"flag"
	"log"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"

	"github.com/nebla-cloud/terraform-provider-nebla/provider"
)

var version = "dev"

func main() {
	debug := flag.Bool("debug", false, "run with support for debuggers")
	flag.Parse()
	err := providerserver.Serve(context.Background(), provider.New(version), providerserver.ServeOpts{
		Address: "registry.terraform.io/nebla-cloud/nebla",
		Debug:   *debug,
	})
	if err != nil {
		log.Fatal(err)
	}
}
