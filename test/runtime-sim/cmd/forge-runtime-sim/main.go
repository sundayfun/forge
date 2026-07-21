package main

import (
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"

	"github.com/sundayfun/forge/test/runtime-sim/internal/sim"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	switch os.Args[1] {
	case "serve":
		serve(os.Args[2:])
	case "artifact-server":
		artifactServer(os.Args[2:])
	case "train":
		train(os.Args[2:])
	default:
		usage()
		os.Exit(2)
	}
}

func serve(args []string) {
	flags := flag.NewFlagSet("serve", flag.ExitOnError)
	mode := flags.String("mode", "predictive", "predictive or llm")
	model := flags.String("model", "forge/test-model", "model identifier")
	port := flags.Int("port", 8080, "HTTP port")
	_ = flags.Parse(args)
	server := &sim.Runtime{Mode: *mode, Model: *model}
	address := fmt.Sprintf(":%d", *port)
	log.Printf("starting %s inference simulator for %s on %s", *mode, *model, address)
	log.Fatal(http.ListenAndServe(address, server.Handler()))
}

func artifactServer(args []string) {
	flags := flag.NewFlagSet("artifact-server", flag.ExitOnError)
	root := flags.String("root", "/data", "artifact data directory")
	port := flags.Int("port", 8080, "HTTP port")
	_ = flags.Parse(args)
	address := fmt.Sprintf(":%d", *port)
	log.Printf("starting test artifact store at %s on %s", *root, address)
	log.Fatal(http.ListenAndServe(address, (&sim.ArtifactStore{Root: *root}).Handler()))
}

func train(args []string) {
	flags := flag.NewFlagSet("train", flag.ExitOnError)
	run := flags.String("run", "local-smoke", "training run name")
	artifactURL := flags.String("artifact-url", "", "artifact destination URL")
	_ = flags.Parse(args)
	if *artifactURL == "" {
		log.Fatal("--artifact-url is required")
	}
	if err := sim.PublishArtifact(*artifactURL, *run); err != nil {
		log.Fatal(err)
	}
	log.Printf("published training artifact for %s", *run)
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: forge-runtime-sim <serve|artifact-server|train> [flags]")
}
