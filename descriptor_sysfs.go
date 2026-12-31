package hid

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/telesma-app/hid/reportparser"
)

func readLinuxDeviceInfo(path, sysfsDevicePath string) (*DeviceInfo, error) {
	info := &DeviceInfo{Path: path, InterfaceNbr: -1}

	uevent, err := os.ReadFile(filepath.Join(sysfsDevicePath, "uevent"))
	if err != nil {
		failedString, failedID := Descriptor[string]{Err: err}, Descriptor[uint16]{Err: err}
		info.HIDName, info.HIDUnique = failedString, failedString
		info.VendorID, info.ProductID = failedID, failedID
	} else if fillDeviceInfoFromUevent(info, uevent) {
		fillDeviceInfoFromUSB(info, sysfsDevicePath)
	}

	rawDescriptor, err := os.ReadFile(filepath.Join(sysfsDevicePath, "report_descriptor"))
	if err != nil {
		return info, err
	}

	fillDeviceInfoUsage(info, rawDescriptor)

	return info, nil
}

func fillDeviceInfoFromUSB(info *DeviceInfo, hidPath string) {
	interfacePath, usbPath, err := linuxUSBDevicePath(hidPath)
	if err != nil {
		failed := Descriptor[string]{Err: err}
		info.MfrStr, info.ProductStr, info.SerialNbr, info.USBLocation = failed, failed, failed, failed

		return
	}

	if usbPath == "" {
		return
	}

	info.MfrStr = readLinuxString(usbPath, "manufacturer")
	info.ProductStr = readLinuxString(usbPath, "product")
	info.SerialNbr = readLinuxString(usbPath, "serial")
	info.USBLocation = Descriptor[string]{Value: new(usbPath)}

	// These fields cannot carry an error, so a failed read keeps "unknown".
	if n, err := readLinuxHex(usbPath, "bcdDevice", 16); err == nil {
		info.ReleaseNbr = uint16(n)
	}

	if n, err := readLinuxHex(interfacePath, "bInterfaceNumber", 8); err == nil {
		info.InterfaceNbr = int(n)
	}
}

// Both paths are empty when the parent is not a USB device.
func linuxUSBDevicePath(hidPath string) (interfacePath, devicePath string, err error) {
	path, err := filepath.EvalSymlinks(hidPath)
	if err != nil {
		return "", "", err
	}
	// The USB device is two parents above HID; do not walk into a parent hub.
	interfacePath = filepath.Dir(path)
	devicePath = filepath.Dir(interfacePath)

	uevent, err := os.ReadFile(filepath.Join(devicePath, "uevent"))
	if err != nil {
		return "", "", err
	}

	if !slices.Contains(strings.Split(string(uevent), "\n"), "DEVTYPE=usb_device") {
		return "", "", nil
	}

	return interfacePath, devicePath, nil
}

func readLinuxHex(path, name string, bitSize int) (uint64, error) {
	data, err := os.ReadFile(filepath.Join(path, name))
	if err != nil {
		return 0, err
	}

	return strconv.ParseUint(strings.TrimSpace(string(data)), 16, bitSize)
}

func readLinuxString(path, name string) Descriptor[string] {
	data, err := os.ReadFile(filepath.Join(path, name))
	if errors.Is(err, os.ErrNotExist) {
		// A missing sysfs attribute does not establish descriptor absence.
		return Descriptor[string]{}
	}

	return newDescriptor(strings.TrimSuffix(string(data), "\n"), err)
}

func fillDeviceInfoFromUevent(info *DeviceInfo, uevent []byte) (usb bool) {
	for _, line := range strings.Split(string(uevent), "\n") {
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}

		switch key {
		case "HID_NAME":
			info.HIDName = Descriptor[string]{Value: new(value)}
		case "HID_UNIQ":
			info.HIDUnique = Descriptor[string]{Value: new(value)}
		case "HID_ID":
			parts := strings.Split(value, ":")
			if len(parts) != 3 {
				err := fmt.Errorf("invalid HID_ID %q", value)
				info.VendorID = Descriptor[uint16]{Err: err}
				info.ProductID = Descriptor[uint16]{Err: err}

				continue
			}

			usb = parts[0] == "0003" // BUS_USB; never use a Bluetooth adapter's USB strings.
			info.VendorID = parseLinuxID(parts[1])
			info.ProductID = parseLinuxID(parts[2])
		}
	}

	return usb
}

func parseLinuxID(value string) Descriptor[uint16] {
	n, err := strconv.ParseUint(value, 16, 16)

	return newDescriptor(uint16(n), err)
}

// Usage 0 is valid on vendor pages, so stop at the first Collection rather
// than look for a non-zero value.
func fillDeviceInfoUsage(info *DeviceInfo, rawDescriptor []byte) {
	var (
		usagePage, usage uint16
		usageSeen        bool
	)

scan:
	for _, item := range reportparser.ParseReport(rawDescriptor) {
		switch e := item.(type) {
		case reportparser.UsagePage:
			usagePage = e.Value()
		case reportparser.Usage:
			if !usageSeen {
				usage, usageSeen = e.Value(), true
			}
		case reportparser.Collection:
			break scan
		case reportparser.Input, reportparser.Output, reportparser.Feature:
			// Local items do not outlive a main item.
			usage, usageSeen = 0, false
		}
	}

	info.UsagePage, info.Usage = usagePage, usage
}
