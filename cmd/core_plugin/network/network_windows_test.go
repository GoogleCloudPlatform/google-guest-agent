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
	"testing"

	"github.com/GoogleCloudPlatform/google-guest-agent/internal/cfg"
	"github.com/GoogleCloudPlatform/google-guest-agent/internal/events"
	"github.com/GoogleCloudPlatform/google-guest-agent/internal/metadata"
	"github.com/GoogleCloudPlatform/google-guest-agent/internal/mocking"
	"github.com/GoogleCloudPlatform/google-guest-agent/internal/network/address"
	"github.com/GoogleCloudPlatform/google-guest-agent/internal/network/ethernet"
	"github.com/GoogleCloudPlatform/google-guest-agent/internal/network/nic"
	"github.com/google/go-cmp/cmp"
	"golang.org/x/sys/windows/registry"
)

func TestRouteChanged(t *testing.T) {
	if err := cfg.Load(nil); err != nil {
		t.Fatalf("cfg.Load(nil) returned an unexpected error: %v", err)
	}

	const (
		testMAC  = "00:00:5e:00:53:01"
		testMAC2 = "00:00:5e:00:53:02"
	)
	newTestInterface := func(addrs []string, addrsErr error) *ethernet.Interface {
		return &ethernet.Interface{
			NameOp: func() string { return "eth0" },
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
		name          string
		nicConfigs    []*nic.Configuration
		registryByMAC map[string][]string
		registryErr   error
		want          bool
	}{
		{
			name: "steady_state",
			nicConfigs: []*nic.Configuration{
				{
					MacAddr:   testMAC,
					Interface: newTestInterface([]string{"192.0.2.1/24", "192.0.2.10/32", "192.0.2.11/32"}, nil),
					ExtraAddresses: &address.ExtraAddresses{
						ForwardedIPs:      address.NewIPAddressMap([]string{"192.0.2.10/32"}, nil),
						TargetInstanceIPs: address.NewIPAddressMap([]string{"192.0.2.11/32"}, nil),
					},
				},
			},
			registryByMAC: map[string][]string{testMAC: {"192.0.2.10", "192.0.2.11"}},
			want:          false,
		},
		{
			name: "missing_forwarded_ip_drift",
			nicConfigs: []*nic.Configuration{
				{
					MacAddr:   testMAC,
					Interface: newTestInterface([]string{"192.0.2.1/24"}, nil),
					ExtraAddresses: &address.ExtraAddresses{
						ForwardedIPs: address.NewIPAddressMap([]string{"192.0.2.10/32"}, nil),
					},
				},
			},
			registryByMAC: map[string][]string{testMAC: {"192.0.2.10"}},
			want:          true,
		},
		{
			name: "missing_target_instance_ip_drift",
			nicConfigs: []*nic.Configuration{
				{
					MacAddr:   testMAC,
					Interface: newTestInterface([]string{"192.0.2.1/24"}, nil),
					ExtraAddresses: &address.ExtraAddresses{
						TargetInstanceIPs: address.NewIPAddressMap([]string{"192.0.2.11/32"}, nil),
					},
				},
			},
			want: true,
		},
		{
			name: "stale_registry_ip_drift",
			nicConfigs: []*nic.Configuration{
				{
					MacAddr:        testMAC,
					Interface:      newTestInterface([]string{"192.0.2.1/24"}, nil),
					ExtraAddresses: &address.ExtraAddresses{},
				},
			},
			registryByMAC: map[string][]string{testMAC: {"192.0.2.10"}},
			want:          true,
		},
		{
			name: "missing_registry_entry_for_bound_vip_drift",
			nicConfigs: []*nic.Configuration{
				{
					MacAddr:   testMAC,
					Interface: newTestInterface([]string{"192.0.2.1/24", "192.0.2.10/32"}, nil),
					ExtraAddresses: &address.ExtraAddresses{
						ForwardedIPs: address.NewIPAddressMap([]string{"192.0.2.10/32"}, nil),
					},
				},
			},
			want: true,
		},
		{
			name: "ip_aliases_ignored",
			nicConfigs: []*nic.Configuration{
				{
					MacAddr:   testMAC,
					Interface: newTestInterface([]string{"192.0.2.1/24"}, nil),
					ExtraAddresses: &address.ExtraAddresses{
						IPAliases: address.NewIPAddressMap([]string{"198.51.100.0/24"}, nil),
					},
				},
			},
			want: false,
		},
		{
			name: "nil_interface_skipped",
			nicConfigs: []*nic.Configuration{
				{
					MacAddr: testMAC,
					ExtraAddresses: &address.ExtraAddresses{
						ForwardedIPs: address.NewIPAddressMap([]string{"192.0.2.10/32"}, nil),
					},
				},
			},
			want: false,
		},
		{
			name: "invalid_nic_skipped",
			nicConfigs: []*nic.Configuration{
				{
					Invalid:   true,
					MacAddr:   testMAC,
					Interface: newTestInterface([]string{"192.0.2.1/24"}, nil),
					ExtraAddresses: &address.ExtraAddresses{
						ForwardedIPs: address.NewIPAddressMap([]string{"192.0.2.10/32"}, nil),
					},
				},
			},
			want: false,
		},
		{
			name: "addrs_error_triggers_retry",
			nicConfigs: []*nic.Configuration{
				{
					MacAddr:        testMAC,
					Interface:      newTestInterface(nil, errors.New("interface query failed")),
					ExtraAddresses: &address.ExtraAddresses{},
				},
			},
			want: true,
		},
		{
			name: "registry_read_error_triggers_retry",
			nicConfigs: []*nic.Configuration{
				{
					MacAddr:        testMAC,
					Interface:      newTestInterface([]string{"192.0.2.1/24"}, nil),
					ExtraAddresses: &address.ExtraAddresses{},
				},
			},
			registryErr: errors.New("registry read failed"),
			want:        true,
		},
		{
			name: "non_32_bound_vip_not_treated_as_missing",
			nicConfigs: []*nic.Configuration{
				{
					MacAddr:   testMAC,
					Interface: newTestInterface([]string{"192.0.2.1/24", "192.0.2.10/24"}, nil),
					ExtraAddresses: &address.ExtraAddresses{
						ForwardedIPs: address.NewIPAddressMap([]string{"192.0.2.10/32"}, nil),
					},
				},
			},
			registryByMAC: map[string][]string{testMAC: {"192.0.2.10"}},
			want:          false,
		},
		{
			name: "primary_subnet_does_not_collide_with_wanted_cidr",
			nicConfigs: []*nic.Configuration{
				{
					MacAddr:   testMAC,
					Interface: newTestInterface([]string{"192.0.2.1/24"}, nil),
					ExtraAddresses: &address.ExtraAddresses{
						ForwardedIPs: address.NewIPAddressMap([]string{"192.0.2.0/24"}, nil),
					},
				},
			},
			registryByMAC: map[string][]string{testMAC: {"192.0.2.0/24"}},
			want:          true,
		},
		{
			name: "multi_nic_drift_on_second_nic",
			nicConfigs: []*nic.Configuration{
				{
					MacAddr:   testMAC,
					Interface: newTestInterface([]string{"192.0.2.1/24", "192.0.2.10/32"}, nil),
					ExtraAddresses: &address.ExtraAddresses{
						ForwardedIPs: address.NewIPAddressMap([]string{"192.0.2.10/32"}, nil),
					},
				},
				{
					MacAddr:   testMAC2,
					Interface: newTestInterface([]string{"192.0.2.2/24"}, nil),
					ExtraAddresses: &address.ExtraAddresses{
						ForwardedIPs: address.NewIPAddressMap([]string{"192.0.2.20/32"}, nil),
					},
				},
			},
			registryByMAC: map[string][]string{testMAC: {"192.0.2.10"}},
			want:          true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			origReadRegistryMulti := readRegistryMulti
			t.Cleanup(func() { readRegistryMulti = origReadRegistryMulti })
			readRegistryMulti = func(_, name string) ([]string, error) {
				if tc.registryErr != nil {
					return nil, tc.registryErr
				}
				if addrs, ok := tc.registryByMAC[name]; ok {
					return addrs, nil
				}
				return nil, registry.ErrNotExist
			}

			mod := &module{}
			got := mod.routeChanged(t.Context(), tc.nicConfigs)
			if got != tc.want {
				t.Errorf("routeChanged() for %q = %t, want %t", tc.name, got, tc.want)
			}
		})
	}
}

