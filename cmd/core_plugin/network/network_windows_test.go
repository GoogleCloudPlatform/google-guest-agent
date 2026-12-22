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
	"context"
	"errors"
	"net"
	"slices"
	"syscall"
	"testing"

	"github.com/GoogleCloudPlatform/google-guest-agent/internal/cfg"
	"github.com/GoogleCloudPlatform/google-guest-agent/internal/events"
	"github.com/GoogleCloudPlatform/google-guest-agent/internal/metadata"
	"github.com/GoogleCloudPlatform/google-guest-agent/internal/mocking"
	"github.com/GoogleCloudPlatform/google-guest-agent/internal/network/address"
	"github.com/GoogleCloudPlatform/google-guest-agent/internal/network/ethernet"
	"github.com/GoogleCloudPlatform/google-guest-agent/internal/network/nic"
	"github.com/google/go-cmp/cmp"
)

// We don't test for a change because MissingRoutes is not implemented on windows.
func TestRouteChanged(t *testing.T) {
	if err := cfg.Load(nil); err != nil {
		t.Fatalf("Load(nil) returned an unexpected error: %v", err)
	}

	nicConfigs := []*nic.Configuration{
		{
			Interface: &ethernet.Interface{
				NameOp: func() string { return "eth0" },
			},
			ExtraAddresses: &address.ExtraAddresses{},
		},
	}

	mod := &module{}
	got := mod.routeChanged(context.Background(), nicConfigs)
	if got {
		t.Errorf("routeChanged(%v) = %t, want false", nicConfigs, got)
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
		return nil, syscall.ERROR_FILE_NOT_FOUND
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
		t.Fatalf("poll 1 metadataSubscriber(%q) = (renew=%t, noop=%t, err=%v), want (true, false, non-nil)", metadata.LongpollEvent, renew, noop, err)
	}
	if !mod.failedConfiguration {
		t.Fatalf("poll 1 mod.failedConfiguration = false, want true")
	}

	// Poll 2 (same unchanged metadata): retry runs and binds the VIP.
	*addErr = nil
	renew, noop, err = mod.metadataSubscriber(t.Context(), metadata.LongpollEvent, nil, ev)
	if !renew || noop || err != nil {
		t.Fatalf("poll 2 metadataSubscriber(%q) = (renew=%t, noop=%t, err=%v), want (true, false, nil)", metadata.LongpollEvent, renew, noop, err)
	}
	if mod.failedConfiguration {
		t.Errorf("poll 2 metadataSubscriber(%q) mod.failedConfiguration = true, want false", metadata.LongpollEvent)
	}
	if !presentAddrs[testWindowsRetryVIP+"/32"] {
		t.Errorf("poll 2 metadataSubscriber(%q) presentAddrs = %v, want %q present", metadata.LongpollEvent, presentAddrs, testWindowsRetryVIP+"/32")
	}
	slices.Sort(registryByMAC[testWindowsRetryMAC])
	if diff := cmp.Diff([]string{testWindowsRetryVIP}, registryByMAC[testWindowsRetryMAC]); diff != "" {
		t.Errorf("poll 2 metadataSubscriber(%q) registry[%q] diff (-want +got):\n%s", metadata.LongpollEvent, testWindowsRetryMAC, diff)
	}

	// Poll 3 (same unchanged metadata): steady state is a no-op.
	renew, noop, err = mod.metadataSubscriber(t.Context(), metadata.LongpollEvent, nil, ev)
	if !renew || !noop || err != nil {
		t.Fatalf("poll 3 metadataSubscriber(%q) = (renew=%t, noop=%t, err=%v), want (true, true, nil)", metadata.LongpollEvent, renew, noop, err)
	}
}
