package hid

import (
	"errors"
	"testing"
)

func TestDescriptorFiltersRequireReadValue(t *testing.T) {
	for _, option := range []EnumerateOption{
		WithVendorID(0), WithProductID(0), WithManufacturerString(""),
		WithProductString(""), WithSerialNumber(""),
	} {
		opts := newEnumerateOptions([]EnumerateOption{option})
		if opts.match(&DeviceInfo{}) {
			t.Fatal("unknown descriptor matched a zero-value filter")
		}

		info := DeviceInfo{
			VendorID:   Descriptor[uint16]{Value: new(uint16)},
			ProductID:  Descriptor[uint16]{Value: new(uint16)},
			MfrStr:     Descriptor[string]{Value: new(string)},
			ProductStr: Descriptor[string]{Value: new(string)},
			SerialNbr:  Descriptor[string]{Value: new(string)},
		}
		if !opts.match(&info) {
			t.Fatal("read zero value did not match filter")
		}
	}

	info := DeviceInfo{UsagePage: 0xf1d0, Usage: 1, SerialNbr: Descriptor[string]{Err: errors.New("unavailable")}}

	opts := newEnumerateOptions([]EnumerateOption{WithUsagePage(0xf1d0), WithUsage(1)})
	if !opts.match(&info) {
		t.Fatal("optional descriptor failure hid a FIDO device")
	}
}

func TestExcludesNeedsReadValue(t *testing.T) {
	opts := newEnumerateOptions([]EnumerateOption{WithVendorID(0x37d7), WithUSBLocation("1-4")})

	for _, tc := range []struct {
		name string
		info DeviceInfo
		want bool
	}{
		{"other vendor", DeviceInfo{VendorID: Descriptor[uint16]{Value: new(uint16(0x1050))}}, true},
		{"other port", DeviceInfo{USBLocation: Descriptor[string]{Value: new("1-5")}}, true},
		{"unread vendor", DeviceInfo{VendorID: Descriptor[uint16]{Err: errors.New("unavailable")}}, false},
		{"unknown vendor", DeviceInfo{}, false},
		{"same vendor", DeviceInfo{VendorID: Descriptor[uint16]{Value: new(uint16(0x37d7))}}, false},
	} {
		if got := opts.excludes(&tc.info); got != tc.want {
			t.Errorf("%s: excludes = %v, want %v", tc.name, got, tc.want)
		}
	}

	opts = newEnumerateOptions([]EnumerateOption{WithUsagePage(0xf1d0)})
	if opts.excludes(&DeviceInfo{UsagePage: 1}) {
		t.Error("usage page excluded a device")
	}
}
