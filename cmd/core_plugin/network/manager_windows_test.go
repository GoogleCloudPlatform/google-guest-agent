//  Copyright 2024 Google LLC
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

//go:build windows

package network

import (
	"errors"
	"net"
	"slices"
	"syscall"
	"testing"

	"github.com/GoogleCloudPlatform/google-guest-agent/internal/mocking"
	"github.com/GoogleCloudPlatform/google-guest-agent/internal/network/address"
	"github.com/GoogleCloudPlatform/google-guest-agent/internal/network/ethernet"
	"github.com/GoogleCloudPlatform/google-guest-agent/internal/network/nic"
	"github.com/GoogleCloudPlatform/google-guest-agent/internal/reg"
	"github.com/google/go-cmp/cmp"
	"golang.org/x/exp/maps"
)

func TestReadRegistryIPAddressSuccess(t *testing.T) {
	tests := []struct {
		name    string
		macAddr string
	}{
		{
			name:    "valid-standard-1",
			macAddr: "00:00:5e:00:53:01",
		},
		{
			name:    "valid-standard-2",
			macAddr: "00-00-5e-00-53-01",
		},
		{
			name:    "valid-standard-3",
			macAddr: "0000.5e00.5301",
		},
		{
			name:    "valid-nosep-3",
			macAddr: "00005e005301",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			addressMap, err := readRegistryIPAddress(registryAddressKey, tc.macAddr)
			if err != nil {
				t.Fatalf("readRegistryIPAddress(%v) failed: %v", tc.macAddr, err)
			}

			if len(addressMap) != 0 {
				t.Fatalf("readRegistryIPAddress(%v) returned %v, want empty map", tc.macAddr, addressMap)
			}

			if err := reg.WriteMultiString(registryAddressKey, tc.macAddr, maps.Keys(addressMap)); err != nil {
				t.Fatalf("reg.WriteMultiString(%v, %v) failed: %v", registryAddressKey, tc.macAddr, err)
			}
		})
	}
}

func TestNicCurrentState(t *testing.T) {
	tests := []struct {
		name          string
		macAddr       string
		network       string
		addrs         []mocking.TestAddr
		newAddrs      address.IPAddressMap
		registryAddrs address.IPAddressMap
	}{
		{
			name:    "single-addr",
			macAddr: "00:00:5e:00:53:01",
			network: "eth0",
			addrs: []mocking.TestAddr{
				mocking.TestAddr{Addr: "192.168.1.1", NetworkName: "eth0"},
			},
			newAddrs: address.NewIPAddressMap([]string{"192.168.1.10"}, nil),
		},
		{
			name:    "multi-addr",
			macAddr: "00:00:5e:00:53:01",
			network: "eth0",
			addrs: []mocking.TestAddr{
				mocking.TestAddr{Addr: "192.168.1.1", NetworkName: "eth0"},
				mocking.TestAddr{Addr: "192.168.1.2", NetworkName: "eth0"},
				mocking.TestAddr{Addr: "192.168.1.3", NetworkName: "eth0"},
			},
			newAddrs:      address.NewIPAddressMap([]string{"192.168.1.10", "192.168.1.11", "192.168.1.12"}, nil),
			registryAddrs: address.NewIPAddressMap([]string{"192.168.1.2"}, nil),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			oldOps := ethernet.DefaultInterfaceOps

			t.Cleanup(func() {
				ethernet.DefaultInterfaceOps = oldOps
			})

			// Prepare fake operations.
			ethernet.DefaultInterfaceOps = &ethernet.InterfaceOps{
				Interfaces: func() ([]*ethernet.Interface, error) {
					return append([]*ethernet.Interface{}, &ethernet.Interface{
						AddrsOp: func() ([]net.Addr, error) {
							var res []net.Addr

							for _, addr := range tc.addrs {
								res = append(res, addr)
							}

							return res, nil
						},

						NameOp: func() string {
							return tc.network
						},

						HardwareAddr: func() net.HardwareAddr {
							res, _ := net.ParseMAC(tc.macAddr)
							return res
						},
					}), nil
				},
			}

			ifaces, err := ethernet.Interfaces()
			if err != nil {
				t.Fatalf("ethernet.Interfaces() failed: %v", err)
			}

			state, err := nicCurrentState(ifaces[0], tc.macAddr)
			if err != nil {
				t.Fatalf("nicCurrentState(%v, %v) failed: %v", ifaces[0], tc.macAddr, err)
			}

			if len(state.presentAddrs) != len(tc.addrs) {
				t.Fatalf("nicCurrentState(%v, %v) returned %v, want %v", ifaces[0], tc.macAddr, state.presentAddrs, tc.addrs)
			}

			if len(state.newAddresses(tc.newAddrs)) != len(tc.newAddrs) {
				t.Errorf("nicCurrentState(%v, %v) returned %v, want %v", ifaces[0], tc.macAddr, state.newAddresses(tc.newAddrs), tc.newAddrs)
			}

			// Fake registry read addresses.
			if tc.registryAddrs != nil {
				state.registryRecordedAddrs = tc.registryAddrs
			}

			if len(state.unwantedAddresses(tc.newAddrs)) != len(tc.registryAddrs) {
				t.Errorf("nicCurrentState(%v) returned %v, want %v", tc.macAddr, state.unwantedAddresses(tc.newAddrs), tc.registryAddrs)
			}
		})
	}

}

