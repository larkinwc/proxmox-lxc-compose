package oci

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// ResolveEngine selects the configured OCI engine on PATH, preferring Docker
// in auto mode. Resolve once per operation so export and cleanup use the same
// image store; never switch engines on command failure.
func ResolveEngine() (string, error) {
	engine := os.Getenv("LXC_COMPOSE_OCI_ENGINE")
	switch engine {
	case "", "auto":
		for _, name := range []string{"docker", "podman"} {
			if _, err := exec.LookPath(name); err == nil {
				return name, nil
			}
		}
		return "", fmt.Errorf("no OCI engine found in PATH; install Docker or Podman")
	case "docker", "podman":
		if _, err := exec.LookPath(engine); err != nil {
			return "", fmt.Errorf("LXC_COMPOSE_OCI_ENGINE=%s: %w", engine, err)
		}
		return engine, nil
	default:
		return "", fmt.Errorf("invalid LXC_COMPOSE_OCI_ENGINE %q; choose auto, docker or podman", engine)
	}
}

// Podman can prompt for a registry or reject short names when non-interactive.
// Keep the Docker Hub meaning of existing Compose files on either engine.
func podmanImage(image string) string {
	first, _, hasPath := strings.Cut(image, "/")
	if !hasPath {
		return "docker.io/library/" + image
	}
	if first == "localhost" || strings.ContainsAny(first, ".:") {
		return image
	}
	return "docker.io/" + image
}
