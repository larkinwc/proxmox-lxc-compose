package proxmox

import (
	"fmt"
	"os/exec"
	"path"
	"regexp"
	"strconv"
	"strings"
)

// pct set --delete moves disks to unusedN, which pct destroy also frees.
// Validate and unlink all requested references in a single locked PVE write.
// Use the same parser and storage plugins for preflight and readback of pct set.
// Only the fixed program is evaluated; all caller data travels in ARGV.
const volumeProgram = `
use strict;
use warnings;
use PVE::LXC;
use PVE::LXC::Config;
use PVE::Storage;

my ($action, $vmid, $hostname, @args) = @ARGV;
my $class = 'PVE::LXC::Config';
$class->lock_config($vmid, sub {
    # Never rewrite a partially parsed configuration.
    local $SIG{__WARN__} = sub { die @_ };
    my $conf = $class->load_config($vmid);
    die "hostname mismatch\n" unless ($conf->{hostname} // '') eq $hostname;
    $class->check_lock($conf);
    die "container is a template\n" if $conf->{template};
    die "container has snapshots\n" if keys %{$conf->{snapshots}};
    die "container has pending changes\n" if keys %{$conf->{pending}};
    die "container must be stopped\n" if $action ne 'check' && PVE::LXC::check_running($vmid);

    my $cfg = PVE::Storage::config();
    my $owned = sub {
        my ($id) = @_;
        my ($type, undef, $owner, undef, undef, $base) = PVE::Storage::parse_volname($cfg, $id);
        die "not a disk owned by CT $vmid: $id\n"
            unless ($type eq 'images' || $type eq 'rootdir') && !$base && defined($owner) && $owner == $vmid;
    };
    my (%mounts, %paths, %targets);
    for my $key (keys %$conf) {
        die "container has unused disk $key\n" if $key =~ /^unused\d+$/;
        next unless $key eq 'rootfs' || $key =~ /^mp\d+$/;
        my $mp = $mounts{$key} = $class->parse_volume($key, $conf->{$key});
        die "duplicate mount target $mp->{mp}\n" if $targets{$mp->{mp}}++;
        next unless $mp->{type} eq 'volume';
        my $path = PVE::Storage::path($cfg, $mp->{volume});
        die "aliased disk $mp->{volume}\n" if $paths{$path}++;
    }

    if ($action eq 'prepare' || $action eq 'confirm') {
        my ($key, $store, $target, $ro, $existing) = @args;
        if ($action eq 'prepare') {
            die "$key already occupied\n" if exists $conf->{$key};
            die "$target already mounted\n" if $targets{$target};
            if (length $existing) {
                $owned->($existing);
                my $path = PVE::Storage::path($cfg, $existing);
                die "$existing already attached\n" if $paths{$path};
            }
            print $conf->{digest};
            return;
        }
        my $mp = $mounts{$key};
        die "$key mount mismatch\n" unless $mp && $mp->{type} eq 'volume'
            && $mp->{mp} eq $target && ($mp->{ro} // 0) == $ro;
        my $id = $mp->{volume};
        my ($sid) = PVE::Storage::parse_volume_id($id);
        die "$key volume mismatch: $id\n" unless $sid eq $store && (!length($existing) || $existing eq $id);
        $owned->($id);
        print $id;
        return;
    }

    my %expected = @args;
    for my $key (keys %expected) {
        my $mp = $mounts{$key};
        die "$key does not reference $expected{$key}\n"
            unless $mp && $mp->{type} eq 'volume' && $mp->{volume} eq $expected{$key};
        $owned->($expected{$key});
    }
    if ($action eq 'detach') {
        delete @{$conf}{keys %expected};
        $class->write_config($vmid, $conf);
    }
});
`

func volumeCommand(action string, vmid int, hostname string, args ...string) (string, error) {
	if vmid <= 0 || hostname == "" {
		return "", fmt.Errorf("volume operations require a container ID and hostname")
	}
	argv := []string{"-e", volumeProgram, "--", action, strconv.Itoa(vmid), hostname}
	out, err := execCommand("perl", append(argv, args...)...).Output()
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			return "", fmt.Errorf("%s volumes for CT %d: %w: %s", action, vmid, err, strings.TrimSpace(string(exit.Stderr)))
		}
		return "", fmt.Errorf("%s volumes for CT %d: %w", action, vmid, err)
	}
	return string(out), nil
}

var storageID = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_.-]*$`)
var configDigest = regexp.MustCompile(`^[0-9a-f]{40}$`)

// AttachVolume allocates a disk or reattaches an existing disk owned by vmid.
// A readback failure after pct set does not imply the disk is safe to destroy.
func (b *PCTBackend) AttachVolume(vmid int, hostname string, index int, storage string, sizeGB int, target string, readOnly bool, existing string) (string, error) {
	if index < 0 || index >= 256 || !storageID.MatchString(storage) {
		return "", fmt.Errorf("invalid mount index %d or storage %q", index, storage)
	}
	if !path.IsAbs(target) || target == "/" || path.Clean(target) != target || strings.ContainsAny(target, ",\r\n\x00") {
		return "", fmt.Errorf("invalid mount target %q", target)
	}
	source := existing
	if source == "" {
		if sizeGB <= 0 {
			return "", fmt.Errorf("volume size must be positive")
		}
		source = storage + ":" + strconv.Itoa(sizeGB)
	} else if !strings.HasPrefix(existing, storage+":") || strings.ContainsAny(existing, ",=\r\n\x00") {
		return "", fmt.Errorf("invalid existing volume %q for storage %q", existing, storage)
	}
	key := "mp" + strconv.Itoa(index)
	ro := "0"
	if readOnly {
		ro = "1"
	}
	args := []string{key, storage, target, ro, existing}
	digest, err := volumeCommand("prepare", vmid, hostname, args...)
	if err != nil {
		return "", err
	}
	// pct verifies this digest under its own config lock before modifying mpN.
	if !configDigest.MatchString(digest) {
		return "", fmt.Errorf("missing or invalid config digest for CT %d", vmid)
	}
	if _, err := b.run("set", strconv.Itoa(vmid), "--digest", digest, "--"+key, source+",mp="+target+",ro="+ro); err != nil {
		return "", err
	}
	return volumeCommand("confirm", vmid, hostname, args...)
}

// CheckVolumes verifies the exact managed mount IDs. Detach additionally
// requires a stopped guest and removes the references without freeing disks.
func (b *PCTBackend) CheckVolumes(vmid int, hostname string, mounts map[int]string, detach bool) error {
	if len(mounts) == 0 {
		return nil
	}
	action := "check"
	if detach {
		action = "detach"
	}
	args := make([]string, 0, 2*len(mounts))
	for index, id := range mounts {
		if index < 0 || index >= 256 || id == "" {
			return fmt.Errorf("invalid volume %q at mount index %d", id, index)
		}
		args = append(args, "mp"+strconv.Itoa(index), id)
	}
	_, err := volumeCommand(action, vmid, hostname, args...)
	return err
}
