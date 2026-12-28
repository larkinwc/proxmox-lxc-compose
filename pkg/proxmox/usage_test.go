package proxmox

import (
	"slices"
	"testing"
)

func TestLocalUsagePreservesMissingAndZeroMeasurements(t *testing.T) {
	_, restore := mockExec(`[
		{"vmid":101,"cpu":0,"mem":0,"disk":null,"maxdisk":8589934592},
		{"vmid":"100","cpu":0.025,"mem":134217728,"maxmem":536870912,"disk":4294967296}
	]`, false)
	defer restore()
	usage, err := NewPCTBackend().LocalUsage()
	if err != nil {
		t.Fatal(err)
	}
	web, db := usage[100], usage[101]
	if web.CPU == nil || *web.CPU != 0.025 || web.Memory == nil || *web.Memory != 134217728 ||
		web.MaxMemory == nil || *web.MaxMemory != 536870912 || web.Disk == nil || *web.Disk != 4294967296 {
		t.Error("incorrect measurements for VMID 100")
	}
	if db.CPU == nil || *db.CPU != 0 || db.Memory == nil || *db.Memory != 0 || db.MaxMemory != nil ||
		db.Disk != nil || db.MaxDisk == nil || *db.MaxDisk != 8589934592 {
		t.Error("incorrect zero or missing measurements for VMID 101")
	}
}

func TestIPAddressesExcludesLoopbackAndNoise(t *testing.T) {
	_, restore := mockExec("127.0.0.1\n192.0.2.1\n::1\n\n2001:db8::1\n192.0.2.1\ninvalid\n", false)
	defer restore()
	got := NewPCTBackend().IPAddresses(100)
	if !slices.Equal(got, []string{"192.0.2.1", "2001:db8::1"}) {
		t.Errorf("guest addresses = %v", got)
	}
}
