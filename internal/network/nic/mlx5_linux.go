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
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	mellanoxVendorID = "0x15b3"
	cx9DeviceID      = "0x1025"
)

var (
	sysfsRoot   = "/sys"
	pciBDFRegex = regexp.MustCompile(`^[0-9a-fA-F]+:[0-9a-fA-F]+:[0-9a-fA-F]+\.[0-9a-fA-F]+$`)
)

// OverrideSysfsRoot overrides the sysfs root directory used for PCI device
// classification in tests and returns a function that restores the previous
// value.
func OverrideSysfsRoot(root string) func() {
	prev := sysfsRoot
	sysfsRoot = root
	return func() {
		sysfsRoot = prev
	}
}

// IsUnmanagedMlx5 reports whether the interface belongs to a multi-PF
// bare-metal Mellanox ConnectX-9 RoCE NIC (0x15b3:0x1025 with both functions
// .0 and .1 on the same PCI slot) or an SR-IOV VF backed by one. Single-PF
// ConnectX-9 modes and VM pass-through VFs (0x101e without physfn) return
// false so they remain managed.
func (c *Configuration) IsUnmanagedMlx5() bool {
	if c == nil {
		return false
	}
	ifaceName := c.resolveSysfsInterfaceName()
	if !isValidIfaceName(ifaceName) {
		return false
	}

	devLink := filepath.Join(sysfsRoot, "class", "net", ifaceName, "device")
	devDir, err := filepath.EvalSymlinks(devLink)
	if err != nil {
		return false
	}
	bdf := filepath.Base(devDir)
	if !pciBDFRegex.MatchString(bdf) {
		return false
	}

	pfDir := devDir
	pfBDF := bdf
	physfnPath := filepath.Join(devDir, "physfn")
	_, err = os.Lstat(physfnPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false
	}
	if err == nil { // if NO error: SR-IOV VF with physfn link
		resolvedPF, err := filepath.EvalSymlinks(physfnPath)
		if err != nil {
			return false
		}
		fi, err := os.Stat(resolvedPF)
		if err != nil || !fi.IsDir() {
			return false
		}
		pfDir = resolvedPF
		pfBDF = filepath.Base(resolvedPF)
		if !pciBDFRegex.MatchString(pfBDF) {
			return false
		}
	}

	if !isCX9PF(pfDir) {
		return false
	}

	dot := strings.LastIndexByte(pfBDF, '.')
	if dot < 0 {
		return false
	}
	slot := pfBDF[:dot]
	pciDevicesDir := filepath.Join(sysfsRoot, "bus", "pci", "devices")
	return isCX9PF(filepath.Join(pciDevicesDir, slot+".0")) && isCX9PF(filepath.Join(pciDevicesDir, slot+".1"))
}

// resolveSysfsInterfaceName returns the live interface directory name under
// /sys/class/net, falling back to MAC lookup if udev renamed the interface
// after InterfaceByMAC snapshotted its kernel name.
func (c *Configuration) resolveSysfsInterfaceName() string {
	var ifaceName string
	if c.Interface != nil && c.Interface.NameOp != nil {
		ifaceName = c.Interface.Name()
	}
	sysClassNetDir := filepath.Join(sysfsRoot, "class", "net")
	if isValidIfaceName(ifaceName) {
		if _, err := os.Stat(filepath.Join(sysClassNetDir, ifaceName, "device")); err == nil {
			return ifaceName
		}
	}
	if c.MacAddr == "" {
		return ifaceName
	}
	entries, err := os.ReadDir(sysClassNetDir)
	if err != nil {
		return ifaceName
	}
	for _, entry := range entries {
		addrBytes, err := os.ReadFile(filepath.Join(sysClassNetDir, entry.Name(), "address"))
		if err != nil {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(string(addrBytes)), c.MacAddr) {
			return entry.Name()
		}
	}
	return ifaceName
}

func isValidIfaceName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, "/\\")
}

func isCX9PF(pciDir string) bool {
	vendor, err := os.ReadFile(filepath.Join(pciDir, "vendor"))
	if err != nil || !strings.EqualFold(strings.TrimSpace(string(vendor)), mellanoxVendorID) {
		return false
	}
	device, err := os.ReadFile(filepath.Join(pciDir, "device"))
	if err != nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(string(device)), cx9DeviceID)
}
