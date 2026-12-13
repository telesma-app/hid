package hid

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestWindowsPartialDescriptorsPreserveUsage(t *testing.T) {
	originalAttributes, originalString := windowsGetAttributes, windowsGetString
	originalPreparsed, originalFree, originalCaps := windowsGetPreparsedData, windowsFreePreparsedData, windowsGetCaps

	t.Cleanup(func() {
		windowsGetAttributes, windowsGetString = originalAttributes, originalString
		windowsGetPreparsedData, windowsFreePreparsedData, windowsGetCaps = originalPreparsed, originalFree, originalCaps
	})

	windowsGetAttributes = func(windows.Handle) (*_HIDD_ATTRIBUTES, error) {
		return &_HIDD_ATTRIBUTES{VendorID: 0x1050, ProductID: 0x0407}, nil
	}
	windowsGetString = func(_ windows.Handle, proc *windows.LazyProc) (string, error) {
		switch proc {
		case procHidD_GetManufacturerString:
			return "", windows.ERROR_GEN_FAILURE
		case procHidD_GetProductString:
			return "Security Key", nil
		case procHidD_GetSerialNumberString:
			return "", nil
		default:
			t.Fatalf("unexpected HID string procedure: %v", proc)
			return "", nil
		}
	}
	windowsGetPreparsedData = func(windows.Handle) (_PHIDP_PREPARSED_DATA, error) { return 1, nil }
	freed := 0
	windowsFreePreparsedData = func(_PHIDP_PREPARSED_DATA) error { freed++; return nil }
	windowsGetCaps = func(_PHIDP_PREPARSED_DATA) (*_HIDP_CAPS, error) { return &_HIDP_CAPS{UsagePage: 0xf1d0, Usage: 1}, nil }

	var info DeviceInfo
	if err := fillWindowsDeviceInfo(&info, 1); err != nil {
		t.Fatal(err)
	}

	if info.UsagePage != 0xf1d0 || info.Usage != 1 || freed != 1 || *info.VendorID.Value != 0x1050 || *info.ProductID.Value != 0x0407 {
		t.Fatalf("lost metadata or leaked preparsed data: %#v, frees=%d", info, freed)
	}

	if !errors.Is(info.MfrStr.Err, windows.ERROR_GEN_FAILURE) {
		t.Fatalf("manufacturer = %#v", info.MfrStr)
	}

	if info.ProductStr.Value == nil || *info.ProductStr.Value != "Security Key" || info.SerialNbr.Value == nil || *info.SerialNbr.Value != "" {
		t.Fatalf("other strings = %#v / %#v", info.ProductStr, info.SerialNbr)
	}

	windowsGetAttributes = func(windows.Handle) (*_HIDD_ATTRIBUTES, error) { return nil, windows.ERROR_DEVICE_NOT_CONNECTED }

	info = DeviceInfo{}
	if err := fillWindowsDeviceInfo(&info, 1); err != nil {
		t.Fatal(err)
	}

	if info.VendorID.Err == nil || info.ProductID.Err == nil || info.UsagePage != 0xf1d0 || info.ProductStr.Value == nil || freed != 2 {
		t.Fatalf("attributes failure lost independent observations: %#v", info)
	}

	windowsGetCaps = func(_PHIDP_PREPARSED_DATA) (*_HIDP_CAPS, error) {
		return nil, windows.ERROR_DEVICE_NOT_CONNECTED
	}

	info = DeviceInfo{}
	if err := fillWindowsDeviceInfo(&info, 1); !errors.Is(err, windows.ERROR_DEVICE_NOT_CONNECTED) {
		t.Fatalf("capabilities error = %v", err)
	}

	if info.ProductStr.Value == nil || *info.ProductStr.Value != "Security Key" || freed != 3 {
		t.Fatalf("capabilities failure discarded descriptors or leaked preparsed data: %#v, frees=%d", info, freed)
	}
}

func TestGetHidGuid(t *testing.T) {
	guid, err := getHidGuid()
	if err != nil {
		t.Fatal(err)
	}

	if guid == nil {
		t.Fatal("getHidGuid returned nil")
	}

	if *guid == (windows.GUID{}) {
		t.Fatal("getHidGuid returned an empty GUID")
	}
}

