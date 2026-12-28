package proxmox

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Run the actual lock callback against an isolated configuration, never the
// node's PVE libraries. Record the complete config passed to write_config.
const volumeFixture = `
BEGIN { $INC{$_} = 1 for qw(PVE/LXC.pm PVE/LXC/Config.pm PVE/Storage.pm) }
use JSON::PP;
my $ct = decode_json($ENV{TEST_CT});
sub PVE::LXC::Config::lock_config { $_[2]->() }
sub PVE::LXC::Config::load_config { $ct }
sub PVE::LXC::Config::check_lock { die "locked\n" if $_[1]->{lock} }
sub PVE::LXC::Config::parse_volume { $_[2] }
sub PVE::LXC::Config::write_config {
    open my $fh, '>', $ENV{TEST_WRITE} or die $!;
    print $fh encode_json($_[2]);
    close $fh or die $!;
}
sub PVE::LXC::check_running { $ct->{running} }
sub PVE::Storage::config { {} }
sub PVE::Storage::path { (split /:/, $_[1])[1] }
sub PVE::Storage::parse_volume_id { split /:/, $_[0] }
sub PVE::Storage::parse_volname {
    $_[1] =~ /:vm-(\d+)-disk-\d+$/ or die "invalid disk\n";
    return ('images', $_[1], $1);
}
`

func volumeTestCT(t *testing.T) (map[string]any, string, *string) {
	t.Helper()
	if _, err := exec.LookPath("perl"); err != nil {
		t.Skip("Perl required to exercise PVE lock callback")
	}
	ct := map[string]any{
		"hostname":  "web",
		"digest":    strings.Repeat("a", 40),
		"pending":   map[string]any{},
		"snapshots": map[string]any{},
		"rootfs":    testDisk("pool:vm-101-disk-0", "/"),
	}
	written := filepath.Join(t.TempDir(), "written.json")
	var set string
	orig := execCommand
	t.Cleanup(func() { execCommand = orig })
	execCommand = func(name string, args ...string) *exec.Cmd {
		switch name {
		case "perl":
			data, err := json.Marshal(ct)
			if err != nil {
				t.Fatal(err)
			}
			args[1] = volumeFixture + args[1]
			cmd := exec.Command(name, args...)
			cmd.Env = append(os.Environ(), "TEST_CT="+string(data), "TEST_WRITE="+written)
			return cmd
		case "pct":
			set = strings.Join(args, " ")
			ct["mp2"] = testDisk("pool:vm-101-disk-1", "/data")
			return exec.Command("true")
		default:
			t.Fatalf("unexpected command %s", name)
			return nil
		}
	}
	return ct, written, &set
}

func testDisk(id, target string) map[string]string {
	return map[string]string{"type": "volume", "volume": id, "mp": target, "ro": "1"}
}

func TestAttachVolume(t *testing.T) {
	for _, existing := range []string{"", "pool:vm-101-disk-1"} {
		t.Run("source="+existing, func(t *testing.T) {
			ct, _, set := volumeTestCT(t)
			id, err := NewPCTBackend().AttachVolume(101, "web", 2, "pool", 8, "/data", true, existing)
			if err != nil || id != "pool:vm-101-disk-1" {
				t.Fatalf("attach returned %q, %v", id, err)
			}
			source := existing
			if source == "" {
				source = "pool:8"
			}
			want := "set 101 --digest " + ct["digest"].(string) + " --mp2 " + source + ",mp=/data,ro=1"
			if *set != want {
				t.Fatalf("pct %s, want %s", *set, want)
			}
		})
	}
}

func TestAttachVolumeRefusesUnsafeChanges(t *testing.T) {
	for _, tc := range []struct {
		name, existing, want string
		occupied, changed    bool
	}{
		{"occupied", "", "occupied", true, false},
		{"foreign", "pool:vm-102-disk-1", "not a disk owned", false, false},
		{"root", "pool:vm-101-disk-0", "already attached", false, false},
		{"allocation as ID", "pool:5", "invalid disk", false, false},
		{"wrong readback", "pool:vm-101-disk-9", "volume mismatch", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ct, _, set := volumeTestCT(t)
			if tc.occupied {
				ct["mp2"] = testDisk("pool:vm-101-disk-3", "/other")
			}
			_, err := NewPCTBackend().AttachVolume(101, "web", 2, "pool", 8, "/data", true, tc.existing)
			assertStateError(t, err, tc.want)
			if (*set != "") != tc.changed {
				t.Fatalf("unexpected pct invocation state: %q", *set)
			}
		})
	}
}

func TestDetachVolumes(t *testing.T) {
	ct, written, _ := volumeTestCT(t)
	ct["mp0"] = testDisk("pool:vm-101-disk-3", "/other")
	ct["mp1"] = testDisk("pool:vm-101-disk-1", "/data")
	ct["mp2"] = testDisk("pool:vm-101-disk-2", "/cache")
	mounts := map[int]string{1: "pool:vm-101-disk-1", 2: "pool:vm-101-disk-2"}
	b := NewPCTBackend()
	ct["running"] = true
	if err := b.CheckVolumes(101, "web", mounts, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(written); !os.IsNotExist(err) {
		t.Fatal("preflight changed config")
	}
	delete(ct, "running")
	if err := b.CheckVolumes(101, "web", mounts, true); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(written)
	if err != nil {
		t.Fatal(err)
	}
	delete(ct, "mp1")
	delete(ct, "mp2")
	var got map[string]any
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	want, err := json.Marshal(ct)
	if err != nil {
		t.Fatal(err)
	}
	actual, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if string(actual) != string(want) {
		t.Fatalf("written config %s, want %s", actual, want)
	}
}

func TestDetachVolumesFailsClosed(t *testing.T) {
	for key, value := range map[string]any{
		"hostname":  "other",
		"lock":      "backup",
		"running":   true,
		"snapshots": map[string]any{"snap": true},
		"pending":   map[string]any{"delete": "mp1"},
		"unused0":   testDisk("pool:vm-101-disk-1", ""),
		"mp0":       testDisk("alias:vm-101-disk-1", "/other"),
		"mp2":       testDisk("pool:vm-101-disk-3", "/cache"),
		"rootfs":    testDisk("pool:vm-101-disk-1", "/"),
	} {
		t.Run(key, func(t *testing.T) {
			ct, written, _ := volumeTestCT(t)
			ct["mp1"] = testDisk("pool:vm-101-disk-1", "/data")
			ct["mp2"] = testDisk("pool:vm-101-disk-2", "/cache")
			ct[key] = value
			mounts := map[int]string{1: "pool:vm-101-disk-1", 2: "pool:vm-101-disk-2"}
			if err := NewPCTBackend().CheckVolumes(101, "web", mounts, true); err == nil {
				t.Fatal("unsafe detach succeeded")
			}
			if _, err := os.Stat(written); !os.IsNotExist(err) {
				t.Fatal("unsafe detach wrote config")
			}
		})
	}
}
