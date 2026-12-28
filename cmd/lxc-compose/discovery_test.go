package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestComposeDiscoveryNearestDirectoryAndFilePriority(t *testing.T) {
	parent := t.TempDir()
	child := filepath.Join(parent, "sub")
	if err := os.Mkdir(child, 0700); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"lxc-compose.yml", "sub/docker-compose.yml", "sub/docker-compose.yaml", "sub/compose.yml", "sub/compose.yaml", "sub/lxc-compose.yaml", "sub/lxc-compose.yml"} {
		want := filepath.Join(parent, file)
		if err := os.WriteFile(want, []byte(nginxCompose), 0600); err != nil {
			t.Fatal(err)
		}
		if got, err := discoverComposeFile(child); err != nil || got != want {
			t.Fatalf("got %q, %v; want %q", got, err, want)
		}
	}
}

func TestComposeEnvironmentAndExplicitSelection(t *testing.T) {
	_, cleanup := setupBackendTest(t)
	defer cleanup()
	configFile, projectName = "", ""
	file := writeComposeFile(t, nginxCompose)
	t.Setenv("COMPOSE_FILE", file)
	discovered := testProject(t)
	configFile = file
	if testProject(t) != discovered {
		t.Fatal("-f and COMPOSE_FILE resolved to different projects")
	}
	t.Setenv("COMPOSE_FILE", file+string(os.PathListSeparator)+"another.yml")
	if _, err := loadProjectCompose(); err != nil {
		t.Fatal(err)
	}
	configFile = ""
	if _, err := loadProjectCompose(); err == nil {
		t.Fatal("multiple files were silently accepted")
	}
	t.Setenv("COMPOSE_PROJECT_NAME", "portable")
	if testProject(t).Name != "portable" {
		t.Fatal("COMPOSE_PROJECT_NAME not applied")
	}
	t.Setenv("LXC_COMPOSE_PROJECT_NAME", "local")
	if testProject(t).Name != "local" {
		t.Fatal("LXC_COMPOSE_PROJECT_NAME lost precedence")
	}
}