const (
	testWindowsRetryMAC = "00:00:5e:00:53:01"
	testWindowsRetryVIP = "192.0.2.10"
	testWindowsRetryMDS = `{"instance":{"networkInterfaces":[{"mac":"00:00:5e:00:53:01","forwardedIps":["192.0.2.10"]}]}}`
)

func setupWindowsMetadataTestEnv(t *testing.T) (*metadata.Descriptor, map[string]bool, map[string][]string, *error) {
	t.Helper()
	if err := cfg.Load(nil); err != nil {
		t.Fatalf("cfg.Load(nil) returned an unexpected error: %v", err)
	}
	cfg.Retrieve().WSFC = &cfg.WSFC{Enable: false}

	mds, err := metadata.UnmarshalDescriptor(testWindowsRetryMDS)
	if err != nil {
		t.Fatalf("metadata.UnmarshalDescriptor() failed: %v", err)
	}

	presentAddrs := map[string]bool{"192.0.2.1/24": true}
	registryByMAC := map[string][]string{}
	var curAddErr error
	addErr := &curAddErr

	origOps := ethernet.DefaultInterfaceOps
	origAdd := addUnicastIP
	origDel := deleteUnicastIP
	origRead := readRegistryMulti
	origWrite := writeRegistryMulti
	origDelVal := deleteRegistryValue
	t.Cleanup(func() {
		ethernet.DefaultInterfaceOps = origOps
		addUnicastIP = origAdd
		deleteUnicastIP = origDel
		readRegistryMulti = origRead
		writeRegistryMulti = origWrite
		deleteRegistryValue = origDelVal
	})

	mac, err := net.ParseMAC(testWindowsRetryMAC)
	if err != nil {
		t.Fatalf("net.ParseMAC(%q) failed: %v", testWindowsRetryMAC, err)
	}
	ethernet.DefaultInterfaceOps = &ethernet.InterfaceOps{
		Interfaces: func() ([]*ethernet.Interface, error) {
			return []*ethernet.Interface{
				{
					NameOp:       func() string { return "Ethernet" },
					DeviceIndex:  func() int { return 1 },
					HardwareAddr: func() net.HardwareAddr { return mac },
					AddrsOp: func() ([]net.Addr, error) {
						var res []net.Addr
						for addr := range presentAddrs {
							res = append(res, mocking.TestAddr{Addr: addr, NetworkName: "Ethernet"})
						}
						return res, nil
					},
				},
			}, nil
		},
	}
	addUnicastIP = func(ip *address.IPAddr, _ uint32) error {
		if *addErr != nil {
			return *addErr
		}
		presentAddrs[ip.String()+"/32"] = true
		return nil
	}
	deleteUnicastIP = func(ip *address.IPAddr, _ uint32) error {
		delete(presentAddrs, ip.String()+"/32")
		return nil
	}
	readRegistryMulti = func(_, name string) ([]string, error) {
		if vals, ok := registryByMAC[name]; ok {
			return append([]string(nil), vals...), nil
		}
		return nil, registry.ErrNotExist
	}
	writeRegistryMulti = func(_, name string, value []string) error {
		registryByMAC[name] = append([]string(nil), value...)
		return nil
	}
	deleteRegistryValue = func(_, name string) error {
		delete(registryByMAC, name)
		return nil
	}
	return mds, presentAddrs, registryByMAC, addErr
}

