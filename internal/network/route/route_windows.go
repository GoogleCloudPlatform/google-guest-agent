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
	"sort"
	"strconv"

	"github.com/GoogleCloudPlatform/galog"
	"github.com/GoogleCloudPlatform/google-guest-agent/internal/cfg"
	"github.com/GoogleCloudPlatform/google-guest-agent/internal/network/address"
	"github.com/GoogleCloudPlatform/google-guest-agent/internal/network/service"
	"golang.org/x/exp/maps"
	"golang.org/x/sys/windows"
)

// windowsClient is the windows implementation of the routeOperations interface.
type windowsClient struct {
	tableOp           func(AddressFamily) ([]MibIPforwardRow2, error)
	createOp          func(*MibIPforwardRow2) error
	deleteOp          func(*MibIPforwardRow2) error
	interfaceByNameOp func(string) (*net.Interface, error)
}

// init initializes the windows route client.
func init() {
	client = &windowsClient{
		tableOp:           getIPForwardTable2,
		createOp:          createIPForwardEntry2,
		deleteOp:          deleteIPForwardEntry2,
		interfaceByNameOp: net.InterfaceByName,
	}
}

func (wc *windowsClient) interfaceIndex(iface string) (uint32, error) {
	if idx, err := strconv.ParseUint(iface, 10, 32); err == nil {
		return uint32(idx), nil
	}
	lookup := net.InterfaceByName
	if wc.interfaceByNameOp != nil {
		lookup = wc.interfaceByNameOp
	}
	netIface, err := lookup(iface)
	if err != nil {
		return 0, fmt.Errorf("failed to lookup interface %q: %w", iface, err)
	}
	return uint32(netIface.Index), nil
}

// toWindows converts a Route to a window's MibIPforwardRow2.
func (route Handle) toWindows() (MibIPforwardRow2, error) {
	if route.Destination == nil {
		return MibIPforwardRow2{}, fmt.Errorf("destination is required")
	}

	dest := IPAddressPrefix{}
	var prefix netip.Prefix
	var err error
	if route.Destination.CIDR != nil {
		prefix, err = netip.ParsePrefix(route.Destination.String())
		if err != nil {
			return MibIPforwardRow2{}, fmt.Errorf("failed to parse destination prefix: %w", err)
		}
	} else {
		destAddr, err := netip.ParseAddr(route.Destination.String())
		if err != nil {
			return MibIPforwardRow2{}, fmt.Errorf("failed to parse destination address: %w", err)
		}
		prefix, err = destAddr.Prefix(destAddr.BitLen())
		if err != nil {
			return MibIPforwardRow2{}, fmt.Errorf("failed to get destination prefix: %w", err)
		}
	}

	if err := dest.SetPrefix(prefix); err != nil {
		return MibIPforwardRow2{}, fmt.Errorf("failed to set destination prefix: %w", err)
	}

	gateway := RawSockaddrInet{}
	var gatewayAddr netip.Addr
	if route.Gateway != nil {
		gatewayAddr, err = netip.ParseAddr(route.Gateway.String())
		if err != nil {
			return MibIPforwardRow2{}, fmt.Errorf("failed to parse gateway address: %w", err)
		}
	} else if route.Destination.IsIPv6() {
		gatewayAddr = netip.IPv6Unspecified()
	} else {
		gatewayAddr = netip.IPv4Unspecified()
	}

	if err := gateway.SetAddr(gatewayAddr); err != nil {
		return MibIPforwardRow2{}, fmt.Errorf("failed to set gateway: %w", err)
	}

	var proto Protocol
	if route.Proto != "" {
		p, err := strconv.ParseUint(route.Proto, 10, 32)
		if err != nil {
			return MibIPforwardRow2{}, fmt.Errorf("failed to parse protocol %q: %w", route.Proto, err)
		}
		proto = Protocol(p)
	}

	return MibIPforwardRow2{
		DestinationPrefix: dest,
		NextHop:           gateway,
		Metric:            route.Metric,
		InterfaceIndex:    route.InterfaceIndex,
		Protocol:          proto,
	}, nil
}

// Delete deletes a route from the route table.
func (wc *windowsClient) Delete(_ context.Context, route Handle) error {
	if route.InterfaceIndex == 0 && route.InterfaceName != "" {
		idx, err := wc.interfaceIndex(route.InterfaceName)
		if err != nil {
			return fmt.Errorf("failed to get interface index for %q: %w", route.InterfaceName, err)
		}
		route.InterfaceIndex = idx
	}

	winRoute, err := route.toWindows()
	if err != nil {
		return fmt.Errorf("failed to convert route to windows: %w", err)
	}

	deleteFn := deleteIPForwardEntry2
	if wc.deleteOp != nil {
		deleteFn = wc.deleteOp
	}
	if err := deleteFn(&winRoute); err != nil {
		return fmt.Errorf("failed to delete route: %w", err)
	}

	return nil
}