func TestReadRespectsTransferredLength(t *testing.T) {
	originalRead, originalResult := windowsReadFile, windowsGetOverlappedResult
	t.Cleanup(func() {
		windowsReadFile, windowsGetOverlappedResult = originalRead, originalResult
	})

	for _, tc := range []struct {
		name         string
		report, want []byte
	}{
		{"short unnumbered", []byte{0, 1, 2}, []byte{1, 2}},
		{"short numbered", []byte{3, 4}, []byte{3, 4}},
		{"full unnumbered", []byte{0, 1, 2, 3, 4}, []byte{1, 2, 3, 4}},
		{"full numbered", []byte{3, 4, 5, 6, 7}, []byte{3, 4, 5, 6, 7}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			windowsReadFile = func(_ windows.Handle, buf []byte, _ *uint32, ov *windows.Overlapped) error {
				copy(buf, tc.report)
				if err := windows.SetEvent(ov.HEvent); err != nil {
					return err
				}
				return windows.ERROR_IO_PENDING
			}
			windowsGetOverlappedResult = func(_ windows.Handle, _ *windows.Overlapped, done *uint32, _ bool) error {
				*done = uint32(len(tc.report))
				return nil
			}

			device := &Device{hFile: 1, inputReportByteLength: 5, readTimeout: 1000}
			buf := bytes.Repeat([]byte{0xcc}, 6)
			n, err := device.Read(context.Background(), buf)
			if err != nil {
				t.Fatal(err)
			}
			if n != len(tc.want) || !bytes.Equal(buf[:n], tc.want) || buf[n] != 0xcc {
				t.Fatalf("read %d bytes into %x, want %x and untouched trailing bytes", n, buf, tc.want)
			}
		})
	}
}

func TestReadCancellationCallsCancelIoEx(t *testing.T) {
	originalReadFile := windowsReadFile
	originalCancelIoEx := windowsCancelIoEx

	t.Cleanup(func() {
		windowsReadFile = originalReadFile
		windowsCancelIoEx = originalCancelIoEx
	})

	started := make(chan struct{})
	release := make(chan struct{})
	cancelCalled := make(chan *windows.Overlapped, 1)
	windowsReadFile = func(_ windows.Handle, _ []byte, _ *uint32, _ *windows.Overlapped) error {
		close(started)
		<-release

		return windows.ERROR_OPERATION_ABORTED
	}
	windowsCancelIoEx = func(_ windows.Handle, overlapped *windows.Overlapped) error {
		cancelCalled <- overlapped
		return nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	device := &Device{hFile: 1, inputReportByteLength: 64, readTimeout: windows.INFINITE}

	done := make(chan error, 1)
	go func() {
		_, err := device.Read(ctx, make([]byte, 64))
		done <- err
	}()

	<-started
	cancel()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Read did not return after cancellation")
	}

	select {
	case overlapped := <-cancelCalled:
		if overlapped == nil {
			t.Fatal("CancelIoEx was called without the operation's OVERLAPPED")
		}
	case <-time.After(time.Second):
		t.Fatal("CancelIoEx was not called")
	}

	close(release)
}

func TestWindowsOutputReportLengthAndPadding(t *testing.T) {
	originalWrite, originalResult := windowsWriteFile, windowsGetOverlappedResult

	t.Cleanup(func() {
		windowsWriteFile, windowsGetOverlappedResult = originalWrite, originalResult
	})

	var calls atomic.Int32

	windowsWriteFile = func(_ windows.Handle, p []byte, _ *uint32, _ *windows.Overlapped) error {
		calls.Add(1)

		if !slices.Equal(p, []byte{0, 1, 0, 0}) {
			t.Errorf("physical output buffer=%v", p)
		}

		return windows.ERROR_IO_PENDING
	}
	windowsGetOverlappedResult = func(_ windows.Handle, _ *windows.Overlapped, done *uint32, _ bool) error {
		*done = 4

		return nil
	}

	device := &Device{hFile: 1, outputReportByteLength: 4}

	for _, report := range [][]byte{nil, {}, {0, 1, 2, 3, 4}} {
		if n, err := device.Write(t.Context(), report); n != 0 || err == nil {
			t.Fatalf("Write(%v)=%d, %v", report, n, err)
		}
	}

	device.outputReportByteLength = 0
	if n, err := device.Write(t.Context(), []byte{0, 1}); n != 0 || err == nil {
		t.Fatalf("unavailable output Write()=%d, %v", n, err)
	}

	if calls.Load() != 0 {
		t.Fatalf("invalid output made %d native calls", calls.Load())
	}

	device.outputReportByteLength = 4
	for range 2 {
		if n, err := device.Write(t.Context(), []byte{0, 1}); n != 2 || err != nil {
			t.Fatalf("short Write()=%d, %v", n, err)
		}
	}

	if calls.Load() != 2 {
		t.Fatalf("session did not remain usable: native writes=%d", calls.Load())
	}

	windowsGetOverlappedResult = func(_ windows.Handle, _ *windows.Overlapped, done *uint32, _ bool) error {
		*done = 3

		return nil
	}

	if _, err := device.Write(t.Context(), []byte{0, 1}); err == nil {
		t.Fatal("incomplete physical write accepted")
	}
}