func TestManagerSetup(t *testing.T) {
	errNIC0 := errors.New("nic0 addrs failed")
	errNIC1 := errors.New("nic1 add failed")

	newTestInterface := func(addrs []string, addrsErr error) *ethernet.Interface {
		return &ethernet.Interface{
			NameOp:      func() string { return "eth0" },
			DeviceIndex: func() int { return 1 },
			AddrsOp: func() ([]net.Addr, error) {
				if addrsErr != nil {
					return nil, addrsErr
				}
				var res []net.Addr
				for _, addr := range addrs {
					res = append(res, mocking.TestAddr{Addr: addr, NetworkName: "eth0"})
				}
				return res, nil
			},
		}
	}

	tests := []struct {
		name         string
		nics         []*nic.Configuration
		addErr       error
		wantErr      bool
		wantJoined   []error
		wantAddCount int
	}{
		{
			name: "nil_interface_non_fatal",
			nics: []*nic.Configuration{
				{
					MacAddr: "00:00:5e:00:53:01",
					ExtraAddresses: &address.ExtraAddresses{
						ForwardedIPs: address.NewIPAddressMap([]string{"192.0.2.10/32"}, nil),
					},
				},
			},
			wantErr: false,
		},
		{
			name: "returns_joined_nic_errors_and_continues",
			nics: []*nic.Configuration{
				{
					Index:     0,
					MacAddr:   "00:00:5e:00:53:01",
					Interface: newTestInterface(nil, errNIC0),
					ExtraAddresses: &address.ExtraAddresses{
						ForwardedIPs: address.NewIPAddressMap([]string{"192.0.2.10/32"}, nil),
					},
				},
				{
					Index:     1,
					MacAddr:   "00:00:5e:00:53:02",
					Interface: newTestInterface([]string{"192.0.2.1/24"}, nil),
					ExtraAddresses: &address.ExtraAddresses{
						ForwardedIPs: address.NewIPAddressMap([]string{"192.0.2.11/32"}, nil),
					},
				},
			},
			addErr:       errNIC1,
			wantErr:      true,
			wantJoined:   []error{errNIC0, errNIC1},
			wantAddCount: 1,
		},
		{
			name: "all_nics_succeed",
			nics: []*nic.Configuration{
				{
					MacAddr:   "00:00:5e:00:53:01",
					Interface: newTestInterface([]string{"192.0.2.1/24"}, nil),
					ExtraAddresses: &address.ExtraAddresses{
						ForwardedIPs: address.NewIPAddressMap([]string{"192.0.2.10/32"}, nil),
					},
				},
			},
			wantErr:      false,
			wantAddCount: 1,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			setupWindowsNICMocks(t)

			addCalls := 0
			addUnicastIP = func(_ *address.IPAddr, _ uint32) error {
				addCalls++
				return tc.addErr
			}
			readRegistryMulti = func(_, _ string) ([]string, error) {
				return nil, syscall.ERROR_FILE_NOT_FOUND
			}
			writeRegistryMulti = func(_, _ string, _ []string) error {
				return nil
			}

			err := managerSetup(t.Context(), tc.nics, networkChanged{})
			if (err != nil) != tc.wantErr {
				t.Fatalf("managerSetup(%s) error = %v, wantErr %t", tc.name, err, tc.wantErr)
			}
			for _, wantErr := range tc.wantJoined {
				if !errors.Is(err, wantErr) {
					t.Errorf("managerSetup(%s) error = %v, want errors.Is(..., %v)", tc.name, err, wantErr)
				}
			}
			if addCalls != tc.wantAddCount {
				t.Errorf("managerSetup(%s) addUnicastIP calls = %d, want %d", tc.name, addCalls, tc.wantAddCount)
			}
		})
	}
}

