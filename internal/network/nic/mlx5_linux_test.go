//  Copyright 2026 Google LLC
//
//  Licensed under the Apache License, Version 2.0 (the "License");
//  you may not use this file except in compliance with the License.
//  You may obtain a copy of the License at
//
//      http://www.apache.org/licenses/LICENSE-2.0
//
//  Unless required by applicable law or agreed to in writing, software
//  distributed under the License is distributed on an "AS IS" BASIS,
//  WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
//  See the License for the specific language governing permissions and
//  limitations under the License.

//go:build linux

package nic

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/GoogleCloudPlatform/google-guest-agent/internal/cfg"
	"github.com/GoogleCloudPlatform/google-guest-agent/internal/network/ethernet"
)

func setupPCIDevice(t *testing.T, root, bdf, vendor, device string) string {
	t.Helper()
	devDir := filepath.Join(root, "devices", "pci", bdf)
	if err := os.MkdirAll(devDir, 0755); err != nil {
		t.Fatalf("os.MkdirAll(%q) failed: %v", devDir, err)
	}
	if err := os.WriteFile(filepath.Join(devDir, "vendor"), []byte(vendor+"\n"), 0644); err != nil {
		t.Fatalf("os.WriteFile(%q/vendor) failed: %v", devDir, err)
	}
	if err := os.WriteFile(filepath.Join(devDir, "device"), []byte(device+"\n"), 0644); err != nil {
		t.Fatalf("os.WriteFile(%q/device) failed: %v", devDir, err)
	}
	pciBusDir := filepath.Join(root, "bus", "pci", "devices")
	if err := os.MkdirAll(pciBusDir, 0755); err != nil {
		t.Fatalf("os.MkdirAll(%q) failed: %v", pciBusDir, err)
	}
	busLink := filepath.Join(pciBusDir, bdf)
	if err := os.Symlink(devDir, busLink); err != nil {
		t.Fatalf("os.Symlink(%q, %q) failed: %v", devDir, busLink, err)
	}
	return devDir
}

func setupNetIface(t *testing.T, root, iface, devDir, mac string) {
	t.Helper()
	netDir := filepath.Join(root, "class", "net", iface)
	if err := os.MkdirAll(netDir, 0755); err != nil {
		t.Fatalf("os.MkdirAll(%q) failed: %v", netDir, err)
	}
	if err := os.Symlink(devDir, filepath.Join(netDir, "device")); err != nil {
		t.Fatalf("os.Symlink(%q) failed: %v", devDir, err)
	}
	if mac != "" {
		if err := os.WriteFile(filepath.Join(netDir, "address"), []byte(mac+"\n"), 0644); err != nil {
			t.Fatalf("os.WriteFile(%q/address) failed: %v", netDir, err)
		}
	}
}