func TestNetworkSetupTransientFailureRetriesOnUnchangedMetadataPoll(t *testing.T) {
	mds, presentAddrs, registryByMAC, addErr := setupWindowsMetadataTestEnv(t)
	*addErr = errors.New("transient CreateUnicastIpAddressEntry failure")

	mod := &module{}
	ev := &events.EventData{Data: mds}

	// Poll 1: initial setup fails and marks failedConfiguration = true.
	renew, noop, err := mod.metadataSubscriber(t.Context(), metadata.LongpollEvent, nil, ev)
	if !renew || noop || err == nil {
		t.Fatalf("poll 1 metadataSubscriber() = (renew=%t, noop=%t, err=%v), want (true, false, non-nil)", renew, noop, err)
	}
	if !mod.failedConfiguration {
		t.Fatalf("poll 1 mod.failedConfiguration = false, want true")
	}

	// Poll 2 (same unchanged metadata): retry runs and binds the VIP.
	*addErr = nil
	renew, noop, err = mod.metadataSubscriber(t.Context(), metadata.LongpollEvent, nil, ev)
	if !renew || noop || err != nil {
		t.Fatalf("poll 2 metadataSubscriber() = (renew=%t, noop=%t, err=%v), want (true, false, nil)", renew, noop, err)
	}
	if mod.failedConfiguration {
		t.Fatalf("poll 2 mod.failedConfiguration = true, want false")
	}
	if !presentAddrs[testWindowsRetryVIP+"/32"] {
		t.Errorf("poll 2 metadataSubscriber(%q) presentAddrs = %v, want %q present", metadata.LongpollEvent, presentAddrs, testWindowsRetryVIP+"/32")
	}
	slices.Sort(registryByMAC[testWindowsRetryMAC])
	if diff := cmp.Diff([]string{testWindowsRetryVIP}, registryByMAC[testWindowsRetryMAC]); diff != "" {
		t.Errorf("poll 2 registry diff (-want +got):\n%s", diff)
	}

	// Poll 3 (same unchanged metadata): steady state is a no-op.
	renew, noop, err = mod.metadataSubscriber(t.Context(), metadata.LongpollEvent, nil, ev)
	if !renew || !noop || err != nil {
		t.Fatalf("poll 3 metadataSubscriber() = (renew=%t, noop=%t, err=%v), want (true, true, nil)", renew, noop, err)
	}
}

