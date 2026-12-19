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

package route

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"testing"

	"github.com/GoogleCloudPlatform/google-guest-agent/internal/cfg"
	"github.com/GoogleCloudPlatform/google-guest-agent/internal/metadata"
	"github.com/GoogleCloudPlatform/google-guest-agent/internal/network/address"
	"github.com/GoogleCloudPlatform/google-guest-agent/internal/network/ethernet"
	"github.com/GoogleCloudPlatform/google-guest-agent/internal/network/nic"
	"github.com/GoogleCloudPlatform/google-guest-agent/internal/network/service"
	"github.com/google/go-cmp/cmp"
	"golang.org/x/sys/windows"
)

func TestAddRoute(t *testing.T) {
	table, err := Table()
	if err != nil {
		t.Fatalf("RouteTable() failed: %v", err)
	}

	if len(table) == 0 {
		t.Fatalf("RouteTable() returned empty table")
	}

	dest, err := address.ParseIP(MetadataRouteDestination)
	if err != nil {
		t.Fatalf("failed to parse destination address: %v", err)
	}

	gateway, err := address.ParseIP(MetadataRouteGateway)
	if err != nil {
		t.Fatalf("failed to parse gateway address: %v", err)
	}

	mdsRoute := Handle{
		Destination:    dest,
		Gateway:        gateway,
		InterfaceIndex: table[0].InterfaceIndex,
		Metric:         table[0].Metric,
		Persistent:     true,
	}

	ctx := context.Background()
	if err := Add(ctx, mdsRoute); err != nil {
		t.Fatalf("AddRoute() failed: %v", err)
	}

	if err := Delete(ctx, mdsRoute); err != nil {
		t.Fatalf("DeleteRoute() failed: %v", err)
	}
}

func TestRouteTable(t *testing.T) {
	table, err := Table()
	if err != nil {
		t.Fatalf("RouteTable() failed: %v", err)
	}
	if len(table) == 0 {
		t.Fatalf("RouteTable() returned empty table")
	}
	for _, route := range table {
		if route.Destination.IP == nil {
			t.Errorf("RouteTable() returned route with invalid Destination")
		}
		if route.InterfaceIndex < 0 {
			t.Errorf("RouteTable() returned route with invalid InterfaceIndex")
		}
		if route.Metric < 0 {
			t.Errorf("RouteTable() returned route with nil invalid Metric")
		}
	}
}

func makeRow(t *testing.T, prefixStr string, nextHopStr string, ifIndex uint32, proto Protocol) MibIPforwardRow2 {
	t.Helper()
	var row MibIPforwardRow2
	prefix, err := netip.ParsePrefix(prefixStr)
	if err != nil {
		t.Fatalf("netip.ParsePrefix(%q) = %v", prefixStr, err)
	}
	if err := row.DestinationPrefix.SetPrefix(prefix); err != nil {
		t.Fatalf("SetPrefix(%v) = %v", prefix, err)
	}
	nh, err := netip.ParseAddr(nextHopStr)
	if err != nil {
		t.Fatalf("netip.ParseAddr(%q) = %v", nextHopStr, err)
	}
	if err := row.NextHop.SetAddr(nh); err != nil {
		t.Fatalf("SetAddr(%v) = %v", nh, err)
	}
	row.InterfaceIndex = ifIndex
	row.Protocol = proto
	return row
}

func formatRowDest(t *testing.T, row *MibIPforwardRow2) string {
	t.Helper()
	addr, err := row.DestinationPrefix.RawPrefix.Addr()
	if err != nil {
		t.Fatalf("row.DestinationPrefix.RawPrefix.Addr() = %v", err)
	}
	return fmt.Sprintf("%s/%d", addr.String(), row.DestinationPrefix.PrefixLength)
}

func TestToWindows(t *testing.T) {
	ipv4Host, err := address.ParseIP("192.0.2.2")
	if err != nil {
		t.Fatalf("ParseIP() = %v", err)
	}
	ipv4CIDR, err := address.ParseIP("192.0.2.0/24")
	if err != nil {
		t.Fatalf("ParseIP() = %v", err)
	}
	ipv6CIDR, err := address.ParseIP("2001:db8:a0b:12f0::/64")
	if err != nil {
		t.Fatalf("ParseIP() = %v", err)
	}

	tests := []struct {
		name       string
		handle     Handle
		wantPrefix string
		wantFamily AddressFamily
		wantErr    bool
	}{
		{
			name:    "nil-destination-error",
			handle:  Handle{},
			wantErr: true,
		},
		{
			name: "ipv4-host",
			handle: Handle{
				Destination:    ipv4Host,
				InterfaceIndex: 5,
				Proto:          "66",
			},
			wantPrefix: "192.0.2.2/32",
			wantFamily: windows.AF_INET,
		},
		{
			name: "ipv4-cidr",
			handle: Handle{
				Destination:    ipv4CIDR,
				InterfaceIndex: 5,
				Proto:          "66",
			},
			wantPrefix: "192.0.2.0/24",
			wantFamily: windows.AF_INET,
		},
		{
			name: "ipv6-cidr",
			handle: Handle{
				Destination:    ipv6CIDR,
				InterfaceIndex: 5,
				Proto:          "66",
			},
			wantPrefix: "2001:db8:a0b:12f0::/64",
			wantFamily: windows.AF_INET6,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.handle.toWindows()
			if (err != nil) != tc.wantErr {
				t.Fatalf("toWindows() error = %v, wantErr %v", err, tc.wantErr)
			}
			if tc.wantErr {
				return
			}
			if gotPrefix := formatRowDest(t, &got); gotPrefix != tc.wantPrefix {
				t.Errorf("DestinationPrefix = %q, want %q", gotPrefix, tc.wantPrefix)
			}
			if got.NextHop.Family != tc.wantFamily {
				t.Errorf("NextHop.Family = %v, want %v", got.NextHop.Family, tc.wantFamily)
			}
		})
	}
}