func TestNICSetup(t *testing.T) {
	const (
		testMAC       = "00:00:5e:00:53:01"
		testLegacyMAC = "00005e005301"
	)

	errDelete := errors.New("delete unicast failed")
	errWrite := errors.New("registry write failed")
	errLegacyDel := errors.New("legacy delete failed")

	tests := []struct {
		name              string
		presentAddrs      []string
		registryAddrs     []string
		legacyAddrs       []string
		wantedForwarded   []string
		deleteErr         error
		writeErr          error
		legacyDeleteErr   error
		wantErr           error
		wantAdded         []string
		wantDeleted       []string
		wantRegistry      []string
		wantLegacyDelKey  string
		wantLegacyDelName string
		wantWriteCalled   bool
	}{
		{
			name:            "adds_missing_vip_and_updates_registry",
			presentAddrs:    []string{"192.0.2.1/24"},
			registryAddrs:   []string{"192.0.2.10"},
			wantedForwarded: []string{"192.0.2.10/32"},
			wantAdded:       []string{"192.0.2.10"},
			wantRegistry:    []string{"192.0.2.10"},
			wantWriteCalled: true,
		},
		{
			name:          "removes_present_unwanted_vip_and_updates_registry",
			presentAddrs:  []string{"192.0.2.1/24", "192.0.2.10/32", "192.0.2.11/32"},
			registryAddrs: []string{"192.0.2.10", "192.0.2.11"},
			wantedForwarded: []string{
				"192.0.2.11/32",
			},
			wantDeleted:     []string{"192.0.2.10"},
			wantRegistry:    []string{"192.0.2.11"},
			wantWriteCalled: true,
		},
		{
			name:            "cleans_stale_registry_when_ip_already_absent",
			presentAddrs:    []string{"192.0.2.1/24"},
			registryAddrs:   []string{"192.0.2.10"},
			wantDeleted:     nil,
			wantRegistry:    nil,
			wantWriteCalled: true,
		},
		{
			name:            "records_already_present_wanted_vip_in_registry",
			presentAddrs:    []string{"192.0.2.1/24", "192.0.2.10/32"},
			wantedForwarded: []string{"192.0.2.10/32"},
			wantAdded:       nil,
			wantRegistry:    []string{"192.0.2.10"},
			wantWriteCalled: true,
		},
		{
			name:            "propagates_delete_unicast_ip_error",
			presentAddrs:    []string{"192.0.2.1/24", "192.0.2.10/32"},
			registryAddrs:   []string{"192.0.2.10"},
			deleteErr:       errDelete,
			wantErr:         errDelete,
			wantDeleted:     []string{"192.0.2.10"},
			wantWriteCalled: false,
		},
		{
			name:            "propagates_registry_write_error_without_deleting_legacy",
			presentAddrs:    []string{"192.0.2.1/24"},
			legacyAddrs:     []string{"192.0.2.10"},
			wantedForwarded: []string{"192.0.2.10/32"},
			writeErr:        errWrite,
			wantErr:         errWrite,
			wantAdded:       []string{"192.0.2.10"},
			wantRegistry:    []string{"192.0.2.10"},
			wantWriteCalled: true,
		},
		{
			name:              "migrates_legacy_colonless_registry_value",
			presentAddrs:      []string{"192.0.2.1/24", "192.0.2.10/32"},
			legacyAddrs:       []string{"192.0.2.10"},
			wantedForwarded:   []string{"192.0.2.10/32"},
			wantRegistry:      []string{"192.0.2.10"},
			wantLegacyDelKey:  registryAddressKey,
			wantLegacyDelName: testLegacyMAC,
			wantWriteCalled:   true,
		},
		{
			name:              "propagates_legacy_registry_delete_error",
			presentAddrs:      []string{"192.0.2.1/24", "192.0.2.10/32"},
			legacyAddrs:       []string{"192.0.2.10"},
			wantedForwarded:   []string{"192.0.2.10/32"},
			legacyDeleteErr:   errLegacyDel,
			wantErr:           errLegacyDel,
			wantRegistry:      []string{"192.0.2.10"},
			wantLegacyDelKey:  registryAddressKey,
			wantLegacyDelName: testLegacyMAC,
			wantWriteCalled:   true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			setupWindowsNICMocks(t)

			var gotAdded, gotDeleted, gotRegistry []string
			var gotLegacyDelKey, gotLegacyDelName string
			writeCalled := false

			addUnicastIP = func(ip *address.IPAddr, _ uint32) error {
				gotAdded = append(gotAdded, ip.String())
				return nil
			}
			deleteUnicastIP = func(ip *address.IPAddr, _ uint32) error {
				gotDeleted = append(gotDeleted, ip.String())
				return tc.deleteErr
			}
			readRegistryMulti = func(_, name string) ([]string, error) {
				if name == testMAC && tc.registryAddrs != nil {
					return tc.registryAddrs, nil
				}
				if name == testLegacyMAC && tc.legacyAddrs != nil {
					return tc.legacyAddrs, nil
				}
				return nil, syscall.ERROR_FILE_NOT_FOUND
			}
			deleteRegistryValue = func(key, name string) error {
				if tc.legacyAddrs != nil {
					gotLegacyDelKey = key
					gotLegacyDelName = name
					return tc.legacyDeleteErr
				}
				return syscall.ERROR_FILE_NOT_FOUND
			}
			writeRegistryMulti = func(_, _ string, value []string) error {
				writeCalled = true
				gotRegistry = append([]string(nil), value...)
				return tc.writeErr
			}

			nicConfig := &nic.Configuration{
				MacAddr: testMAC,
				Interface: &ethernet.Interface{
					NameOp:      func() string { return "eth0" },
					DeviceIndex: func() int { return 1 },
					AddrsOp: func() ([]net.Addr, error) {
						var res []net.Addr
						for _, addr := range tc.presentAddrs {
							res = append(res, mocking.TestAddr{Addr: addr, NetworkName: "eth0"})
						}
						return res, nil
					},
				},
				ExtraAddresses: &address.ExtraAddresses{
					ForwardedIPs: address.NewIPAddressMap(tc.wantedForwarded, nil),
				},
			}

			err := nicSetup(nicConfig)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("nicSetup(%s) error = %v, want errors.Is(..., %v)", tc.name, err, tc.wantErr)
				}
			} else if err != nil {
				t.Fatalf("nicSetup(%s) returned unexpected error: %v", tc.name, err)
			}

			slices.Sort(gotAdded)
			slices.Sort(gotDeleted)
			slices.Sort(gotRegistry)
			if diff := cmp.Diff(tc.wantAdded, gotAdded); diff != "" {
				t.Errorf("nicSetup(%s) added IPs diff (-want +got):\n%s", tc.name, diff)
			}
			if diff := cmp.Diff(tc.wantDeleted, gotDeleted); diff != "" {
				t.Errorf("nicSetup(%s) deleted IPs diff (-want +got):\n%s", tc.name, diff)
			}
			if writeCalled != tc.wantWriteCalled {
				t.Errorf("nicSetup(%s) writeRegistryMulti called = %t, want %t", tc.name, writeCalled, tc.wantWriteCalled)
			}
			if diff := cmp.Diff(tc.wantRegistry, gotRegistry); diff != "" {
				t.Errorf("nicSetup(%s) written registry IPs diff (-want +got):\n%s", tc.name, diff)
			}
			if gotLegacyDelKey != tc.wantLegacyDelKey || gotLegacyDelName != tc.wantLegacyDelName {
				t.Errorf("nicSetup(%s) deleteRegistryValue(%q, %q), want (%q, %q)", tc.name, gotLegacyDelKey, gotLegacyDelName, tc.wantLegacyDelKey, tc.wantLegacyDelName)
			}
		})
	}
}