func TestWindowsFeatureReportRejectsInvalidLength(t *testing.T) {
	original := windowsSetFeature

	t.Cleanup(func() { windowsSetFeature = original })

	calls := 0
	windowsSetFeature = func(_ windows.Handle, p []byte) error {
		calls++

		if !slices.Equal(p, []byte{0, 1, 0, 0}) {
			t.Errorf("physical feature buffer=%v", p)
		}

		return nil
	}

	device := &Device{hFile: 1, featureReportByteLength: 4}

	for _, report := range [][]byte{nil, {}, {0, 1, 2, 3, 4}} {
		if err := device.SendFeatureReport(report); err == nil {
			t.Fatalf("SendFeatureReport(%v) succeeded", report)
		}
	}

	device.featureReportByteLength = 0
	if err := device.SendFeatureReport([]byte{0, 1}); err == nil {
		t.Fatal("unavailable feature report accepted")
	}

	if calls != 0 {
		t.Fatalf("invalid feature report made %d native calls", calls)
	}

	device.featureReportByteLength = 4
	for range 2 {
		if err := device.SendFeatureReport([]byte{0, 1}); err != nil {
			t.Fatal(err)
		}
	}

	if calls != 2 {
		t.Fatalf("session did not remain usable: feature writes=%d", calls)
	}
}

func TestWindowsGetFeatureReportLengthAndData(t *testing.T) {
	original := windowsGetFeature

	t.Cleanup(func() { windowsGetFeature = original })

	calls := 0

	var reportID byte

	var nativeErr error

	windowsGetFeature = func(handle windows.Handle, buffer []byte) error {
		calls++

		if handle != 1 || len(buffer) != 4 || buffer[0] != reportID {
			t.Fatalf("native request: handle=%d buffer=%v", handle, buffer)
		}

		copy(buffer, []byte{reportID, 0x10, 0x20, 0x30})

		return nativeErr
	}

	device := &Device{hFile: 1, featureReportByteLength: 4}

	for _, report := range [][]byte{nil, {}} {
		if n, err := device.GetFeatureReport(report); n != 0 || err == nil {
			t.Fatalf("GetFeatureReport(%v)=%d, %v", report, n, err)
		}
	}

	device.featureReportByteLength = 0
	if n, err := device.GetFeatureReport([]byte{0, 1}); n != 0 || err == nil {
		t.Fatalf("missing feature capacity: n=%d err=%v", n, err)
	}

	if calls != 0 {
		t.Fatalf("invalid requests made %d native calls", calls)
	}

	device.featureReportByteLength = 4
	for _, id := range []byte{0, 5} {
		reportID = id

		for _, size := range []int{1, 2, 4, 6} {
			report := make([]byte, size)
			report[0] = id

			want := make([]byte, size)
			copy(want, []byte{id, 0x10, 0x20, 0x30})

			n, err := device.GetFeatureReport(report)
			if n != min(size, 4) || err != nil || !slices.Equal(report, want) {
				t.Fatalf("ID=%d size=%d: n=%d err=%v report=%v want=%v", id, size, n, err, report, want)
			}
		}
	}

	nativeErr = windows.ERROR_GEN_FAILURE
	report := []byte{reportID, 0, 0}

	if n, err := device.GetFeatureReport(report); n != 0 || !errors.Is(err, nativeErr) || !slices.Equal(report, []byte{reportID, 0, 0}) {
		t.Fatalf("native error: n=%d err=%v report=%v", n, err, report)
	}

	if calls != 9 {
		t.Fatalf("native calls=%d, want 9", calls)
	}
}
