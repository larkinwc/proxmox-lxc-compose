package common

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func fixture(t *testing.T, dir, name, text string) string {
	t.Helper()
	file := filepath.Join(dir, name)
	if err := os.WriteFile(file, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestComposeEnvironment(t *testing.T) {
	t.Setenv("LXC_TEST_TAG", "host")
	dir := t.TempDir()
	fixture(t, dir, ".env", "LXC_TEST_TAG=local\nLXC_TEST_WORD='from file'\n")
	fixture(t, dir, "first.env", "BASE=one\nOVERRIDE=old\nEXTRA=${LXC_TEST_TAG}\n")
	fixture(t, dir, "second.env", "OVERRIDE=new\nEXTRA=other\n")
	file := fixture(t, dir, "compose.yaml", `services:
  app:
    image: example:${LXC_TEST_TAG}
    entrypoint: /bin/tool --name "two words"
    command: ["$$HOME", "${LXC_TEST_EMPTY:-default}"]
    env_file: [first.env, {path: second.env}, {path: missing, required: false}]
    environment: [LXC_TEST_WORD, EXTRA=a=b, EMPTY=]
  worker:
    image: example
    env_file: first.env
    command: []
    environment: {LXC_TEST_TAG: null, BASE: "${LXC_TEST_WORD}", FLAG: false}
`)
	t.Setenv("LXC_TEST_EMPTY", "")
	cfg, err := Load(file)
	if err != nil {
		t.Fatal(err)
	}
	app, worker := cfg.Services["app"], cfg.Services["worker"]
	if app.Image != "example:host" || !reflect.DeepEqual(app.Entrypoint, []string{"/bin/tool", "--name", "two words"}) ||
		!reflect.DeepEqual(app.Command, []string{"$HOME", "default"}) || worker.Command == nil || worker.Entrypoint != nil {
		t.Fatalf("incorrect interpolation or command: %+v %+v", app, worker)
	}
	if !reflect.DeepEqual(app.Environment, map[string]string{"BASE": "one", "OVERRIDE": "new", "EXTRA": "a=b", "EMPTY": "", "LXC_TEST_WORD": "from file"}) ||
		!reflect.DeepEqual(worker.Environment, map[string]string{"BASE": "from file", "LXC_TEST_TAG": "host", "OVERRIDE": "old", "EXTRA": "host", "FLAG": "false"}) {
		t.Fatalf("wrong precedence: %+v %+v", app.Environment, worker.Environment)
	}
}

func TestLegacyDollars(t *testing.T) {
	t.Setenv("LXC_TEST_TAG", "host")
	file := fixture(t, t.TempDir(), "lxc-compose.yml", `services: {app: {image: app, command: ["$LXC_TEST_TAG", "$$"], environment: {KEY: "${LXC_TEST_TAG}"}}}`)
	cfg, err := Load(file)
	if err != nil {
		t.Fatal(err)
	}
	app := cfg.Services["app"]
	if !reflect.DeepEqual(app.Command, []string{"$LXC_TEST_TAG", "$$"}) || app.Environment["KEY"] != "${LXC_TEST_TAG}" {
		t.Fatalf("expanded legacy literals: %+v", app)
	}
}

func TestComposeNamedVolumes(t *testing.T) {
	file := fixture(t, t.TempDir(), "compose.yml", `volumes:
  data:
  cache:
    x-proxmox: {size: 1536M, storage: local-lvm}
services:
  db:
    image: db
    cpus: "2.0"
    mem_limit: 536870912
    x-proxmox:
      memory: {swap: 64M}
      storage: {pool: fast}
    volumes:
      - data:/db
      - {type: volume, source: cache, target: /cache, read_only: true}
`)
	cfg, err := Load(file)
	if err != nil {
		t.Fatal(err)
	}
	db := cfg.Services["db"]
	want := []NamedVolume{{Name: "data", Target: "/db", SizeGB: 8}, {Name: "cache", Target: "/cache", SizeGB: 2, Storage: "local-lvm", ReadOnly: true}}
	if !reflect.DeepEqual(db.NamedVolumes, want) || len(db.Volumes) != 0 || *db.CPU.Cores != 2 || db.Memory.Limit != "512M" || db.Memory.Swap != "64M" || db.Storage.Pool != "fast" {
		t.Fatalf("incorrect settings: %+v", db)
	}
}

func TestComposeRejectsUnsupportedAndSensitiveInput(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("LXC_TEST_EMPTY", "")
	fixture(t, dir, "bad.env", "SECRET=\"sensitive\n")
	for _, body := range []string{
		`volumes: {db: {external: true}}`,
		`volumes: {db: {x-proxmox: {size: 0G}}}`,
		`volumes: {db: {x-proxmox: {storage: "bad,storage"}}}`,
		`volumes: {db: {driver_opts: {device: sensitive}}}`,
		`services: {app: {volumes: [missing:/db]}}`,
		`services: {app: {volumes: [db:/db]}, other: {volumes: [db:/data:ro]}}`,
		`services: {app: {volumes: [db:/db:cached]}}`,
		`services: {app: {volumes: [db:/../db]}}`,
		`services: {app: {volumes: [{type: bind, source: sensitive, target: /mnt}]}}`,
		`services: {app: {volumes: [{type: volume, source: db, target: /mnt, volume: {nocopy: true}}]}}`,
		`services: {app: {storage: {mounts: [{source: data, target: /db/}]}, volumes: [db:/db]}}`,
		`services: {app: {x-proxmox: {privileged: true}}}`,
		`services: {app: {cpus: 0.5}}`,
		`services: {app: {mem_limit: 1gb, memory: {limit: 1G}}}`,
		`services: {app: {environment: {TOKEN: [sensitive]}}}`,
		`services: {app: {env_file: bad.env}}`,
		`services: {app: {env_file: sensitive}}`,
		`services: {app: {image: "${LXC_TEST_EMPTY:?sensitive}"}}`,
	} {
		text := body + "\nvolumes: {db: {}}"
		if strings.HasPrefix(body, "volumes:") {
			text = body + "\nservices: {app: {image: app}}"
		}
		_, err := Load(fixture(t, dir, "compose.yml", text))
		if err == nil || strings.Contains(err.Error(), "sensitive") {
			t.Errorf("%s: expected sanitized rejection, got %v", body, err)
		}
	}
}