func TestNICSetupSkipsInvalidConfigs(t *testing.T) {
	validIface := &ethernet.Interface{
		NameOp:      func() string { return "eth0" },
		DeviceIndex: func() int { return 1 },
		AddrsOp: func() ([]net.Addr, error) {
			t.Errorf("AddrsOp() unexpectedly called for skipped NIC config")
			return nil, nil
		},
	}
	validExtra := &address.ExtraAddresses{
		ForwardedIPs: address.NewIPAddressMap([]string{"192.0.2.10/32"}, nil),
	}

	tests := []struct {
		name   string
		config *nic.Configuration
	}{
		{
			name:   "nil_config",
			config: nil,
		},
		{
			name: "invalid_config",
			config: &nic.Configuration{
				MacAddr:        "00:00:5e:00:53:01",
				Invalid:        true,
				Interface:      validIface,
				ExtraAddresses: validExtra,
			},
		},
		{
			name: "nil_extra_addresses",
			config: &nic.Configuration{
				MacAddr:        "00:00:5e:00:53:01",
				Interface:      validIface,
				ExtraAddresses: nil,
			},
		},
		{
			name: "nil_interface",
			config: &nic.Configuration{
				MacAddr:        "00:00:5e:00:53:01",
				Interface:      nil,
				ExtraAddresses: validExtra,
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			setupWindowsNICMocks(t)

			addUnicastIP = func(ip *address.IPAddr, _ uint32) error {
				t.Errorf("addUnicastIP(%s) unexpectedly called", ip)
				return nil
			}
			deleteUnicastIP = func(ip *address.IPAddr, _ uint32) error {
				t.Errorf("deleteUnicastIP(%s) unexpectedly called", ip)
				return nil
			}
			readRegistryMulti = func(_, name string) ([]string, error) {
				t.Errorf("readRegistryMulti(%s) unexpectedly called", name)
				return nil, syscall.ERROR_FILE_NOT_FOUND
			}
			writeRegistryMulti = func(_, name string, _ []string) error {
				t.Errorf("writeRegistryMulti(%s) unexpectedly called", name)
				return nil
			}
			deleteRegistryValue = func(_, name string) error {
				t.Errorf("deleteRegistryValue(%s) unexpectedly called", name)
				return syscall.ERROR_FILE_NOT_FOUND
			}

			if err := nicSetup(tc.config); err != nil {
				t.Fatalf("nicSetup(%s) returned unexpected error: %v", tc.name, err)
			}
		})
	}
}

const testWindowsNICMAC = "00:00:5e:00:53:01"

