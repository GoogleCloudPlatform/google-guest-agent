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

//go:build windows

package network

import (
	"errors"
	"net/netip"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestMIBUnicastIPAddressRowLayoutAndSetAddress(t *testing.T) {
	if got := unsafe.Sizeof(windows.MibUnicastIpAddressRow{}); got != 80 {
		t.Errorf("unsafe.Sizeof(windows.MibUnicastIpAddressRow{}) = %d, want 80", got)
	}

	var row windows.MibUnicastIpAddressRow
	v4 := netip.MustParseAddr("192.0.2.10")
	if err := setUnicastAddress(&row.Address, v4); err != nil {
		t.Fatalf("setUnicastAddress(%s) returned unexpected error: %v", v4, err)
	}
	gotV4 := (*windows.RawSockaddrInet4)(unsafe.Pointer(&row.Address))
	if gotV4.Family != windows.AF_INET || gotV4.Addr != v4.As4() {
		t.Errorf("setUnicastAddress(%s) = (family=%d, addr=%v), want (%d, %v)", v4, gotV4.Family, gotV4.Addr, windows.AF_INET, v4.As4())
	}

	v6 := netip.MustParseAddr("2001:db8::1")
	if err := setUnicastAddress(&row.Address, v6); err != nil {
		t.Fatalf("setUnicastAddress(%s) returned unexpected error: %v", v6, err)
	}
	if row.Address.Family != windows.AF_INET6 || row.Address.Addr != v6.As16() {
		t.Errorf("setUnicastAddress(%s) = (family=%d, addr=%v), want (%d, %v)", v6, row.Address.Family, row.Address.Addr, windows.AF_INET6, v6.As16())
	}

	if err := setUnicastAddress(&row.Address, netip.Addr{}); !errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
		t.Errorf("setUnicastAddress(invalid) error = %v, want %v", err, windows.ERROR_INVALID_PARAMETER)
	}
}
