package hid

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func sysfsFixture(t *testing.T, bus string) (usbPath, hidPath string) {
	t.Helper()
	usbPath = t.TempDir()

	hidPath = filepath.Join(usbPath, "interface", "hid")
	if err := os.MkdirAll(hidPath, 0700); err != nil {
		t.Fatal(err)
	}

	for path, data := range map[string]string{
		filepath.Join(usbPath, "uevent"):                        "DEVTYPE=usb_device\n",
		filepath.Join(usbPath, "product"):                       "Actual USB product\n",
		filepath.Join(usbPath, "manufacturer"):                  "Manufacturer\n",
		filepath.Join(usbPath, "bcdDevice"):                     "0543\n",
		filepath.Join(usbPath, "interface", "bInterfaceNumber"): "0a\n",
		filepath.Join(hidPath, "uevent"):                        "HID_ID=" + bus + ":00001050:00000407\nHID_NAME=Synthetic HID name\nHID_UNIQ=not-a-serial\n",
		filepath.Join(hidPath, "report_descriptor"):             "\x06\xd0\xf1\x09\x01",
	} {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}

	return usbPath, hidPath
}

func TestSysfsPartialDescriptors(t *testing.T) {
	usbPath, hidPath := sysfsFixture(t, "0003")
	// A directory in place of an attribute produces a real read failure even
	// when tests run as root; other descriptor reads must still succeed.
	if err := os.Remove(filepath.Join(usbPath, "manufacturer")); err != nil {
		t.Fatal(err)
	}

	if err := os.Mkdir(filepath.Join(usbPath, "manufacturer"), 0700); err != nil {
		t.Fatal(err)
	}

	info, err := readLinuxDeviceInfo("/dev/hidraw-test", hidPath)
	if err != nil {
		t.Fatal(err)
	}

	if info.UsagePage != 0xf1d0 || info.Usage != 1 || info.VendorID.Value == nil || *info.VendorID.Value != 0x1050 {
		t.Fatalf("lost FIDO metadata: %#v", info)
	}

	var pathErr *os.PathError
	if !errors.As(info.MfrStr.Err, &pathErr) {
		t.Fatalf("manufacturer = %#v", info.MfrStr)
	}

	if info.ProductStr.Value == nil || *info.ProductStr.Value != "Actual USB product" || info.SerialNbr != (Descriptor[string]{}) {
		t.Fatalf("strings = %#v / %#v", info.ProductStr, info.SerialNbr)
	}

	if err := os.WriteFile(filepath.Join(usbPath, "serial"), []byte("\n"), 0600); err != nil {
		t.Fatal(err)
	}

	info, err = readLinuxDeviceInfo("/dev/hidraw-test", hidPath)
	if err != nil || info.SerialNbr.Value == nil || *info.SerialNbr.Value != "" {
		t.Fatalf("empty serial = %#v, error = %v", info.SerialNbr, err)
	}
}

func TestSysfsDoesNotUseBluetoothAdapterDescriptors(t *testing.T) {
	_, hidPath := sysfsFixture(t, "0005")

	info, err := readLinuxDeviceInfo("/dev/hidraw-test", hidPath)
	if err != nil {
		t.Fatal(err)
	}

	if info.HIDName.Value == nil || *info.HIDName.Value != "Synthetic HID name" || info.HIDUnique.Value == nil || *info.HIDUnique.Value != "not-a-serial" {
		t.Fatalf("lost HID observations: %#v", info)
	}

	if info.MfrStr != (Descriptor[string]{}) || info.ProductStr != (Descriptor[string]{}) || info.SerialNbr != (Descriptor[string]{}) {
		t.Fatalf("used USB adapter or synthetic HID strings: %#v", info)
	}
}

func TestSysfsReleaseNumber(t *testing.T) {
	for name, tc := range map[string]struct {
		bus, bcdDevice string
		want           uint16
	}{
		"USB":                            {"0003", "0543\n", 0x0543},
		"unreadable value":               {"0003", "x\n", 0},
		"Bluetooth behind a USB adapter": {"0005", "0543\n", 0},
	} {
		t.Run(name, func(t *testing.T) {
			usbPath, hidPath := sysfsFixture(t, tc.bus)
			if err := os.WriteFile(filepath.Join(usbPath, "bcdDevice"), []byte(tc.bcdDevice), 0600); err != nil {
				t.Fatal(err)
			}

			info, err := readLinuxDeviceInfo("/dev/hidraw-test", hidPath)
			if err != nil {
				t.Fatal(err)
			}

			if info.ReleaseNbr != tc.want {
				t.Errorf("release number = %#x, want %#x", info.ReleaseNbr, tc.want)
			}

			if !newEnumerateOptions([]EnumerateOption{WithReleaseNumber(tc.want)}).match(info) {
				t.Errorf("WithReleaseNumber(%#x) does not match", tc.want)
			}
		})
	}
}