func newTestVIPNICConfig(presentAddrs map[string]bool, wanted []string) *nic.Configuration {
	return &nic.Configuration{
		MacAddr: testWindowsNICMAC,
		Interface: &ethernet.Interface{
			NameOp:      func() string { return "eth0" },
			DeviceIndex: func() int { return 1 },
			AddrsOp: func() ([]net.Addr, error) {
				var res []net.Addr
				for addr := range presentAddrs {
					res = append(res, mocking.TestAddr{Addr: addr, NetworkName: "eth0"})
				}
				return res, nil
			},
		},
		ExtraAddresses: &address.ExtraAddresses{
			ForwardedIPs: address.NewIPAddressMap(wanted, nil),
		},
	}
}

func setupWindowsNICMocks(t *testing.T) {
	t.Helper()
	origAdd := addUnicastIP
	origDel := deleteUnicastIP
	origRead := readRegistryMulti
	origWrite := writeRegistryMulti
	origDelVal := deleteRegistryValue
	t.Cleanup(func() {
		addUnicastIP = origAdd
		deleteUnicastIP = origDel
		readRegistryMulti = origRead
		writeRegistryMulti = origWrite
		deleteRegistryValue = origDelVal
	})
	deleteRegistryValue = func(_, _ string) error {
		return syscall.ERROR_FILE_NOT_FOUND
	}
}