func TestSetup(t *testing.T) {
	if err := cfg.Load(nil); err != nil {
		t.Fatalf("Load() = %v, want nil", err)
	}

	const testIfIndex = uint32(7)

	tests := []struct {
		name        string
		mdsJSON     string
		initialRows []MibIPforwardRow2
		wantCreated []string
		wantDeleted []string
	}{
		{
			name: "ipv4-only",
			mdsJSON: `
			{
				"instance": {
					"networkInterfaces": [
						{
							"ipAliases": [
								"192.0.2.1/24",
								"192.0.2.2"
							]
						}
					]
				}
			}`,
			initialRows: []MibIPforwardRow2{
				makeRow(t, "192.0.2.2/32", "0.0.0.0", testIfIndex, 2),
				makeRow(t, "192.0.2.3/32", "0.0.0.0", testIfIndex, 66),
			},
			wantCreated: []string{
				"192.0.2.0/24",
			},
			wantDeleted: []string{
				"192.0.2.3/32",
			},
		},
		{
			name: "ipv4-and-ipv6",
			mdsJSON: `
			{
				"instance": {
					"networkInterfaces": [
						{
							"ipAliases": [
								"192.0.2.1/24",
								"192.0.2.2"
							],
							"ipv6Aliases": [
								"2001:db8:a0b:12f0::/64",
								"fd20:1000:1000:1001::/80"
							]
						}
					]
				}
			}`,
			initialRows: []MibIPforwardRow2{
				makeRow(t, "192.0.2.2/32", "0.0.0.0", testIfIndex, 2),
				makeRow(t, "192.0.2.3/32", "0.0.0.0", testIfIndex, 66),
				makeRow(t, "2001:db8:9999::/64", "::", testIfIndex, 66),
				makeRow(t, "fd20:1000:1000:1001::/80", "::", testIfIndex, 66),
			},
			wantCreated: []string{
				"192.0.2.0/24",
				"2001:db8:a0b:12f0::/64",
			},
			wantDeleted: []string{
				"2001:db8:9999::/64",
				"192.0.2.3/32",
			},
		},
		{
			name: "steady-state-no-op",
			mdsJSON: `
			{
				"instance": {
					"networkInterfaces": [
						{
							"ipAliases": [
								"192.0.2.0/24",
								"192.0.2.2"
							],
							"ipv6Aliases": [
								"2001:db8:a0b:12f0::/64",
								"fd20:1000:1000:1001::/80"
							]
						}
					]
				}
			}`,
			initialRows: []MibIPforwardRow2{
				makeRow(t, "192.0.2.0/24", "0.0.0.0", testIfIndex, 66),
				makeRow(t, "192.0.2.2/32", "0.0.0.0", testIfIndex, 2),
				makeRow(t, "2001:db8:a0b:12f0::/64", "::", testIfIndex, 66),
				makeRow(t, "fd20:1000:1000:1001::/80", "::", testIfIndex, 66),
			},
			wantCreated: nil,
			wantDeleted: nil,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mds, err := metadata.UnmarshalDescriptor(tc.mdsJSON)
			if err != nil {
				t.Fatalf("UnmarshalDescriptor() = %v", err)
			}

			var created []string
			var deleted []string

			oldClient := client
			client = &windowsClient{
				tableOp: func(AddressFamily) ([]MibIPforwardRow2, error) {
					return tc.initialRows, nil
				},
				createOp: func(row *MibIPforwardRow2) error {
					created = append(created, formatRowDest(t, row))
					return nil
				},
				deleteOp: func(row *MibIPforwardRow2) error {
					deleted = append(deleted, formatRowDest(t, row))
					return nil
				},
				interfaceByNameOp: func(name string) (*net.Interface, error) {
					return &net.Interface{Index: int(testIfIndex), Name: name}, nil
				},
			}
			t.Cleanup(func() { client = oldClient })

			opts := service.NewOptions(nil, []*nic.Configuration{
				{
					Interface: &ethernet.Interface{
						NameOp: func() string { return "Ethernet" },
					},
					ExtraAddresses: address.NewExtraAddresses(mds.Instance().NetworkInterfaces()[0], cfg.Retrieve(), nil),
				},
			})

			if err := Setup(context.Background(), opts); err != nil {
				t.Fatalf("Setup() = %v, want nil", err)
			}

			if diff := cmp.Diff(tc.wantCreated, created); diff != "" {
				t.Errorf("Setup() created routes mismatch (-want +got):\n%s", diff)
			}
			if diff := cmp.Diff(tc.wantDeleted, deleted); diff != "" {
				t.Errorf("Setup() deleted routes mismatch (-want +got):\n%s", diff)
			}
		})
	}
}