func TestNetworkSetupWipedVIPDetectedAndReboundOnUnchangedMetadataPoll(t *testing.T) {
	mds, presentAddrs, registryByMAC, _ := setupWindowsMetadataTestEnv(t)

	mod := &module{}
	ev := &events.EventData{Data: mds}

	// Poll 1: startup binds the VIP.
	if _, noop, err := mod.metadataSubscriber(t.Context(), metadata.LongpollEvent, nil, ev); err != nil || noop {
		t.Fatalf("poll 1 metadataSubscriber() = (noop=%t, err=%v), want (false, nil)", noop, err)
	}
	if !presentAddrs[testWindowsRetryVIP+"/32"] {
		t.Fatalf("poll 1 metadataSubscriber(%q) presentAddrs = %v, want %q present", metadata.LongpollEvent, presentAddrs, testWindowsRetryVIP+"/32")
	}

	// Poll 2 (unchanged metadata): steady state is a no-op.
	if _, noop, err := mod.metadataSubscriber(t.Context(), metadata.LongpollEvent, nil, ev); err != nil || !noop {
		t.Fatalf("poll 2 metadataSubscriber() = (noop=%t, err=%v), want (true, nil)", noop, err)
	}

	// Simulate in-guest IPv4/gVNIC reset wiping the VIP while metadata stays unchanged.
	delete(presentAddrs, testWindowsRetryVIP+"/32")

	// Poll 3 (unchanged metadata): drift detection triggers setup and re-binds the VIP.
	if _, noop, err := mod.metadataSubscriber(t.Context(), metadata.LongpollEvent, nil, ev); err != nil || noop {
		t.Fatalf("poll 3 metadataSubscriber() = (noop=%t, err=%v), want (false, nil)", noop, err)
	}
	if !presentAddrs[testWindowsRetryVIP+"/32"] {
		t.Errorf("poll 3 metadataSubscriber(%q) presentAddrs = %v, want %q present", metadata.LongpollEvent, presentAddrs, testWindowsRetryVIP+"/32")
	}
	if diff := cmp.Diff([]string{testWindowsRetryVIP}, registryByMAC[testWindowsRetryMAC]); diff != "" {
		t.Errorf("poll 3 registry diff (-want +got):\n%s", diff)
	}

	// Poll 4 (unchanged metadata): back to steady state no-op.
	if _, noop, err := mod.metadataSubscriber(t.Context(), metadata.LongpollEvent, nil, ev); err != nil || !noop {
		t.Fatalf("poll 4 metadataSubscriber() = (noop=%t, err=%v), want (true, nil)", noop, err)
	}
}
