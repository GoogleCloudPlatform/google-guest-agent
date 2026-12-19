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

//go:build linux

package network

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/GoogleCloudPlatform/google-guest-agent/internal/cfg"
	"github.com/GoogleCloudPlatform/google-guest-agent/internal/metadata"
	"github.com/GoogleCloudPlatform/google-guest-agent/internal/network/address"
	"github.com/GoogleCloudPlatform/google-guest-agent/internal/network/ethernet"
	"github.com/GoogleCloudPlatform/google-guest-agent/internal/network/nic"
	"github.com/GoogleCloudPlatform/google-guest-agent/internal/run"
)

type testRunner struct {
	hasExtraRoutes bool
}

func (tr testRunner) WithContext(ctx context.Context, opts run.Options) (*run.Result, error) {
	var out string
	if tr.hasExtraRoutes {
		out = "local 10.128.0.23 dev eth0 proto 66 scope host\nlocal 10.0.0.1/23 dev eth0 proto 66 scope host\n"
	}
	return &run.Result{Output: out}, nil
}

func TestRouteChanged(t *testing.T) {
	if err := cfg.Load(nil); err != nil {
		t.Fatalf("Load(nil) returned an unexpected error: %v", err)
	}

	desc, err := metadata.UnmarshalDescriptor(`{
	"instance": {
		"networkInterfaces": [
      {
			  "mac": "00:00:00:00:00:01",
        "forwardedIps": [
          "10.128.0.23/32",
					"10.0.0.1/23"
        ]
      }
    ]
	}
}`)
	if err != nil {
		t.Fatalf("UnmarshalDescriptor() returned an unexpected error: %v", err)
	}

	tests := []struct {
		name           string
		nicConfigs     []*nic.Configuration
		hasExtraRoutes bool
		want           bool
	}{
		{
			name: "no-change-empty-extra-addresses",
			nicConfigs: []*nic.Configuration{
				{
					Interface: &ethernet.Interface{
						NameOp: func() string { return "eth0" },
					},
					ExtraAddresses: &address.ExtraAddresses{},
				},
			},
			want: false,
		},
		{
			name: "no-change-extra-addresses",
			nicConfigs: []*nic.Configuration{
				{
					Interface: &ethernet.Interface{
						NameOp: func() string { return "eth0" },
					},
					ExtraAddresses: address.NewExtraAddresses(desc.Instance().NetworkInterfaces()[0], cfg.Retrieve(), nil),
				},
			},
			hasExtraRoutes: true,
			want:           false,
		},
		{
			name: "no-interface",
			nicConfigs: []*nic.Configuration{
				{
					ExtraAddresses: &address.ExtraAddresses{},
				},
			},
			want: false,
		},
		{
			name: "invalid-interface",
			nicConfigs: []*nic.Configuration{
				{
					Interface: &ethernet.Interface{
						NameOp: func() string { return "eth0" },
					},
					ExtraAddresses: &address.ExtraAddresses{},
					Invalid:        true,
				},
			},
			want: false,
		},
		{
			name: "change-missing-route",
			nicConfigs: []*nic.Configuration{
				{
					Interface: &ethernet.Interface{
						NameOp: func() string { return "eth0" },
					},
					ExtraAddresses: address.NewExtraAddresses(desc.Instance().NetworkInterfaces()[0], cfg.Retrieve(), nil),
				},
			},
			want: true,
		},
		{
			name: "change-extra-route",
			nicConfigs: []*nic.Configuration{
				{
					Interface: &ethernet.Interface{
						NameOp: func() string { return "eth0" },
					},
					ExtraAddresses: &address.ExtraAddresses{},
				},
			},
			hasExtraRoutes: true,
			want:           true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			oldClient := run.Client
			run.Client = testRunner{hasExtraRoutes: test.hasExtraRoutes}
			t.Cleanup(func() {
				run.Client = oldClient
			})

			mod := &module{}
			got := mod.routeChanged(context.Background(), test.nicConfigs)
			if got != test.want {
				t.Errorf("routeChanged(%v) = %t, want %t", test.nicConfigs, got, test.want)
			}
		})
	}
}

func setupUnmanagedMlx5Sysfs(t *testing.T, iface string) {
	t.Helper()
	root := t.TempDir()
	t.Cleanup(nic.OverrideSysfsRoot(root))
	for _, bdf := range []string{"0001:03:00.0", "0001:03:00.1"} {
		devDir := filepath.Join(root, "devices", "pci", bdf)
		if err := os.MkdirAll(devDir, 0755); err != nil {
			t.Fatalf("os.MkdirAll(%q) failed: %v", devDir, err)
		}
		if err := os.WriteFile(filepath.Join(devDir, "vendor"), []byte("0x15b3\n"), 0644); err != nil {
			t.Fatalf("os.WriteFile(%q/vendor) failed: %v", devDir, err)
		}
		if err := os.WriteFile(filepath.Join(devDir, "device"), []byte("0x1025\n"), 0644); err != nil {
			t.Fatalf("os.WriteFile(%q/device) failed: %v", devDir, err)
		}
		busDir := filepath.Join(root, "bus", "pci", "devices")
		if err := os.MkdirAll(busDir, 0755); err != nil {
			t.Fatalf("os.MkdirAll(%q) failed: %v", busDir, err)
		}
		if err := os.Symlink(devDir, filepath.Join(busDir, bdf)); err != nil {
			t.Fatalf("os.Symlink(%q) failed: %v", bdf, err)
		}
	}
	netDir := filepath.Join(root, "class", "net", iface)
	if err := os.MkdirAll(netDir, 0755); err != nil {
		t.Fatalf("os.MkdirAll(%q) failed: %v", netDir, err)
	}
	if err := os.Symlink(filepath.Join(root, "devices", "pci", "0001:03:00.0"), filepath.Join(netDir, "device")); err != nil {
		t.Fatalf("os.Symlink(%q/device) failed: %v", iface, err)
	}
}

func TestRouteChangedSkipsUnmanagedMlx5(t *testing.T) {
	if err := cfg.Load(nil); err != nil {
		t.Fatalf("cfg.Load(nil) failed: %v", err)
	}
	setupUnmanagedMlx5Sysfs(t, "enP1s3f0np0")

	desc, err := metadata.UnmarshalDescriptor(`{
		"instance": {
			"networkInterfaces": [
				{
					"mac": "00:00:00:00:00:01",
					"forwardedIps": ["10.128.0.23/32"]
				}
			]
		}
	}`)
	if err != nil {
		t.Fatalf("metadata.UnmarshalDescriptor() failed: %v", err)
	}

	oldClient := run.Client
	run.Client = testRunner{hasExtraRoutes: true}
	t.Cleanup(func() { run.Client = oldClient })

	nics := []*nic.Configuration{
		{
			Index: 1,
			Interface: &ethernet.Interface{
				NameOp: func() string { return "enP1s3f0np0" },
			},
			ExtraAddresses: address.NewExtraAddresses(desc.Instance().NetworkInterfaces()[0], cfg.Retrieve(), nil),
		},
	}

	mod := &module{}
	if got := mod.routeChanged(t.Context(), nics); got {
		t.Errorf("routeChanged(unmanaged mlx5) = %t, want false", got)
	}
}
