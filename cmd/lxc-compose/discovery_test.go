package main

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/larkinwc/proxmox-lxc-compose/pkg/proxmox"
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

type discoveryBackend struct {
	*fakeBackend
	addresses func(int) []string
}

func (b discoveryBackend) IPAddresses(id int) []string { return b.addresses(id) }

func TestDiscoveryReplacesOnlyManagedEntries(t *testing.T) {
	fake, db, web := lifecyclePair(t)
	fake.status[db], fake.status[web] = proxmox.StatusRunning, proxmox.StatusRunning
	ids := map[string]int{"db": db, "web": web}
	names := []string{"db", "web"}
	paths := map[int]string{db: filepath.Join(t.TempDir(), "hosts"), web: filepath.Join(t.TempDir(), "hosts")}
	const original = "127.0.0.1 localhost # db web\n127.0.1.1 web\n"
	write := func(path, data string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(path, want string) {
		t.Helper()
		if got, err := os.ReadFile(path); err != nil || string(got) != want {
			t.Fatalf("hosts: %q, %v; want %q", got, err, want)
		}
	}
	write(paths[db], "")
	write(paths[web], original+"# BEGIN lxc-compose\n192.0.2.2 stale\n# END lxc-compose\n")
	fake.execFn = func(id int, argv []string, in io.Reader, out, stderr io.Writer) error {
		if len(argv) != 6 || argv[4] != "/etc/hosts" || paths[id] == "" {
			t.Fatalf("unexpected guest command: %d %q", id, argv)
		}
		cmd := exec.Command("sh", "-c", argv[2], argv[3], paths[id], argv[5])
		cmd.Stdin, cmd.Stdout, cmd.Stderr = in, out, stderr
		return cmd.Run()
	}
	backend := discoveryBackend{fake, func(id int) []string {
		if id == db {
			return []string{"::1", "fe80::1", "invalid", "fd00::1"}
		}
		return []string{"169.254.0.1", "::ffff:192.0.2.4"}
	}}
	for range 2 {
		if err := discoverServices(context.Background(), backend, names, ids); err != nil {
			t.Fatal(err)
		}
		check(paths[db], "# BEGIN lxc-compose\nfd00::1\tdb\n192.0.2.4\tweb\n# END lxc-compose\n")
		check(paths[web], original+"# BEGIN lxc-compose\nfd00::1\tdb\n# END lxc-compose\n")
	}
	for _, conflict := range []string{"192.0.2.10 other WEB.\n", "# BEGIN lxc-compose\nunrelated\n", "# END lxc-compose\n"} {
		write(paths[db], conflict)
		if err := discoverServices(context.Background(), backend, names, ids); err == nil {
			t.Fatalf("accepted conflicting hosts file %q", conflict)
		}
		check(paths[db], conflict)
	}
}

func TestDiscoveryRejectsUnsafeOrAmbiguousTargets(t *testing.T) {
	for _, name := range []string{"Web", "db\nalias", "db#comment", "db;id", "localhost", "127.0.0.1", "a..b"} {
		if err := validateDiscoveryNames([]string{"web", name}); err == nil {
			t.Errorf("accepted %q", name)
		}
	}
	fake, db, web := lifecyclePair(t)
	fake.status[db], fake.status[web] = proxmox.StatusRunning, proxmox.StatusRunning
	names := []string{"db", "web"}
	ids := map[string]int{"db": db, "web": web}
	fake.execFn = func(int, []string, io.Reader, io.Writer, io.Writer) error {
		t.Fatal("wrote to an unverified target")
		return nil
	}
	backend := discoveryBackend{fake, func(int) []string { return []string{"192.0.2.3"} }}
	if err := discoverServices(context.Background(), backend, names, ids); err == nil || !strings.Contains(err.Error(), "share") {
		t.Fatalf("duplicate IP: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	backend.addresses = func(int) []string {
		cancel()
		return []string{"127.0.0.1", "fe80::1"}
	}
	if err := discoverServices(ctx, backend, names, ids); !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "db") {
		t.Fatalf("waiting for address: %v", err)
	}
	backend.addresses = func(int) []string {
		t.Fatal("queried address before verifying all targets")
		return nil
	}
	fake.names[web] = "unrelated"
	if err := discoverServices(context.Background(), backend, names, ids); err == nil {
		t.Fatal("accepted unrelated guest")
	}
}
