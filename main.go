package main

import (
	"context"
	"flag"
	"log"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"

	"terraform-provider-cohesity/internal/provider"
)

var version = "dev"

func main() {
	var debug bool
	flag.BoolVar(&debug, "debug", false, "run with support for debuggers")
	flag.Parse()

	err := providerserver.Serve(context.Background(), provider.New(version), providerserver.ServeOpts{
		// Local/internal address; used for dev_overrides (see README.md).
		Address: "registry.terraform.io/local/cohesity",
		Debug:   debug,
	})
	if err != nil {
		log.Fatal(err)
	}
}