// Add adds a route to the route table.
func (wc *windowsClient) Add(_ context.Context, route Handle) error {
	if route.InterfaceIndex == 0 && route.InterfaceName != "" {
		idx, err := wc.interfaceIndex(route.InterfaceName)
		if err != nil {
			return fmt.Errorf("failed to get interface index for %q: %w", route.InterfaceName, err)
		}
		route.InterfaceIndex = idx
	}

	winRoute, err := route.toWindows()
	if err != nil {
		return fmt.Errorf("failed to convert route to windows: %w", err)
	}

	createFn := createIPForwardEntry2
	if wc.createOp != nil {
		createFn = wc.createOp
	}
	if err := createFn(&winRoute); err != nil {
		return fmt.Errorf("failed to add route: %w", err)
	}

	return nil
}

// Table returns the route table.
func (wc *windowsClient) Table() ([]Handle, error) {
	tableFn := getIPForwardTable2
	if wc.tableOp != nil {
		tableFn = wc.tableOp
	}
	table, err := tableFn(windows.AF_UNSPEC)
	if err != nil {
		return nil, fmt.Errorf("failed to get route table: %w", err)
	}

	var res []Handle

	for _, route := range table {
		destAddr, err := route.DestinationPrefix.RawPrefix.Addr()
		if err != nil {
			return nil, fmt.Errorf("failed to get destination address: %w", err)
		}

		destStr := destAddr.String()
		if route.DestinationPrefix.PrefixLength > 0 && int(route.DestinationPrefix.PrefixLength) < destAddr.BitLen() {
			destStr = fmt.Sprintf("%s/%d", destStr, route.DestinationPrefix.PrefixLength)
		}

		destIPAddr, err := address.ParseIP(destStr)
		if err != nil {
			return nil, fmt.Errorf("failed to parse destination address: %w", err)
		}

		gateway, err := route.NextHop.Addr()
		if err != nil {
			return nil, fmt.Errorf("failed to get gateway address: %w", err)
		}

		gatewayIPAddr, err := address.ParseIP(gateway.String())
		if err != nil {
			return nil, fmt.Errorf("failed to parse gateway address: %w", err)
		}

		res = append(res, Handle{
			Destination:    destIPAddr,
			Gateway:        gatewayIPAddr,
			Metric:         route.Metric,
			InterfaceIndex: route.InterfaceIndex,
			Proto:          strconv.FormatUint(uint64(route.Protocol), 10),
		})
	}

	return res, nil
}

// Find finds routes based on the provided options.
func (wc *windowsClient) Find(_ context.Context, opts Options) ([]Handle, error) {
	table, err := wc.Table()
	if err != nil {
		return nil, fmt.Errorf("failed to get route table: %w", err)
	}

	var wantIdx uint32
	var matchIdx bool
	if opts.Device != "" {
		idx, err := wc.interfaceIndex(opts.Device)
		if err != nil {
			return nil, err
		}
		wantIdx = idx
		matchIdx = true
	}

	var res []Handle
	for _, rt := range table {
		if rt.Destination == nil {
			continue
		}
		if rt.Destination.IsIPv6() != opts.IPv6 {
			continue
		}
		if matchIdx && rt.InterfaceIndex != wantIdx {
			continue
		}
		if opts.Proto != "" && rt.Proto != opts.Proto {
			continue
		}
		if rt.InterfaceName == "" {
			rt.InterfaceName = opts.Device
		}
		res = append(res, rt)
	}

	return res, nil
}

// MissingRoutes given a map of wanted routes addresses returns the routes
// that are missing from the system.
func (wc *windowsClient) MissingRoutes(ctx context.Context, iface string, addresses address.IPAddressMap) ([]Handle, error) {
	ifIndex, err := wc.interfaceIndex(iface)
	if err != nil {
		return nil, err
	}

	var ignoreAddrs []*address.IPAddr
	config := cfg.Retrieve()

	// Leave Proto empty to ensure we don't mark routes as missing that are
	// already installed for the given interface.
	opts := Options{
		Device: iface,
		IPv6:   true,
	}

	ipv6Routes, err := wc.Find(ctx, opts)
	if err != nil {
		return nil, fmt.Errorf("failed to find IPv6 routes: %w", err)
	}
	for _, route := range ipv6Routes {
		ignoreAddrs = append(ignoreAddrs, route.Destination)
	}

	opts.IPv6 = false
	ipv4Routes, err := wc.Find(ctx, opts)
	if err != nil {
		return nil, fmt.Errorf("failed to find IPv4 routes: %w", err)
	}
	for _, route := range ipv4Routes {
		ignoreAddrs = append(ignoreAddrs, route.Destination)
	}

	wantedRoutes := make(address.IPAddressMap)
	maps.Copy(wantedRoutes, addresses)
	wantedRoutes.RemoveIPAddrs(ignoreAddrs)

	var addrs []*address.IPAddr
	for _, addr := range wantedRoutes {
		addrs = append(addrs, addr)
	}

	sort.Slice(addrs, func(i, j int) bool {
		return addrs[i].String() < addrs[j].String()
	})

	var res []Handle
	for _, addr := range addrs {
		res = append(res, Handle{
			Destination:    addr,
			InterfaceName:  iface,
			InterfaceIndex: ifIndex,
			Proto:          config.IPForwarding.EthernetProtoID,
		})
	}

	return res, nil
}

