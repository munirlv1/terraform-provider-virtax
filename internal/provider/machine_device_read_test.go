package provider

import (
	"context"
	"strings"
	"testing"

	"github.com/munirlv1/terraform-provider-virtax/internal/client"
)

// The device-read tests cover the two machine-Read diagnostics:
//   - a machine whose boot disk is gone reads as drift (a warning), not a
//     vanished resource and not a clean read,
//   - a machine carrying devices this provider does not manage (block
//     devices besides the boot disk, net devices besides the first) warns
//     about them by name, instead of a "one disk, one net" plan standing in
//     for a machine that holds more.

// deviceReadStub returns a forkReadClient whose machine carries the given
// extra devices.
func deviceReadStub(extraBlocks, extraNets []string) *forkReadClient {
	machine := &client.Machine{
		ID: "mch_0123456789abcdef0123", Name: "deviced", Kind: "oci",
		Phase: "stopped", WantedPhase: "stopped", CPUs: 2, MemoryBytes: 2048,
		BootDiskID:  "dsk_boot",
		NetworkID:   "net_1",
		Inside:      &client.Inside{},
		ExtraBlocks: extraBlocks,
		ExtraNets:   extraNets,
	}
	return &forkReadClient{
		machine: machine,
		disk:    &client.Disk{ID: machine.BootDiskID, ImageSays: &client.ImageSays{}},
	}
}

func machinePriorState(t *testing.T) machineModel {
	t.Helper()
	// Build the prior state through machineState so every attribute carries
	// its real framework type (a bare machineModel literal misses the map
	// types and fails state conversion).
	m := machineState(context.Background(), &client.Machine{
		ID: "mch_0123456789abcdef0123", Name: "deviced", Kind: "oci",
		Phase: "stopped", WantedPhase: "stopped", CPUs: 2, MemoryBytes: 2048,
		BootDiskID: "dsk_boot", NetworkID: "net_1", Inside: &client.Inside{},
	}, nil, nil)
	nullForkInside(&m)
	return m
}

// A boot disk that vanished out of band is drift: the machine can no longer
// start, and the read says so instead of staying silent.
func TestMachineReadWarnsWhenBootDiskGone(t *testing.T) {
	stub := deviceReadStub(nil, nil)
	stub.machine.BootDiskID = ""

	_, diags := readMachineModel(t, stub, machinePriorState(t))
	if diags.HasError() {
		t.Fatalf("read errored: %v", diags)
	}
	found := false
	for _, w := range diags.Warnings() {
		if strings.Contains(w.Summary(), "Boot disk is gone") {
			found = true
		}
	}
	if !found {
		t.Errorf("diagnostics = %v, want a boot-disk-gone warning", diags)
	}
}

// A machine with everything in place reads clean.
func TestMachineReadNoDevicesNoWarning(t *testing.T) {
	stub := deviceReadStub(nil, nil)

	_, diags := readMachineModel(t, stub, machinePriorState(t))
	if diags.HasError() {
		t.Fatalf("read errored: %v", diags)
	}
	if len(diags.Warnings()) != 0 {
		t.Errorf("diagnostics = %v, want a clean read", diags)
	}
}

// Extra block devices are named in a warning: they are unmanaged state.
func TestMachineReadWarnsAboutExtraBlockDevices(t *testing.T) {
	stub := deviceReadStub([]string{"data0"}, nil)

	_, diags := readMachineModel(t, stub, machinePriorState(t))
	if diags.HasError() {
		t.Fatalf("read errored: %v", diags)
	}
	found := false
	for _, w := range diags.Warnings() {
		if strings.Contains(w.Summary(), "unmanaged devices") && strings.Contains(w.Detail(), "data0") {
			found = true
		}
	}
	if !found {
		t.Errorf("diagnostics = %v, want an unmanaged-devices warning naming data0", diags)
	}
}

// Extra net devices are named too.
func TestMachineReadWarnsAboutExtraNetDevices(t *testing.T) {
	stub := deviceReadStub(nil, []string{"net1"})

	_, diags := readMachineModel(t, stub, machinePriorState(t))
	if diags.HasError() {
		t.Fatalf("read errored: %v", diags)
	}
	found := false
	for _, w := range diags.Warnings() {
		if strings.Contains(w.Summary(), "unmanaged devices") && strings.Contains(w.Detail(), "net1") {
			found = true
		}
	}
	if !found {
		t.Errorf("diagnostics = %v, want an unmanaged-devices warning naming net1", diags)
	}
}

// The warning says what to do about the devices, not only that they exist.
func TestMachineReadDeviceWarningNamesTheWay(t *testing.T) {
	stub := deviceReadStub([]string{"data0"}, []string{"net1"})

	_, diags := readMachineModel(t, stub, machinePriorState(t))
	for _, w := range diags.Warnings() {
		if strings.Contains(w.Summary(), "unmanaged devices") {
			if !strings.Contains(w.Detail(), "vx") {
				t.Errorf("the unmanaged-devices warning must name vx; detail = %q", w.Detail())
			}
			return
		}
	}
	t.Errorf("diagnostics = %v, want an unmanaged-devices warning", diags)
}