func TestSysfsIDFailurePreservesOtherObservations(t *testing.T) {
	_, hidPath := sysfsFixture(t, "0003")
	if err := os.WriteFile(filepath.Join(hidPath, "uevent"), []byte("HID_ID=0003:00010000:00000407\n"), 0600); err != nil {
		t.Fatal(err)
	}

	info, err := readLinuxDeviceInfo("/dev/hidraw-test", hidPath)
	if err != nil {
		t.Fatal(err)
	}

	if !errors.Is(info.VendorID.Err, strconv.ErrRange) {
		t.Fatalf("vendor ID = %#v", info.VendorID)
	}

	if info.ProductID.Value == nil || *info.ProductID.Value != 0x0407 || info.ProductStr.Value == nil || info.UsagePage != 0xf1d0 {
		t.Fatalf("lost independently read metadata: %#v", info)
	}

	if err := os.Remove(filepath.Join(hidPath, "uevent")); err != nil {
		t.Fatal(err)
	}

	info, err = readLinuxDeviceInfo("/dev/hidraw-test", hidPath)
	if err != nil || !errors.Is(info.VendorID.Err, os.ErrNotExist) || info.HIDName.Err == nil || info.HIDUnique.Err == nil || info.UsagePage != 0xf1d0 {
		t.Fatalf("uevent failure = %#v, %v", info, err)
	}

	if info.MfrStr != (Descriptor[string]{}) || info.ProductStr != (Descriptor[string]{}) || info.SerialNbr != (Descriptor[string]{}) {
		t.Fatalf("uevent failure affected unread USB strings: %#v", info)
	}
}

func TestSysfsUsageIsTopLevelCollectionUsage(t *testing.T) {
	for name, tc := range map[string]struct {
		descriptor string
		usagePage  uint16
		usage      uint16
	}{
		"explicit zero usage": {
			// Usage Page 0xFFEF, Usage 0, Collection(Application), Usage 1, Input, End.
			descriptor: "\x06\xef\xff\x09\x00\xa1\x01\x09\x01\x15\x00\x26\xff\x00\x75\x08\x95\x40\x81\x02\xc0",
			usagePage:  0xffef,
			usage:      0,
		},
		"no usage before collection": {
			descriptor: "\x06\xef\xff\xa1\x01\x09\x01\x75\x08\x95\x40\x81\x02\xc0",
			usagePage:  0xffef,
			usage:      0,
		},
		"usage page changed inside collection": {
			descriptor: "\x06\xd0\xf1\x09\x01\xa1\x01\x05\x01\x09\x02\x75\x08\x95\x40\x81\x02\xc0",
			usagePage:  0xf1d0,
			usage:      1,
		},
		"first of several usages": {
			descriptor: "\x06\xef\xff\x09\x00\x09\x02\xa1\x01\xc0",
			usagePage:  0xffef,
			usage:      0,
		},
		"second top-level collection ignored": {
			descriptor: "\x05\x01\x09\x06\xa1\x01\xc0\x05\x0c\x09\x01\xa1\x01\xc0",
			usagePage:  0x01,
			usage:      0x06,
		},
	} {
		t.Run(name, func(t *testing.T) {
			info := &DeviceInfo{}
			fillDeviceInfoUsage(info, []byte(tc.descriptor))

			if info.UsagePage != tc.usagePage || info.Usage != tc.usage {
				t.Fatalf("usage = %#x/%#x, want %#x/%#x", info.UsagePage, info.Usage, tc.usagePage, tc.usage)
			}
		})
	}
}

func TestSysfsMissingDevicePreservesPath(t *testing.T) {
	info, err := readLinuxDeviceInfo("/dev/hidraw9", t.TempDir())
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("readLinuxDeviceInfo error = %v, want os.ErrNotExist", err)
	}

	if info == nil || info.Path != "/dev/hidraw9" {
		t.Fatalf("device info = %#v, want the requested path", info)
	}

	if !errors.Is(info.VendorID.Err, os.ErrNotExist) || !errors.Is(info.ProductID.Err, os.ErrNotExist) ||
		!errors.Is(info.HIDName.Err, os.ErrNotExist) || !errors.Is(info.HIDUnique.Err, os.ErrNotExist) {
		t.Fatalf("missing device lost descriptor errors: %#v", info)
	}
}

func TestSysfsUSBLocationAndInterface(t *testing.T) {
	usbPath, hidPath := sysfsFixture(t, "0003")

	want, err := filepath.EvalSymlinks(usbPath)
	if err != nil {
		t.Fatal(err)
	}

	info, err := readLinuxDeviceInfo("/dev/hidraw-test", hidPath)
	if err != nil {
		t.Fatal(err)
	}

	if info.USBLocation.Value == nil || *info.USBLocation.Value != want || info.InterfaceNbr != 10 {
		t.Fatalf("location = %#v, interface = %d", info.USBLocation, info.InterfaceNbr)
	}

	if err := os.Remove(filepath.Join(usbPath, "interface", "bInterfaceNumber")); err != nil {
		t.Fatal(err)
	}

	info, err = readLinuxDeviceInfo("/dev/hidraw-test", hidPath)
	if err != nil || info.InterfaceNbr != -1 {
		t.Fatalf("interface = %d, error = %v", info.InterfaceNbr, err)
	}

	_, hidPath = sysfsFixture(t, "0005")

	info, err = readLinuxDeviceInfo("/dev/hidraw-test", hidPath)
	if err != nil || info.USBLocation != (Descriptor[string]{}) || info.InterfaceNbr != -1 {
		t.Fatalf("Bluetooth location = %#v, interface = %d, error = %v", info.USBLocation, info.InterfaceNbr, err)
	}
}