// RemoveRoutes removes all the routes managed/installed by us for the given
// interface.
func (wc *windowsClient) RemoveRoutes(ctx context.Context, iface string) error {
	config := cfg.Retrieve()

	opts := Options{
		Proto:  config.IPForwarding.EthernetProtoID,
		Device: iface,
		IPv6:   true,
	}

	ipv6Routes, err := wc.Find(ctx, opts)
	if err != nil {
		return fmt.Errorf("failed to find IPv6 routes: %w", err)
	}

	for _, deleteMe := range ipv6Routes {
		if err := wc.Delete(ctx, deleteMe); err != nil {
			return fmt.Errorf("failed to delete route: %w", err)
		}
	}

	opts.IPv6 = false
	ipv4Routes, err := wc.Find(ctx, opts)
	if err != nil {
		return fmt.Errorf("failed to find IPv4 routes: %w", err)
	}

	for _, deleteMe := range ipv4Routes {
		if err := wc.Delete(ctx, deleteMe); err != nil {
			return fmt.Errorf("failed to delete route: %w", err)
		}
	}

	return nil
}

// ExtraRoutes returns the routes that are installed on the system, but are
// not present in the configuration.
func (wc *windowsClient) ExtraRoutes(ctx context.Context, iface string, wantedRoutes address.IPAddressMap) ([]Handle, error) {
	ifIndex, err := wc.interfaceIndex(iface)
	if err != nil {
		return nil, err
	}

	config := cfg.Retrieve()

	// Only delete extra routes that were installed by the guest agent.
	opts := Options{
		Device: iface,
		Proto:  config.IPForwarding.EthernetProtoID,
		IPv6:   true,
	}

	ipv6Routes, err := wc.Find(ctx, opts)
	if err != nil {
		return nil, fmt.Errorf("failed to find IPv6 routes: %w", err)
	}

	opts.IPv6 = false
	ipv4Routes, err := wc.Find(ctx, opts)
	if err != nil {
		return nil, fmt.Errorf("failed to find IPv4 routes: %w", err)
	}

	allRoutes := append(ipv6Routes, ipv4Routes...)

	var res []Handle
	seen := make(map[string]bool)
	for _, rt := range allRoutes {
		dest := rt.Destination.String()
		if seen[dest] {
			continue
		}
		seen[dest] = true

		if _, ok := wantedRoutes[dest]; !ok {
			res = append(res, Handle{
				Destination:    rt.Destination,
				InterfaceName:  iface,
				InterfaceIndex: ifIndex,
				Proto:          config.IPForwarding.EthernetProtoID,
			})
		}
	}

	return res, nil
}

// Setup sets up the routes for the network interfaces.
func (wc *windowsClient) Setup(ctx context.Context, opts *service.Options) error {
	nicConfigs := opts.FilteredNICConfigs()
	if len(nicConfigs) == 0 {
		galog.Debugf("No NICs to setup routes for.")
		return nil
	}
	galog.Debugf("Running windows route setup.")

	for _, nic := range nicConfigs {
		if nic.Interface == nil {
			galog.Debugf("Skipping route setup for interface index %d: interface is nil", nic.Index)
			continue
		}
		if nic.ExtraAddresses == nil {
			galog.Debugf("Skipping route setup for interface %q: no extra addresses", nic.Interface.Name())
			continue
		}

		extraAddrs := nic.ExtraAddresses.MergedMap()
		extraRoutes, err := wc.ExtraRoutes(ctx, nic.Interface.Name(), extraAddrs)
		if err != nil {
			return fmt.Errorf("failed to get extra routes for interface %q: %w", nic.Interface.Name(), err)
		}

		if len(extraRoutes) == 0 {
			galog.Debugf("No extra routes to delete for interface %q", nic.Interface.Name())
		} else {
			galog.Infof("Deleting extra routes %v for interface %q", extraRoutes, nic.Interface.Name())
			for _, r := range extraRoutes {
				if err = wc.Delete(ctx, r); err != nil {
					galog.Errorf("Failed to delete route %q for interface %q: %v", r.Destination.String(), nic.Interface.Name(), err)
				}
			}
		}

		missingRoutes, err := wc.MissingRoutes(ctx, nic.Interface.Name(), extraAddrs)
		if err != nil {
			return fmt.Errorf("failed to get missing routes for interface %q: %w", nic.Interface.Name(), err)
		}

		if len(missingRoutes) == 0 {
			galog.Debugf("No missing routes to add for interface %q", nic.Interface.Name())
			continue
		}
		galog.Infof("Adding routes %v for interface %q", missingRoutes, nic.Interface.Name())

		for _, r := range missingRoutes {
			if err = wc.Add(ctx, r); err != nil {
				galog.Errorf("Failed to add route %q for interface %q: %v", r.Destination.String(), nic.Interface.Name(), err)
			}
		}
	}
	galog.Debugf("Finished windows route setup.")
	return nil
}