func TestIsUnmanagedMlx5(t *testing.T) {
	if err := cfg.Load(nil); err != nil {
		t.Fatalf("cfg.Load(nil) failed: %v", err)
	}
	root := t.TempDir()
	t.Cleanup(OverrideSysfsRoot(root))

	// Multi-PF bare-metal ConnectX-9 (0x15b3:0x1025 on .0 and .1).
	cx9PF0 := setupPCIDevice(t, root, "0001:03:00.0", "0x15b3", "0x1025")
	cx9PF1 := setupPCIDevice(t, root, "0001:03:00.1", "0x15b3", "0x1025")
	setupNetIface(t, root, "enP1s3f0np0", cx9PF0, "0a:f8:2b:00:00:14")
	setupNetIface(t, root, "enP1s3f1np1", cx9PF1, "")

	// SR-IOV VF (0x101e) backed by multi-PF ConnectX-9 PF .0 via physfn.
	cx9VF := setupPCIDevice(t, root, "0001:03:00.2", "0x15b3", "0x101e")
	if err := os.Symlink(cx9PF0, filepath.Join(cx9VF, "physfn")); err != nil {
		t.Fatalf("os.Symlink(physfn) failed: %v", err)
	}
	setupNetIface(t, root, "enP1s3f0v0", cx9VF, "")

	// Multi-PF ConnectX-9 with uppercase hex vendor/device values.
	cx9UpperPF0 := setupPCIDevice(t, root, "0002:03:00.0", "0X15B3", "0X1025")
	setupPCIDevice(t, root, "0002:03:00.1", "0X15B3", "0X1025")
	setupNetIface(t, root, "enP2s3f0np0", cx9UpperPF0, "")

	// Single-PF ConnectX-9 (only .0 present, no .1 sibling) -> managed.
	singlePF0 := setupPCIDevice(t, root, "0003:04:00.0", "0x15b3", "0x1025")
	setupNetIface(t, root, "enP3s4f0np0", singlePF0, "")
	singleVF := setupPCIDevice(t, root, "0003:04:00.2", "0x15b3", "0x101e")
	if err := os.Symlink(singlePF0, filepath.Join(singleVF, "physfn")); err != nil {
		t.Fatalf("os.Symlink(single physfn) failed: %v", err)
	}
	setupNetIface(t, root, "enP3s4f0v0", singleVF, "")

	// ConnectX-9 .0 paired with non-CX-9 .1 sibling -> managed.
	mixedPF0 := setupPCIDevice(t, root, "0004:04:00.0", "0x15b3", "0x1025")
	setupPCIDevice(t, root, "0004:04:00.1", "0x15b3", "0x1021")
	setupNetIface(t, root, "enP4s4f0np0", mixedPF0, "")

	// Multi-PF ConnectX-7 (0x1021) and ConnectX-8 (0x1023) -> managed.
	cx7PF0 := setupPCIDevice(t, root, "0005:05:00.0", "0x15b3", "0x1021")
	setupPCIDevice(t, root, "0005:05:00.1", "0x15b3", "0x1021")
	setupNetIface(t, root, "gpu0rdma0", cx7PF0, "")

	cx8PF0 := setupPCIDevice(t, root, "0006:06:00.0", "0x15b3", "0x1023")
	setupPCIDevice(t, root, "0006:06:00.1", "0x15b3", "0x1023")
	setupNetIface(t, root, "gpu1rdma0", cx8PF0, "")

	// VM pass-through VF (0x101e without physfn) -> managed.
	vmVF := setupPCIDevice(t, root, "0007:07:00.0", "0x15b3", "0x101e")
	setupNetIface(t, root, "gpu2rdma0", vmVF, "")

	// Broken physfn symlink -> fails closed (managed).
	brokenVF := setupPCIDevice(t, root, "0008:08:00.2", "0x15b3", "0x101e")
	if err := os.Symlink(filepath.Join(root, "devices", "pci", "missing"), filepath.Join(brokenVF, "physfn")); err != nil {
		t.Fatalf("os.Symlink(broken physfn) failed: %v", err)
	}
	setupNetIface(t, root, "enP8s8f0v0", brokenVF, "")

	// Non-BDF device directory name -> fails closed (managed).
	nonBDFDir := filepath.Join(root, "devices", "pci", "not-a-bdf")
	if err := os.MkdirAll(nonBDFDir, 0755); err != nil {
		t.Fatalf("os.MkdirAll(%q) failed: %v", nonBDFDir, err)
	}
	if err := os.WriteFile(filepath.Join(nonBDFDir, "vendor"), []byte("0x15b3\n"), 0644); err != nil {
		t.Fatalf("os.WriteFile(vendor) failed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(nonBDFDir, "device"), []byte("0x1025\n"), 0644); err != nil {
		t.Fatalf("os.WriteFile(device) failed: %v", err)
	}
	setupNetIface(t, root, "eth_nonbdf", nonBDFDir, "")

	// BlueField-3 LBPF (0xa2cf) and GVE (0x1ae0:0x0042) -> managed.
	bf3 := setupPCIDevice(t, root, "0009:09:00.0", "0x15b3", "0xa2cf")
	setupNetIface(t, root, "eth1", bf3, "")
	gve := setupPCIDevice(t, root, "000a:0a:00.0", "0x1ae0", "0x0042")
	setupNetIface(t, root, "eth0", gve, "")

	tests := []struct {
		name          string
		iface         string
		mac           string
		nilIface      bool
		wantUnmanaged bool
	}{
		{name: "multi_pf_cx9_pf0", iface: "enP1s3f0np0", wantUnmanaged: true},
		{name: "multi_pf_cx9_pf1", iface: "enP1s3f1np1", wantUnmanaged: true},
		{name: "multi_pf_cx9_vf", iface: "enP1s3f0v0", wantUnmanaged: true},
		{name: "multi_pf_cx9_renamed_mac_fallback", iface: "eth20", mac: "0A:F8:2B:00:00:14", wantUnmanaged: true},
		{name: "multi_pf_cx9_uppercase_hex", iface: "enP2s3f0np0", wantUnmanaged: true},
		{name: "multi_pf_cx9_nil_iface_mac_fallback", nilIface: true, mac: "0a:f8:2b:00:00:14", wantUnmanaged: true},
		{name: "single_pf_cx9_pf0_managed", iface: "enP3s4f0np0", wantUnmanaged: false},
		{name: "single_pf_cx9_vf_managed", iface: "enP3s4f0v0", wantUnmanaged: false},
		{name: "cx9_mixed_sibling_managed", iface: "enP4s4f0np0", wantUnmanaged: false},
		{name: "multi_pf_cx7_managed", iface: "gpu0rdma0", wantUnmanaged: false},
		{name: "multi_pf_cx8_managed", iface: "gpu1rdma0", wantUnmanaged: false},
		{name: "vm_vf_no_physfn_managed", iface: "gpu2rdma0", wantUnmanaged: false},
		{name: "broken_physfn_managed", iface: "enP8s8f0v0", wantUnmanaged: false},
		{name: "non_bdf_device_dir_managed", iface: "eth_nonbdf", wantUnmanaged: false},
		{name: "bf3_lbpf_managed", iface: "eth1", wantUnmanaged: false},
		{name: "gve_managed", iface: "eth0", wantUnmanaged: false},
		{name: "missing_sysfs_managed", iface: "eth99", wantUnmanaged: false},
		{name: "path_traversal_iface_managed", iface: "../devices", wantUnmanaged: false},
		{name: "nil_iface_no_mac_managed", nilIface: true, wantUnmanaged: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := &Configuration{
				Index:   2,
				MacAddr: tc.mac,
			}
			if !tc.nilIface {
				ifaceName := tc.iface
				c.Interface = &ethernet.Interface{
					NameOp: func() string { return ifaceName },
				}
			}
			if got := c.IsUnmanagedMlx5(); got != tc.wantUnmanaged {
				t.Errorf("IsUnmanagedMlx5() for iface=%q mac=%q = %t, want %t", tc.iface, tc.mac, got, tc.wantUnmanaged)
			}
			wantManage := !tc.wantUnmanaged
			if got := c.ShouldManage(); got != wantManage {
				t.Errorf("ShouldManage() for iface=%q mac=%q = %t, want %t", tc.iface, tc.mac, got, wantManage)
			}
		})
	}
}