func TestNICSetupPartialAddFailurePersistsBoundVIPAndRetries(t *testing.T) {
	setupWindowsNICMocks(t)

	presentAddrs := map[string]bool{"192.0.2.1/24": true}
	var storedRegistry []string
	var deletedIPs []string
	var firstAddedIP string
	addCalls := 0
	failOnSecondCall := true

	addUnicastIP = func(ip *address.IPAddr, _ uint32) error {
		addCalls++
		if failOnSecondCall && addCalls == 2 {
			return errors.New("transient add failure")
		}
		if firstAddedIP == "" {
			firstAddedIP = ip.String()
		}
		presentAddrs[ip.String()+"/32"] = true
		return nil
	}
	deleteUnicastIP = func(ip *address.IPAddr, _ uint32) error {
		deletedIPs = append(deletedIPs, ip.String())
		delete(presentAddrs, ip.String()+"/32")
		return nil
	}
	readRegistryMulti = func(_, name string) ([]string, error) {
		if name == testWindowsNICMAC && storedRegistry != nil {
			return append([]string(nil), storedRegistry...), nil
		}
		return nil, syscall.ERROR_FILE_NOT_FOUND
	}
	writeRegistryMulti = func(_, _ string, value []string) error {
		storedRegistry = append([]string(nil), value...)
		return nil
	}

	// Pass 1: Regardless of map iteration order, the 1st add succeeds and the 2nd fails.
	// Partial registry persistence must immediately record the 1st bound VIP.
	if err := nicSetup(newTestVIPNICConfig(presentAddrs, []string{"192.0.2.10/32", "192.0.2.11/32"})); err == nil {
		t.Fatalf("nicSetup() pass 1 unexpectedly succeeded, want error")
	}
	if firstAddedIP == "" {
		t.Fatalf("nicSetup() pass 1 firstAddedIP = %q, want non-empty VIP bound before failure", firstAddedIP)
	}
	if diff := cmp.Diff([]string{firstAddedIP}, storedRegistry); diff != "" {
		t.Errorf("nicSetup() pass 1 (partial add failure) stored registry diff (-want +got):\n%s", diff)
	}

	// Pass 2: Retry adds the remaining VIP and records both in the registry.
	failOnSecondCall = false
	if err := nicSetup(newTestVIPNICConfig(presentAddrs, []string{"192.0.2.10/32", "192.0.2.11/32"})); err != nil {
		t.Fatalf("nicSetup() pass 2 failed: %v", err)
	}
	slices.Sort(storedRegistry)
	if diff := cmp.Diff([]string{"192.0.2.10", "192.0.2.11"}, storedRegistry); diff != "" {
		t.Errorf("nicSetup() pass 2 (retry) stored registry diff (-want +got):\n%s", diff)
	}

	// Pass 3: Removing firstAddedIP from metadata deletes it from the NIC (no leak).
	remaining := "192.0.2.11"
	if firstAddedIP == "192.0.2.11" {
		remaining = "192.0.2.10"
	}
	if err := nicSetup(newTestVIPNICConfig(presentAddrs, []string{remaining + "/32"})); err != nil {
		t.Fatalf("nicSetup() pass 3 failed: %v", err)
	}
	if diff := cmp.Diff([]string{firstAddedIP}, deletedIPs); diff != "" {
		t.Errorf("nicSetup() pass 3 (removal) deleted IPs diff (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff([]string{remaining}, storedRegistry); diff != "" {
		t.Errorf("nicSetup() pass 3 (removal) stored registry diff (-want +got):\n%s", diff)
	}
}

func TestNICSetupPartialAddAndWriteFailureBackfillsBoundVIPOnRetry(t *testing.T) {
	setupWindowsNICMocks(t)

	presentAddrs := map[string]bool{"192.0.2.1/24": true}
	var storedRegistry []string
	var deletedIPs []string
	var firstAddedIP string
	addCalls := 0
	failOnSecondCall := true
	failWrite := true

	addUnicastIP = func(ip *address.IPAddr, _ uint32) error {
		addCalls++
		if failOnSecondCall && addCalls == 2 {
			return errors.New("transient add failure")
		}
		if firstAddedIP == "" {
			firstAddedIP = ip.String()
		}
		presentAddrs[ip.String()+"/32"] = true
		return nil
	}
	deleteUnicastIP = func(ip *address.IPAddr, _ uint32) error {
		deletedIPs = append(deletedIPs, ip.String())
		delete(presentAddrs, ip.String()+"/32")
		return nil
	}
	readRegistryMulti = func(_, name string) ([]string, error) {
		if name == testWindowsNICMAC && storedRegistry != nil {
			return append([]string(nil), storedRegistry...), nil
		}
		return nil, syscall.ERROR_FILE_NOT_FOUND
	}
	writeRegistryMulti = func(_, _ string, value []string) error {
		if failWrite {
			return errors.New("transient registry write failure")
		}
		storedRegistry = append([]string(nil), value...)
		return nil
	}

	// Pass 1: 1st VIP binds on NIC, 2nd VIP fails, and partial registry write also fails.
	if err := nicSetup(newTestVIPNICConfig(presentAddrs, []string{"192.0.2.10/32", "192.0.2.11/32"})); err == nil {
		t.Fatalf("nicSetup() pass 1 unexpectedly succeeded, want error")
	}
	if storedRegistry != nil {
		t.Fatalf("nicSetup() pass 1 storedRegistry = %v, want nil when write fails", storedRegistry)
	}

	// Pass 2: Retry must backfill firstAddedIP (already on NIC) and record both VIPs.
	failOnSecondCall = false
	failWrite = false
	if err := nicSetup(newTestVIPNICConfig(presentAddrs, []string{"192.0.2.10/32", "192.0.2.11/32"})); err != nil {
		t.Fatalf("nicSetup() pass 2 failed: %v", err)
	}
	slices.Sort(storedRegistry)
	if diff := cmp.Diff([]string{"192.0.2.10", "192.0.2.11"}, storedRegistry); diff != "" {
		t.Errorf("nicSetup() pass 2 (backfill retry) stored registry diff (-want +got):\n%s", diff)
	}

	// Pass 3: Removing firstAddedIP from metadata deletes it from the NIC (no leak).
	remaining := "192.0.2.11"
	if firstAddedIP == "192.0.2.11" {
		remaining = "192.0.2.10"
	}
	if err := nicSetup(newTestVIPNICConfig(presentAddrs, []string{remaining + "/32"})); err != nil {
		t.Fatalf("nicSetup() pass 3 failed: %v", err)
	}
	if diff := cmp.Diff([]string{firstAddedIP}, deletedIPs); diff != "" {
		t.Errorf("nicSetup() pass 3 (removal) deleted IPs diff (-want +got):\n%s", diff)
	}
}

func TestNICSetupBackfilledBoundVIPPersistsWhenSubsequentAddFails(t *testing.T) {
	setupWindowsNICMocks(t)

	// 192.0.2.10 is already bound on the NIC but absent from the registry;
	// 192.0.2.11 is missing and fails on addUnicastIP.
	presentAddrs := map[string]bool{"192.0.2.1/24": true, "192.0.2.10/32": true}
	var storedRegistry []string

	addUnicastIP = func(_ *address.IPAddr, _ uint32) error {
		return errors.New("transient add failure")
	}
	readRegistryMulti = func(_, _ string) ([]string, error) {
		return nil, syscall.ERROR_FILE_NOT_FOUND
	}
	writeRegistryMulti = func(_, _ string, value []string) error {
		storedRegistry = append([]string(nil), value...)
		return nil
	}

	if err := nicSetup(newTestVIPNICConfig(presentAddrs, []string{"192.0.2.10/32", "192.0.2.11/32"})); err == nil {
		t.Fatalf("nicSetup() unexpectedly succeeded, want error")
	}
	if diff := cmp.Diff([]string{"192.0.2.10"}, storedRegistry); diff != "" {
		t.Errorf("nicSetup() stored registry after backfill and add failure diff (-want +got):\n%s", diff)
	}
}

func TestNICSetupPartialDeleteFailurePersistsRemovedVIP(t *testing.T) {
	setupWindowsNICMocks(t)

	presentAddrs := map[string]bool{
		"192.0.2.1/24":  true,
		"192.0.2.10/32": true,
		"192.0.2.11/32": true,
	}
	storedRegistry := []string{"192.0.2.10", "192.0.2.11"}
	var firstDeletedIP string
	delCalls := 0
	failOnSecondDelete := true

	deleteUnicastIP = func(ip *address.IPAddr, _ uint32) error {
		delCalls++
		if failOnSecondDelete && delCalls == 2 {
			return errors.New("transient delete failure")
		}
		if firstDeletedIP == "" {
			firstDeletedIP = ip.String()
		}
		delete(presentAddrs, ip.String()+"/32")
		return nil
	}
	readRegistryMulti = func(_, name string) ([]string, error) {
		if name == testWindowsNICMAC {
			return append([]string(nil), storedRegistry...), nil
		}
		return nil, syscall.ERROR_FILE_NOT_FOUND
	}
	writeRegistryMulti = func(_, _ string, value []string) error {
		storedRegistry = append([]string(nil), value...)
		return nil
	}

	// Pass 1: 1st delete succeeds, 2nd delete fails; partial persistence must drop firstDeletedIP.
	if err := nicSetup(newTestVIPNICConfig(presentAddrs, nil)); err == nil {
		t.Fatalf("nicSetup() pass 1 unexpectedly succeeded, want error")
	}
	remaining := "192.0.2.11"
	if firstDeletedIP == "192.0.2.11" {
		remaining = "192.0.2.10"
	}
	if diff := cmp.Diff([]string{remaining}, storedRegistry); diff != "" {
		t.Errorf("nicSetup() pass 1 (partial delete failure) stored registry diff (-want +got):\n%s", diff)
	}

	// Pass 2: Retry removes the remaining VIP and clears the registry.
	failOnSecondDelete = false
	if err := nicSetup(newTestVIPNICConfig(presentAddrs, nil)); err != nil {
		t.Fatalf("nicSetup() pass 2 failed: %v", err)
	}
	if len(storedRegistry) != 0 {
		t.Errorf("nicSetup() pass 2 (delete retry) stored registry = %v, want empty", storedRegistry)
	}
}

func TestNICSetupContinuesPastFailuresAndJoinsErrors(t *testing.T) {
	setupWindowsNICMocks(t)

	errAdd := errors.New("transient add failure")
	errWrite := errors.New("transient registry write failure")

	presentAddrs := map[string]bool{
		"192.0.2.1/24":  true,
		"192.0.2.20/32": true,
	}
	var gotAdded, gotDeleted, gotWritten []string
	writeCalls := 0

	addUnicastIP = func(ip *address.IPAddr, _ uint32) error {
		if ip.String() == "192.0.2.10" {
			return errAdd
		}
		gotAdded = append(gotAdded, ip.String())
		presentAddrs[ip.String()+"/32"] = true
		return nil
	}
	deleteUnicastIP = func(ip *address.IPAddr, _ uint32) error {
		gotDeleted = append(gotDeleted, ip.String())
		delete(presentAddrs, ip.String()+"/32")
		return nil
	}
	readRegistryMulti = func(_, name string) ([]string, error) {
		if name == testWindowsNICMAC {
			return []string{"192.0.2.20"}, nil
		}
		return nil, syscall.ERROR_FILE_NOT_FOUND
	}
	writeRegistryMulti = func(_, _ string, value []string) error {
		writeCalls++
		gotWritten = append([]string(nil), value...)
		return errWrite
	}

	err := nicSetup(newTestVIPNICConfig(presentAddrs, []string{"192.0.2.10/32", "192.0.2.11/32"}))
	if !errors.Is(err, errAdd) || !errors.Is(err, errWrite) {
		t.Errorf("nicSetup() error = %v, want joined errors (%v, %v)", err, errAdd, errWrite)
	}
	if diff := cmp.Diff([]string{"192.0.2.11"}, gotAdded); diff != "" {
		t.Errorf("nicSetup() added IPs diff (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff([]string{"192.0.2.20"}, gotDeleted); diff != "" {
		t.Errorf("nicSetup() deleted IPs diff (-want +got):\n%s", diff)
	}
	if writeCalls != 1 {
		t.Errorf("nicSetup() writeRegistryMulti calls = %d, want 1", writeCalls)
	}
	if diff := cmp.Diff([]string{"192.0.2.11"}, gotWritten); diff != "" {
		t.Errorf("nicSetup() written registry IPs diff (-want +got):\n%s", diff)
	}
}

func TestNICSetupDeletesNon32BoundVIP(t *testing.T) {
	setupWindowsNICMocks(t)

	var gotDeleted, gotWritten []string
	deleteUnicastIP = func(ip *address.IPAddr, _ uint32) error {
		gotDeleted = append(gotDeleted, ip.String())
		return nil
	}
	readRegistryMulti = func(_, name string) ([]string, error) {
		if name == testWindowsNICMAC {
			return []string{"192.0.2.10"}, nil
		}
		return nil, syscall.ERROR_FILE_NOT_FOUND
	}
	writeRegistryMulti = func(_, _ string, value []string) error {
		gotWritten = append([]string(nil), value...)
		return nil
	}

	nicConfig := &nic.Configuration{
		MacAddr: testWindowsNICMAC,
		Interface: &ethernet.Interface{
			NameOp:      func() string { return "eth0" },
			DeviceIndex: func() int { return 1 },
			AddrsOp: func() ([]net.Addr, error) {
				return []net.Addr{
					&net.IPNet{IP: net.ParseIP("192.0.2.1"), Mask: net.CIDRMask(24, 32)},
					&net.IPNet{IP: net.ParseIP("192.0.2.10"), Mask: net.CIDRMask(24, 32)},
				}, nil
			},
		},
		ExtraAddresses: &address.ExtraAddresses{},
	}

	if err := nicSetup(nicConfig); err != nil {
		t.Fatalf("nicSetup() returned unexpected error: %v", err)
	}
	if diff := cmp.Diff([]string{"192.0.2.10"}, gotDeleted); diff != "" {
		t.Errorf("nicSetup() deleted IPs diff (-want +got):\n%s", diff)
	}
	if len(gotWritten) != 0 {
		t.Errorf("nicSetup() written registry IPs = %v, want empty", gotWritten)
	}
}

func TestNICSetupWantedCIDR(t *testing.T) {
	tests := []struct {
		name          string
		presentAddrs  []string
		registryAddrs []string
		wanted        []string
		wantDeleted   []string
		wantRegistry  []string
	}{
		{
			name:          "keeps_recorded_ipv6_cidr",
			presentAddrs:  []string{"2001:db8::/96"},
			registryAddrs: []string{"2001:db8::/96"},
			wanted:        []string{"2001:db8::/96"},
			wantRegistry:  []string{"2001:db8::/96"},
		},
		{
			name:         "records_bound_ipv6_cidr",
			presentAddrs: []string{"2001:db8::/96"},
			wanted:       []string{"2001:db8::/96"},
			wantRegistry: []string{"2001:db8::/96"},
		},
		{
			name:          "keeps_ipv6_when_prefix_length_changes",
			presentAddrs:  []string{"2001:db8::/96"},
			registryAddrs: []string{"2001:db8::/96"},
			wanted:        []string{"2001:db8::/64"},
			wantRegistry:  []string{"2001:db8::/64"},
		},
		{
			name:          "keeps_ipv4_when_prefix_length_changes",
			presentAddrs:  []string{"192.0.2.0/24"},
			registryAddrs: []string{"192.0.2.0/24"},
			wanted:        []string{"192.0.2.0/32"},
			wantRegistry:  []string{"192.0.2.0"},
		},
		{
			name:          "deletes_unwanted_ip_when_another_prefix_length_changes",
			presentAddrs:  []string{"2001:db8::/96", "2001:db8:1::/96"},
			registryAddrs: []string{"2001:db8::/96", "2001:db8:1::/96"},
			wanted:        []string{"2001:db8::/64"},
			wantDeleted:   []string{"2001:db8:1::/96"},
			wantRegistry:  []string{"2001:db8::/64"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			setupWindowsNICMocks(t)

			var presentAddrs []net.Addr
			for _, cidr := range tc.presentAddrs {
				ip, ipNet, err := net.ParseCIDR(cidr)
				if err != nil {
					t.Fatalf("net.ParseCIDR(%q) failed: %v", cidr, err)
				}
				presentAddrs = append(presentAddrs, &net.IPNet{IP: ip, Mask: ipNet.Mask})
			}

			var gotAdded, gotDeleted, gotRegistry []string
			addUnicastIP = func(ip *address.IPAddr, _ uint32) error {
				gotAdded = append(gotAdded, ip.String())
				return nil
			}
			deleteUnicastIP = func(ip *address.IPAddr, _ uint32) error {
				gotDeleted = append(gotDeleted, ip.String())
				return nil
			}
			readRegistryMulti = func(_, name string) ([]string, error) {
				if name == testWindowsNICMAC && tc.registryAddrs != nil {
					return tc.registryAddrs, nil
				}
				return nil, syscall.ERROR_FILE_NOT_FOUND
			}
			writeRegistryMulti = func(_, _ string, value []string) error {
				gotRegistry = append([]string(nil), value...)
				return nil
			}

			nicConfig := newTestVIPNICConfig(nil, tc.wanted)
			nicConfig.Interface.AddrsOp = func() ([]net.Addr, error) { return presentAddrs, nil }

			if err := nicSetup(nicConfig); err != nil {
				t.Fatalf("nicSetup(%s) returned unexpected error: %v", tc.name, err)
			}
			if len(gotAdded) != 0 {
				t.Errorf("nicSetup(%s) added IPs = %v, want none", tc.name, gotAdded)
			}
			if diff := cmp.Diff(tc.wantDeleted, gotDeleted); diff != "" {
				t.Errorf("nicSetup(%s) deleted IPs diff (-want +got):\n%s", tc.name, diff)
			}
			if diff := cmp.Diff(tc.wantRegistry, gotRegistry); diff != "" {
				t.Errorf("nicSetup(%s) written registry IPs diff (-want +got):\n%s", tc.name, diff)
			}
		})
	}
}
